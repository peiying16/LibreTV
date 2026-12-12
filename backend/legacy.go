package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Pre-Go archives kept the selected variant with separately decrypted and sliced objects.
// Resolve their old names only on a cache miss, using the same traversal order as the writer.
var attrs = regexp.MustCompile(`([A-Z0-9-]+)=(?:"([^"]*)"|([^,]*))`)

func attributes(line string) map[string]string {
	m := map[string]string{}
	for _, a := range attrs.FindAllStringSubmatch(line, -1) {
		m[a[1]] = a[2] + a[3]
	}
	return m
}

type legacyAsset struct {
	url, rng, key, iv string
	seq               int64
}

func (s *service) legacyFallback(w http.ResponseWriter, r *http.Request, root, name string, exp int64) error {
	var visit func(context.Context, string, int) error
	count := 0
	seen := map[string]bool{}
	var hit legacyAsset
	visit = func(ctx context.Context, raw string, depth int) error {
		if seen[raw] || hit.url != "" {
			return nil
		}
		if depth > 5 || count >= 32 {
			return errors.New("invalid playlist tree")
		}
		seen[raw] = true
		n := count
		count++
		list := fmt.Sprintf("p%d.m3u8", n)
		if n == 0 {
			list = "index.m3u8"
		}
		if list == name {
			hit.url = raw
			return nil
		}
		text, base, e := s.manifest(ctx, raw)
		if e != nil {
			return e
		}
		lines := strings.Split(text, "\n")
		if strings.Contains(text, "#EXT-X-STREAM-INF:") {
			best := -1
			var variant string
			groups := map[string]bool{}
			for i, l := range lines {
				if strings.HasPrefix(l, "#EXT-X-STREAM-INF:") {
					a := attributes(l)
					rate, _ := strconv.Atoi(a["BANDWIDTH"])
					if rate <= best {
						continue
					}
					for _, next := range lines[i+1:] {
						next = strings.TrimSpace(next)
						if next != "" && !strings.HasPrefix(next, "#") {
							best = rate
							variant = next
							groups = map[string]bool{a["AUDIO"]: true, a["SUBTITLES"]: true, a["CLOSED-CAPTIONS"]: true}
							break
						}
					}
				}
			}
			for _, l := range lines {
				if strings.HasPrefix(l, "#EXT-X-MEDIA:") {
					a := attributes(l)
					if groups[a["GROUP-ID"]] && a["URI"] != "" {
						u, e := absolute(base, a["URI"])
						if e != nil {
							return e
						}
						if e = visit(ctx, u, depth+1); e != nil {
							return e
						}
					}
				}
			}
			u, e := absolute(base, variant)
			if e != nil {
				return e
			}
			return visit(ctx, u, depth+1)
		}
		var key, iv, rng string
		var sequence, end int64
		index := 0
		for _, l := range lines {
			l = strings.TrimSpace(l)
			switch {
			case strings.HasPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"):
				sequence, _ = strconv.ParseInt(strings.TrimPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"), 10, 64)
				continue
			case strings.HasPrefix(l, "#EXT-X-KEY:"):
				a := attributes(l)
				key = ""
				iv = a["IV"]
				if a["METHOD"] != "NONE" {
					if a["METHOD"] != "AES-128" {
						return errors.New("unsupported encryption")
					}
					key, e = absolute(base, a["URI"])
					if e != nil {
						return e
					}
				}
				continue
			case strings.HasPrefix(l, "#EXT-X-BYTERANGE:"):
				rng = strings.TrimPrefix(l, "#EXT-X-BYTERANGE:")
				continue
			}
			init := strings.HasPrefix(l, "#EXT-X-MAP:")
			if init {
				a := attributes(l)
				l = a["URI"]
				rng = a["BYTERANGE"]
			} else if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			u, e := absolute(base, l)
			if e != nil {
				return e
			}
			ext := extension(u)
			switch ext {
			case ".ts", ".m4s", ".mp4", ".aac", ".vtt", ".webvtt":
			default:
				ext = ".bin"
			}
			var header string
			if rng != "" {
				length, off, explicit := strings.Cut(rng, "@")
				size, e := strconv.ParseInt(length, 10, 64)
				if e != nil || size <= 0 {
					return errors.New("invalid range")
				}
				if explicit {
					end, e = strconv.ParseInt(off, 10, 64)
					if e != nil {
						return e
					}
				}
				header = fmt.Sprintf("bytes=%d-%d", end, end+size-1)
				end += size
			}
			rng = ""
			if fmt.Sprintf("p%d-r%06d%s", n, index, ext) == name {
				hit = legacyAsset{u, header, key, iv, sequence}
				return nil
			}
			index++
			if !init {
				sequence++
			}
		}
		return nil
	}
	if e := visit(r.Context(), root, 0); e != nil {
		return e
	}
	if hit.url == "" {
		return errors.New("unknown segment")
	}
	if strings.HasSuffix(name, ".m3u8") {
		text, base, e := s.manifest(r.Context(), hit.url)
		if e != nil {
			return e
		}
		out, e := rewrite(text, func(c string) (string, error) { u, e := absolute(base, c); return s.link(root, u, "", exp), e })
		if e != nil {
			return e
		}
		playlist(w, r, out)
		return nil
	}
	rng := hit.rng
	if rng == "" && hit.key == "" {
		rng = r.Header.Get("Range")
	}
	res, e := s.fetch(r.Context(), hit.url, "GET", rng)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	if hit.key == "" && hit.rng == "" {
		forward(w, r, res, res.Body)
		return nil
	}
	data, e := s.clearSegment(r.Context(), hit, res)
	if e != nil {
		return e
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	return nil
}

func (s *service) clearSegment(ctx context.Context, hit legacyAsset, res *http.Response) ([]byte, error) {
	if (hit.rng != "" && res.StatusCode != 206) || (hit.rng == "" && res.StatusCode != 200) {
		return nil, errors.New("bad upstream range")
	}
	data, e := bounded(res.Body, 32<<20)
	if e != nil {
		return nil, e
	}
	if hit.key != "" {
		k, e := s.fetch(ctx, hit.key, "GET", "")
		if e != nil {
			return nil, e
		}
		defer k.Body.Close()
		key, e := io.ReadAll(io.LimitReader(k.Body, 17))
		if e != nil || len(key) != 16 || k.StatusCode != 200 {
			return nil, errors.New("invalid media key")
		}
		iv := strings.TrimPrefix(strings.ToLower(hit.iv), "0x")
		if iv == "" {
			iv = fmt.Sprintf("%x", hit.seq)
		}
		if len(iv) > 32 {
			return nil, errors.New("invalid IV")
		}
		v, e := hex.DecodeString(strings.Repeat("0", 32-len(iv)) + iv)
		if e != nil || len(data) == 0 || len(data)%16 != 0 {
			return nil, errors.New("invalid encrypted media")
		}
		block, _ := aes.NewCipher(key)
		cipher.NewCBCDecrypter(block, v).CryptBlocks(data, data)
		pad := int(data[len(data)-1])
		if pad == 0 || pad > 16 || !bytes.Equal(data[len(data)-pad:], bytes.Repeat([]byte{byte(pad)}, pad)) {
			return nil, errors.New("invalid padding")
		}
		data = data[:len(data)-pad]
	}
	return data, nil
}
