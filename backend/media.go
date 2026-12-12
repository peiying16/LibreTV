package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var uriAttr = regexp.MustCompile(`\bURI="([^"]+)"`)

func rewrite(text string, child func(string) (string, error)) (string, error) {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "#") {
			v, err := child(line)
			if err != nil {
				return "", err
			}
			lines[i] = v
			continue
		}
		var err error
		lines[i] = uriAttr.ReplaceAllStringFunc(line, func(part string) string {
			var v string
			v, err = child(part[5 : len(part)-1])
			return "URI=\"" + v + "\""
		})
		if err != nil {
			return "", err
		}
	}
	return strings.Join(lines, "\n"), nil
}
func absolute(base, ref string) (string, error) {
	b, e := url.Parse(base)
	if e != nil {
		return "", e
	}
	u, e := b.Parse(ref)
	if e != nil {
		return "", e
	}
	if u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("unsupported HLS URI")
	}
	return u.String(), nil
}
func bounded(r io.Reader, max int64) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, max+1))
	if int64(len(b)) > max {
		return nil, errors.New("playlist too large")
	}
	return b, e
}
func (s *service) link(root, raw, legacy string, exp int64) string {
	q := url.Values{"root": {root}, "url": {raw}, "expires": {strconv.FormatInt(exp, 10)}}
	if legacy != "" {
		q.Set("file", legacy)
	}
	q.Set("sig", s.mac("vod:"+q.Encode()))
	return "/api/vod/media?" + q.Encode()
}
func (s *service) dir(root string) string {
	var item, id string
	var gen int
	err := s.db.QueryRow("select e.item_id,e.id,e.generation from episodes e join items i on i.id=e.item_id where e.url=? and i.favorite=1 and i.generation=e.generation order by e.status='ready' desc limit 1", root).Scan(&item, &id, &gen)
	if err != nil {
		return ""
	}
	return filepath.Join(s.media, item, fmt.Sprintf("g%d", gen), id)
}
func assetName(raw string) string { return "u-" + digest(raw) }
func extension(raw string) string {
	u, _ := url.Parse(raw)
	if u == nil {
		return ""
	}
	return strings.ToLower(path.Ext(u.Path))
}

var oldFile = regexp.MustCompile(`^(?:index\.m3u8|p[0-9]+\.m3u8|p[0-9]+-r[0-9]+\.(?:ts|m4s|mp4|aac|vtt|webvtt|bin)|original\.(?:mp4|mov|mkv|webm))$`)

func (s *service) serveMedia(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	q := r.URL.Query()
	sig := q.Get("sig")
	q.Del("sig")
	exp, _ := strconv.ParseInt(q.Get("expires"), 10, 64)
	if exp <= now() || !hmac.Equal([]byte(sig), []byte(s.mac("vod:"+q.Encode()))) {
		http.Error(w, "expired playback", 401)
		return
	}
	root, raw, old := q.Get("root"), q.Get("url"), q.Get("file")
	dir := s.dir(root)
	if old != "" && !oldFile.MatchString(old) {
		http.NotFound(w, r)
		return
	}
	if dir != "" {
		name := assetName(raw)
		if old != "" {
			name = old
		}
		f, err := os.Open(filepath.Join(dir, name))
		if os.IsNotExist(err) && raw == root && old == "" {
			old = "index.m3u8"
			if ext := extension(raw); ext == ".mp4" || ext == ".webm" || ext == ".mov" || ext == ".mkv" {
				old = "original" + ext
			}
			f, err = os.Open(filepath.Join(dir, old))
			if err != nil {
				old = ""
			}
		}
		if err == nil {
			defer f.Close()
			info, e := f.Stat()
			if e != nil {
				http.Error(w, "read failed", 500)
				return
			}
			var magic [7]byte
			f.ReadAt(magic[:], 0)
			if string(magic[:]) == "#EXTM3U" {
				b, e := bounded(f, 4<<20)
				if e != nil {
					http.Error(w, "invalid playlist", 502)
					return
				}
				out, e := rewrite(filterAds(string(b)), func(child string) (string, error) {
					if old != "" {
						if !oldFile.MatchString(child) {
							return "", errors.New("invalid archive name")
						}
						return s.link(root, root, child, exp), nil
					}
					return s.link(root, child, "", exp), nil
				})
				if e != nil {
					http.Error(w, "invalid playlist", 502)
					return
				}
				playlist(w, r, out)
				return
			}
			ext := extension(raw)
			if old != "" {
				ext = path.Ext(old)
			}
			typ := mime.TypeByExtension(ext)
			if ext == ".ts" {
				typ = "video/mp2t"
			}
			if typ != "" {
				w.Header().Set("Content-Type", typ)
			}
			http.ServeContent(w, r, name, info.ModTime(), f)
			return
		} else if !os.IsNotExist(err) {
			http.Error(w, "read failed", 500)
			return
		}
	}
	if old != "" && !strings.HasPrefix(old, "original.") {
		if err := s.legacyFallback(w, r, root, old, exp); err != nil {
			http.Error(w, "archive origin unavailable", 502)
		}
		return
	}
	res, e := s.asset(r.Context(), raw, r.Header.Get("Range"))
	if e != nil {
		http.Error(w, "origin unavailable", 502)
		return
	}
	defer res.Body.Close()
	rd := bufio.NewReader(res.Body)
	magic, _ := rd.Peek(7)
	if res.StatusCode == 200 && bytes.Equal(magic, []byte("#EXTM3U")) {
		b, e := bounded(rd, 4<<20)
		if e != nil {
			http.Error(w, "invalid manifest", 502)
			return
		}
		normalized, e := normalize(string(b), res.Request.URL.String())
		if e != nil {
			http.Error(w, "unsupported HLS manifest", 502)
			return
		}
		out, e := rewrite(filterAds(normalized), func(c string) (string, error) { return s.link(root, c, "", exp), nil })
		if e != nil {
			http.Error(w, "invalid manifest", 502)
			return
		}
		playlist(w, r, out)
		return
	}
	if strings.HasPrefix(raw, descriptor) {
		data, e := bounded(rd, 32<<20)
		if e != nil {
			http.Error(w, "invalid segment", 502)
			return
		}
		http.ServeContent(w, r, "segment", time.Time{}, bytes.NewReader(data))
		return
	}
	forward(w, r, res, rd)
}
func forward(w http.ResponseWriter, r *http.Request, res *http.Response, body io.Reader) {
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
		if v := res.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	if r.Method != "HEAD" {
		io.Copy(w, body)
	}
}
func playlist(w http.ResponseWriter, r *http.Request, text string) {
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	if r.Method != "HEAD" {
		io.WriteString(w, text)
	}
}
func (s *service) manifest(ctx context.Context, raw string) (string, string, error) {
	res, e := s.fetch(ctx, raw, "GET", "")
	if e != nil {
		return "", "", e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", "", errors.New("upstream manifest unavailable")
	}
	b, e := bounded(res.Body, 4<<20)
	return string(b), res.Request.URL.String(), e
}
