package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRedownloadCleansOldFilesAndPreservesProgress(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "test.sqlite")+"?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(schema); err != nil {
		t.Fatal(err)
	}

	var version atomic.Int32
	version.Store(1)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog":
			v := version.Load()
			json.NewEncoder(w).Encode(map[string]any{
				"list": []any{map[string]string{
					"vod_play_url": fmt.Sprintf("01$http://%s/v%d/index.m3u8", r.Host, v),
				}},
			})
		case "/v1/index.m3u8", "/v2/index.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nseg.ts\n#EXT-X-ENDLIST\n")
		case "/v1/seg.ts":
			fmt.Fprint(w, "segment-v1")
		case "/v2/seg.ts":
			fmt.Fprint(w, "segment-v2")
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()

	s := &service{
		db:     db,
		media:  filepath.Join(dir, "media"),
		client: origin.Client(),
		secret: []byte("test"),
		cancel: map[string]context.CancelFunc{},
	}
	routes := s.routes()
	req := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		exp := fmt.Sprint(now() + 60000)
		r.AddCookie(&http.Cookie{Name: "ltv_session", Value: exp + "." + s.mac(exp)})
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		return w
	}

	src := source{Key: "test", Name: "Test", URL: origin.URL + "/catalog"}
	favBody, _ := json.Marshal(map[string]any{"source": src, "vodId": "1", "title": "test"})
	if w := req("POST", "/api/vod/library", string(favBody)); w.Code != 200 {
		t.Fatalf("favorite failed: %d %s", w.Code, w.Body.String())
	}

	id := digest(src.URL + "\n1")[:32]
	if err = s.catalog(context.Background(), id, 1, src, "1"); err != nil {
		t.Fatal(err)
	}

	epID := digest(id + "\n01")[:32]
	v1Root := origin.URL + "/v1/index.m3u8"
	if _, err = db.Exec("update episodes set status='downloading' where id=?", epID); err != nil {
		t.Fatal(err)
	}
	if err = s.download(context.Background(), job{id: epID, item: id, root: v1Root, gen: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("update episodes set status='ready', entry=? where id=?", assetName(v1Root), epID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("insert into progress(episode_id, position, duration, updated_at) values(?,?,?,?)", epID, 42.5, 120, now()); err != nil {
		t.Fatal(err)
	}

	g1Dir := filepath.Join(s.media, id, "g1")
	if _, err = os.Stat(g1Dir); err != nil {
		t.Fatalf("expected g1 dir to exist: %v", err)
	}

	var canceled atomic.Bool
	s.cancel[id+"/1/"+epID] = func() { canceled.Store(true) }

	w := req("POST", "/api/vod/library/items/"+id, `{"redownload":true}`)
	if w.Code != 200 {
		t.Fatalf("redownload status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Success    bool `json:"success"`
		Generation int  `json:"generation"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || resp.Generation != 2 {
		t.Fatalf("unexpected redownload response: %+v", resp)
	}
	if !canceled.Load() {
		t.Fatal("expected in-flight download cancel func to be called")
	}
	if _, err = os.Stat(g1Dir); !os.IsNotExist(err) {
		t.Fatalf("expected g1 dir to be removed, got err=%v", err)
	}

	var fav, gen, cleanupThrough int
	var nextCheck int64
	var itemErr sql.NullString
	if err = db.QueryRow("select favorite, generation, cleanup_through, next_check, error from items where id=?", id).Scan(&fav, &gen, &cleanupThrough, &nextCheck, &itemErr); err != nil {
		t.Fatal(err)
	}
	if fav != 1 || gen != 2 || cleanupThrough != 0 || nextCheck != 0 || itemErr.Valid {
		t.Fatalf("unexpected item state: fav=%d gen=%d cleanupThrough=%d nextCheck=%d err=%v", fav, gen, cleanupThrough, nextCheck, itemErr)
	}

	var epGen, completed, total, bytes, attempts int
	var status, epURL string
	var entry sql.NullString
	if err = db.QueryRow("select generation, status, entry, completed, total, bytes, attempts, url from episodes where id=?", epID).Scan(&epGen, &status, &entry, &completed, &total, &bytes, &attempts, &epURL); err != nil {
		t.Fatal(err)
	}
	if epGen != 2 || status != "queued" || entry.Valid || completed != 0 || total != 0 || bytes != 0 || attempts != 0 {
		t.Fatalf("unexpected episode state: gen=%d status=%s entry=%v completed=%d total=%d bytes=%d attempts=%d", epGen, status, entry, completed, total, bytes, attempts)
	}

	var pos float64
	if err = db.QueryRow("select position from progress where episode_id=?", epID).Scan(&pos); err != nil {
		t.Fatal(err)
	}
	if pos != 42.5 {
		t.Fatalf("expected progress 42.5, got %v", pos)
	}

	// Refresh catalog for generation 2 and verify new URL is downloaded into g2/.
	version.Store(2)
	if err = s.catalog(context.Background(), id, 2, src, "1"); err != nil {
		t.Fatal(err)
	}
	v2Root := origin.URL + "/v2/index.m3u8"
	if err = db.QueryRow("select url from episodes where id=?", epID).Scan(&epURL); err != nil {
		t.Fatal(err)
	}
	if epURL != v2Root {
		t.Fatalf("expected refreshed episode URL %q, got %q", v2Root, epURL)
	}
	if _, err = db.Exec("update episodes set status='downloading' where id=?", epID); err != nil {
		t.Fatal(err)
	}
	if err = s.download(context.Background(), job{id: epID, item: id, root: v2Root, gen: 2}); err != nil {
		t.Fatal(err)
	}
	g2Dir := filepath.Join(s.media, id, "g2", epID)
	if _, err = os.Stat(filepath.Join(g2Dir, assetName(v2Root))); err != nil {
		t.Fatalf("expected g2 manifest to exist: %v", err)
	}

	// Empty-body POST still performs retry without bumping generation or deleting g2/.
	if _, err = db.Exec("update episodes set status='error', attempts=3 where id=?", epID); err != nil {
		t.Fatal(err)
	}
	w = req("POST", "/api/vod/library/items/"+id, "")
	if w.Code != 200 {
		t.Fatalf("retry failed: %d %s", w.Code, w.Body.String())
	}
	if err = db.QueryRow("select generation from items where id=?", id).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	if gen != 2 {
		t.Fatalf("retry unexpectedly changed generation to %d", gen)
	}
	if _, err = os.Stat(g2Dir); err != nil {
		t.Fatalf("retry unexpectedly removed g2 dir: %v", err)
	}

	// Invalid and unknown IDs return 404 JSON error.
	for _, target := range []string{"invalid-id", strings.Repeat("0", 32)} {
		w = req("POST", "/api/vod/library/items/"+target, `{"redownload":true}`)
		if w.Code != 404 {
			t.Fatalf("expected 404 for %s, got %d", target, w.Code)
		}
		var errResp map[string]string
		if err = json.Unmarshal(w.Body.Bytes(), &errResp); err != nil || errResp["error"] == "" {
			t.Fatalf("expected JSON error body for %s, got %q", target, w.Body.String())
		}
	}
}
