package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// A descriptor is an origin URL plus the AES/range information needed to reproduce
// one plaintext segment. Include it in the signed address, not in mutable session state.
const descriptor = "libretv-segment:?"

func normalize(text, base string) (string, error) {
	lines := strings.Split(text, "\n")
	var key, iv, rng, previous string
	var sequence, end int64
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:") {
			var e error
			sequence, e = strconv.ParseInt(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"), 10, 64)
			if e != nil {
				return "", e
			}
		}
		if strings.HasPrefix(line, "#EXT-X-KEY:") || strings.HasPrefix(line, "#EXT-X-SESSION-KEY:") {
			a := attributes(line)
			if a["METHOD"] == "NONE" {
				key = ""
				continue
			}
			if a["METHOD"] != "AES-128" || (a["KEYFORMAT"] != "" && a["KEYFORMAT"] != "identity") || a["URI"] == "" {
				return "", errors.New("unsupported HLS encryption")
			}
			if strings.HasPrefix(line, "#EXT-X-SESSION-KEY:") {
				continue
			}
			var e error
			key, e = absolute(base, a["URI"])
			if e != nil {
				return "", e
			}
			iv = a["IV"]
			continue
		}
		if strings.HasPrefix(line, "#EXT-X-BYTERANGE:") {
			rng = strings.TrimPrefix(line, "#EXT-X-BYTERANGE:")
			continue
		}
		init := strings.HasPrefix(line, "#EXT-X-MAP:")
		if init || (line != "" && !strings.HasPrefix(line, "#")) {
			raw := line
			if init {
				a := attributes(line)
				raw = a["URI"]
				rng = a["BYTERANGE"]
				if key != "" && iv == "" {
					return "", errors.New("missing IV for initialization segment")
				}
			}
			u, e := absolute(base, raw)
			if e != nil {
				return "", e
			}
			q := url.Values{"url": {u}}
			if rng != "" {
				n, offset, ok := strings.Cut(rng, "@")
				size, e := strconv.ParseInt(n, 10, 64)
				if e != nil || size <= 0 {
					return "", errors.New("invalid byte range")
				}
				if ok {
					end, e = strconv.ParseInt(offset, 10, 64)
					if e != nil || end < 0 {
						return "", errors.New("invalid byte offset")
					}
				} else if previous != u {
					return "", errors.New("missing range offset")
				}
				q.Set("range", fmt.Sprintf("bytes=%d-%d", end, end+size-1))
				end += size
				previous = u
				rng = ""
			} else {
				previous = ""
			}
			if key != "" {
				q.Set("key", key)
				v := iv
				if v == "" {
					v = fmt.Sprintf("0x%x", sequence)
				}
				q.Set("iv", v)
			}
			if len(q) > 1 {
				u = descriptor + q.Encode()
			}
			if init {
				line = `#EXT-X-MAP:URI="` + u + `"`
			} else {
				line = u
				sequence++
			}
		} else if strings.Contains(line, `URI="`) {
			var e error
			line, e = rewrite(line, func(v string) (string, error) { return absolute(base, v) })
			if e != nil {
				return "", e
			}
		}
		out = append(out, line)
	}
	return filterAds(strings.Join(out, "\n")), nil
}
func (s *service) asset(ctx context.Context, raw, rng string) (*http.Response, error) {
	if !strings.HasPrefix(raw, descriptor) {
		return s.fetch(ctx, raw, "GET", rng)
	}
	values, e := url.ParseQuery(strings.TrimPrefix(raw, descriptor))
	if e != nil {
		return nil, e
	}
	hit := legacyAsset{url: values.Get("url"), rng: values.Get("range"), key: values.Get("key"), iv: values.Get("iv")}
	res, e := s.fetch(ctx, hit.url, "GET", hit.rng)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	data, e := s.clearSegment(ctx, hit, res)
	if e != nil {
		return nil, e
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {res.Header.Get("Content-Type")}, "Content-Length": {strconv.Itoa(len(data))}}, Request: res.Request, Body: io.NopCloser(bytes.NewReader(data))}, nil
}
