package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

//go:embed schema.sql
var schema string

type service struct {
	db     *sql.DB
	media  string
	secret []byte
	client *http.Client
	jobs   sync.Mutex
	cancel map[string]context.CancelFunc
}

func digest(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
func now() int64 { return time.Now().UnixMilli() }
func (s *service) mac(v string) string {
	h := hmac.New(sha256.New, s.secret)
	h.Write([]byte(v))
	return hex.EncodeToString(h.Sum(nil))
}
func (s *service) session(r *http.Request) bool {
	c, err := r.Cookie("ltv_session")
	if err != nil {
		return false
	}
	exp, sig, _ := strings.Cut(c.Value, ".")
	n, err := strconv.ParseInt(exp, 10, 64)
	return err == nil && n > now() && hmac.Equal([]byte(sig), []byte(s.mac(exp)))
}
func publicClient() *http.Client {
	dial := net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{ResponseHeaderTimeout: 15 * time.Second, IdleConnTimeout: 60 * time.Second, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			ip = ip.Unmap()
			if !ip.IsGlobalUnicast() || ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("192.0.0.0/24").Contains(ip) {
				return nil, errors.New("private media host")
			}
		}
		for _, ip := range ips {
			conn, e := dial.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if e == nil {
				return conn, nil
			}
			err = e
		}
		return nil, err
	}}
	return &http.Client{Transport: tr}
}
func (s *service) fetch(ctx context.Context, raw, method, rng string) (*http.Response, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid media URL")
	}
	req, err := http.NewRequestWithContext(ctx, method, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 LibreTV")
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	res, err := s.client.Do(req)
	if err != nil || rng != "" || res.StatusCode != http.StatusPartialContent {
		return res, err
	}
	var next func(context.Context, int64) (*http.Response, error)
	if method == http.MethodGet {
		target := raw
		if res.Request != nil && res.Request.URL != nil {
			target = res.Request.URL.String()
		}
		next = func(c context.Context, offset int64) (*http.Response, error) {
			r, err := http.NewRequestWithContext(c, http.MethodGet, target, nil)
			if err != nil {
				return nil, err
			}
			r.Header.Set("User-Agent", "Mozilla/5.0 LibreTV")
			r.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			return s.client.Do(r)
		}
	}
	if err = completePartialRange(ctx, res, next); err != nil {
		res.Body.Close()
		return nil, err
	}
	return res, nil
}
func jsonOut(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
func (s *service) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/vod/media", s.serveMedia)
	m.HandleFunc("POST /api/vod/open", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ URL string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&b) != nil || b.URL == "" {
			http.Error(w, "invalid URL", 400)
			return
		}
		jsonOut(w, map[string]string{"url": s.link(b.URL, b.URL, "", now()+6*60*60*1000)})
	})
	m.HandleFunc("GET /api/vod/library", s.list)
	m.HandleFunc("POST /api/vod/library", s.favorite)
	m.HandleFunc("DELETE /api/vod/library/items/{id}", s.remove)
	m.HandleFunc("POST /api/vod/library/items/{id}", s.retry)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if r.URL.Path != "/api/vod/media" && !s.session(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		m.ServeHTTP(w, r)
	})
}
func main() {
	root := env("LIBRARY_DATA_DIR", "/data")
	if err := os.MkdirAll(root, 0750); err != nil {
		log.Fatal(err)
	}
	password := os.Getenv("PASSWORD")
	if password == "" {
		log.Fatal("PASSWORD required")
	}
	db, err := sql.Open("sqlite3", filepath.Join(root, "library.sqlite")+"?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=on")
	if err != nil {
		log.Fatal(err)
	}
	if _, err = db.Exec(schema); err != nil {
		log.Fatal(err)
	}
	s := &service{db: db, media: env("LIBRARY_MEDIA_DIR", "/media"), secret: []byte(env("PROXY_SECRET", digest(password+":libretv::session-salt"))), client: publicClient(), cancel: map[string]context.CancelFunc{}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go s.worker(ctx)
	server := http.Server{Addr: env("VOD_LISTEN", ":8090"), Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); server.Close() }()
	if err = server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(fmt.Errorf("vod: %w", err))
	}
}
