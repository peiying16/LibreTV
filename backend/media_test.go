package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPlaybackSurvivesFavoriteAndDelete(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	var offline atomic.Bool
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			http.Error(w, "offline", 503)
			return
		}
		switch r.URL.Path {
		case "/index.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nseg.ts\n#EXT-X-ENDLIST\n")
		case "/seg.ts":
			fmt.Fprint(w, "origin segment")
		case "/catalog":
			json.NewEncoder(w).Encode(map[string]any{"list": []any{map[string]string{"vod_play_url": "01$http://" + r.Host + "/index.m3u8"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()
	s := service{db: db, media: filepath.Join(dir, "media"), client: origin.Client(), secret: []byte("test"), cancel: map[string]context.CancelFunc{}}
	routes := s.routes()
	req := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			exp := fmt.Sprint(now() + 60000)
			r.AddCookie(&http.Cookie{Name: "ltv_session", Value: exp + "." + s.mac(exp)})
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}
	root := origin.URL + "/index.m3u8"
	opening := fmt.Sprintf(`{"url":%q}`, root)
	if req("POST", "/api/vod/open", opening, false).Code != 401 {
		t.Fatal("unsigned open")
	}
	var session map[string]string
	json.Unmarshal(req("POST", "/api/vod/open", opening, true).Body.Bytes(), &session)
	get := func(path string) string {
		t.Helper()
		w := req("GET", path, "", false)
		if w.Code != 200 {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	child := strings.Split(get(session["url"]), "\n")[2]
	if got := get(child); got != "origin segment" {
		t.Fatal(got)
	}
	if _, err = os.Stat(s.media); !os.IsNotExist(err) {
		t.Fatal("online wrote media")
	}
	src := source{Key: "test", Name: "Test", URL: origin.URL + "/catalog"}
	b, _ := json.Marshal(map[string]any{"source": src, "vodId": "1", "title": "test"})
	w := req("POST", "/api/vod/library", string(b), true)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	id := digest(src.URL + "\n1")[:32]
	if err = s.catalog(context.Background(), id, 1, src, "1"); err != nil {
		t.Fatal(err)
	}
	if w = req("GET", "/api/vod/library", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), "index.m3u8") {
		t.Fatal(w.Body.String())
	}
	j := job{digest(id + "\n01")[:32], id, root, 1}
	dest := filepath.Join(s.media, id, "g1", j.id)
	os.MkdirAll(dest, 0750)
	os.WriteFile(filepath.Join(dest, assetName(origin.URL+"/seg.ts")+".dl"), []byte("partial"), 0600)
	if get(child) != "origin segment" {
		t.Fatal("partial leaked")
	}
	if err = s.download(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	offline.Store(true)
	if get(child) != "origin segment" || !strings.HasPrefix(get(session["url"]), "#EXTM3U") {
		t.Fatal("offline cache failed")
	}
	// Old archives only store local names. Validate both offline reads and the same signed URL after cleanup.
	os.Remove(filepath.Join(dest, assetName(root)))
	os.WriteFile(filepath.Join(dest, "index.m3u8"), []byte("#EXTM3U\n#EXTINF:1,\np0-r000000.ts\n#EXT-X-ENDLIST"), 0600)
	os.WriteFile(filepath.Join(dest, "p0-r000000.ts"), []byte("old segment"), 0600)
	old := strings.Split(get(session["url"]), "\n")[2]
	if get(old) != "old segment" {
		t.Fatal("old cache unavailable")
	}
	offline.Store(false)
	if _, err = s.db.Exec("insert into progress values(?,10,100,1)", j.id); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("insert into online_progress values(?,10,100,1)", id+":0"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("insert into history values(?,?,1)", id, `{"id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
	if w = req("DELETE", "/api/vod/library/items/"+id, "", true); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if _, err = os.Stat(filepath.Join(s.media, id)); !os.IsNotExist(err) {
		t.Fatal("archive left behind")
	}
	for _, q := range []struct {
		stmt string
		arg  string
	}{
		{"select count(*) from items where id=?", id},
		{"select count(*) from episodes where item_id=?", id},
		{"select count(*) from progress where episode_id=?", j.id},
		{"select count(*) from online_progress where id like ?", id + ":%"},
		{"select count(*) from history where id=?", id},
	} {
		var n int
		if err = s.db.QueryRow(q.stmt, q.arg).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s left %d rows (err=%v)", q.stmt, n, err)
		}
	}
	if get(old) != "origin segment" || get(child) != "origin segment" {
		t.Fatal("fallback failed")
	}
	u, _ := url.Parse(child)
	q := u.Query()
	q.Set("url", origin.URL+"/other")
	u.RawQuery = q.Encode()
	if req("GET", u.String(), "", false).Code != 401 {
		t.Fatal("tampered signature")
	}
}

func TestEncryptedByteRange(t *testing.T) {
	key := []byte("0123456789abcdef")
	plain := []byte("segment")
	padded := append(append([]byte{}, plain...), bytes.Repeat([]byte{9}, 9)...)
	iv := make([]byte, 16)
	iv[15] = 7
	block, _ := aes.NewCipher(key)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(padded, padded)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key" {
			w.Write(key)
			return
		}
		if r.Header.Get("Range") != "bytes=8-23" {
			http.Error(w, "missing range", 416)
			return
		}
		w.Header().Set("Content-Range", "bytes 8-23/32")
		w.WriteHeader(206)
		w.Write(padded)
	}))
	defer origin.Close()
	text, e := normalize("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:7\n#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\n#EXT-X-BYTERANGE:16@8\nseg.ts\n#EXT-X-ENDLIST", origin.URL+"/index.m3u8")
	if e != nil || strings.Contains(text, "#EXT-X-KEY") || strings.Contains(text, "#EXT-X-BYTERANGE") {
		t.Fatal(text, e)
	}
	raw := strings.Split(text, "\n")[2]
	s := service{client: origin.Client()}
	res, e := s.asset(context.Background(), raw, "")
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	b, e := io.ReadAll(res.Body)
	if e != nil || !bytes.Equal(b, plain) {
		t.Fatal("wrong plaintext", e)
	}
}

func TestFilterAdsOnceOnFetchAndArchive(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(schema); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var requested []string
	playlistWithAd := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-TARGETDURATION:10",
		"#EXT-X-DISCONTINUITY",
		"#EXTINF:5,",
		"adjump/ad.ts",
		"#EXT-X-DISCONTINUITY",
		"#EXTINF:10,",
		"seg1.ts",
		"#EXTINF:10,",
		"seg2.ts",
		"#EXT-X-ENDLIST",
	}, "\n")

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/index.m3u8":
			fmt.Fprint(w, playlistWithAd)
		case "/seg1.ts", "/seg2.ts":
			fmt.Fprint(w, "movie segment")
		case "/adjump/ad.ts":
			fmt.Fprint(w, "ad segment")
		case "/catalog":
			json.NewEncoder(w).Encode(map[string]any{"list": []any{map[string]string{"vod_play_url": "01$http://" + r.Host + "/index.m3u8"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()

	s := service{db: db, media: filepath.Join(dir, "media"), client: origin.Client(), secret: []byte("test"), cancel: map[string]context.CancelFunc{}}
	routes := s.routes()
	req := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			exp := fmt.Sprint(now() + 60000)
			r.AddCookie(&http.Cookie{Name: "ltv_session", Value: exp + "." + s.mac(exp)})
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	root := origin.URL + "/index.m3u8"
	var session map[string]string
	openRes := req("POST", "/api/vod/open", fmt.Sprintf(`{"url":%q}`, root), true)
	if openRes.Code != 200 {
		t.Fatalf("open status %d: %s", openRes.Code, openRes.Body.String())
	}
	json.Unmarshal(openRes.Body.Bytes(), &session)

	// 1. 在线回源：拉取 m3u8 后在 normalize 阶段过滤广告
	onlineRes := req("GET", session["url"], "", false)
	if onlineRes.Code != 200 {
		t.Fatalf("online status %d: %s", onlineRes.Code, onlineRes.Body.String())
	}
	onlineBody, _ := url.QueryUnescape(onlineRes.Body.String())
	if strings.Contains(onlineBody, "adjump/ad.ts") {
		t.Fatalf("online fetch did not filter ad: %s", onlineBody)
	}
	if !strings.Contains(onlineBody, "seg1.ts") || !strings.Contains(onlineBody, "seg2.ts") {
		t.Fatalf("online fetch dropped movie segments: %s", onlineBody)
	}

	// 2. 收藏下载：入库落盘前即过滤，且不请求广告分片
	mu.Lock()
	requested = nil
	mu.Unlock()

	src := source{Key: "test", Name: "Test", URL: origin.URL + "/catalog"}
	b, _ := json.Marshal(map[string]any{"source": src, "vodId": "1", "title": "test"})
	if w := req("POST", "/api/vod/library", string(b), true); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	id := digest(src.URL + "\n1")[:32]
	if err = s.catalog(context.Background(), id, 1, src, "1"); err != nil {
		t.Fatal(err)
	}
	j := job{digest(id + "\n01")[:32], id, root, 1}
	if err = s.download(context.Background(), j); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(s.media, id, "g1", j.id)
	archivedBytes, err := os.ReadFile(filepath.Join(dest, assetName(root)))
	if err != nil {
		t.Fatal(err)
	}
	archived := string(archivedBytes)
	if strings.Contains(archived, "adjump/ad.ts") {
		t.Fatalf("archived manifest still contains ad: %s", archived)
	}
	if !strings.Contains(archived, "seg1.ts") || !strings.Contains(archived, "seg2.ts") {
		t.Fatalf("archived manifest missing movie segments: %s", archived)
	}
	mu.Lock()
	reqsCopy := append([]string(nil), requested...)
	mu.Unlock()
	for _, p := range reqsCopy {
		if strings.Contains(p, "adjump") || strings.Contains(p, "ad.ts") {
			t.Fatalf("worker downloaded ad segment %q (requests=%v)", p, reqsCopy)
		}
	}

	// 3. 本地盘读取：serveMedia 读本地 m3u8 时不再二次调用 filterAds
	if err = os.WriteFile(filepath.Join(dest, assetName(root)), []byte(playlistWithAd), 0600); err != nil {
		t.Fatal(err)
	}
	localRes := req("GET", session["url"], "", false)
	if localRes.Code != 200 {
		t.Fatalf("local read status %d: %s", localRes.Code, localRes.Body.String())
	}
	localBody, _ := url.QueryUnescape(localRes.Body.String())
	if !strings.Contains(localBody, "adjump/ad.ts") {
		t.Fatalf("serveMedia unexpectedly filtered local manifest: %s", localBody)
	}
}
