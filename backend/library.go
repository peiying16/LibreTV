package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type source struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var vodPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)

const librarySQL = `select json_object('id',i.id,'source',json(i.source),'vodId',i.vod_id,'title',i.title,'cover',i.cover,'favorite',json('true'),'generation',i.generation,'error',i.error,'updatedAt',i.updated_at,'nextCheck',i.next_check,'cleanupThrough',i.cleanup_through,'episodes',json((select json_group_array(json(ep)) from (
 select json_object('id',e.id,'itemId',e.item_id,'episodeKey',e.episode_key,'title',e.title,'ordinal',e.ordinal,'url',e.url,'generation',e.generation,'status',e.status,'completed',e.completed,'total',e.total,'bytes',e.bytes,'entry',e.entry,'error',e.error,'position',coalesce(p.position,0),'duration',coalesce(p.duration,0),'progressUpdatedAt',coalesce(p.updated_at,0)) ep from episodes e left join progress p on p.episode_id=e.id where e.item_id=i.id order by e.ordinal)))) from items i where i.favorite=1 order by i.updated_at desc`

func (s *service) list(w http.ResponseWriter, r *http.Request) {
	rows, e := s.db.QueryContext(r.Context(), librarySQL)
	if e != nil {
		http.Error(w, "library unavailable", 500)
		return
	}
	defer rows.Close()
	items := []json.RawMessage{}
	for rows.Next() {
		var v json.RawMessage
		var b []byte
		if e = rows.Scan(&b); e != nil {
			http.Error(w, "library read failed", 500)
			return
		}
		v = b
		items = append(items, v)
	}
	if rows.Err() != nil {
		http.Error(w, "library read failed", 500)
		return
	}
	var heartbeat int64
	s.db.QueryRow("select heartbeat from worker_status where id=1").Scan(&heartbeat)
	jsonOut(w, map[string]any{"items": items, "worker": map[string]any{"heartbeat": heartbeat}, "cleaning": []any{}})
}
func (s *service) favorite(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Source              source
		VodID, Title, Cover string
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&b) != nil || !vodPattern.MatchString(b.VodID) || b.Title == "" {
		http.Error(w, "invalid favorite", 400)
		return
	}
	u, e := url.Parse(b.Source.URL)
	if e != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		http.Error(w, "invalid source", 400)
		return
	}
	u.Fragment = ""
	id := digest(strings.TrimRight(u.String(), "/") + "\n" + b.VodID)[:32]
	data, _ := json.Marshal(b.Source)
	tx, e := s.db.BeginTx(r.Context(), nil)
	if e != nil {
		http.Error(w, "library busy", 503)
		return
	}
	defer tx.Rollback()
	_, e = tx.Exec(`insert into items(id,source,vod_id,title,cover,updated_at) values(?,?,?,?,?,?) on conflict(id) do update set favorite=1,generation=generation+1,next_check=0,error=null,updated_at=excluded.updated_at where favorite=0`, id, string(data), b.VodID, b.Title, b.Cover, now())
	if e == nil {
		_, e = tx.Exec(`update episodes set generation=(select generation from items where id=?),status='queued',entry=null,attempts=0,retry_at=0,bytes=0,total=0,completed=0 where item_id=? and status='cancelled'`, id, id)
	}
	if e != nil || tx.Commit() != nil {
		http.Error(w, "favorite failed", 500)
		return
	}
	jsonOut(w, map[string]any{"id": id})
}
func (s *service) remove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	s.jobs.Lock()
	defer s.jobs.Unlock()
	tx, e := s.db.Begin()
	if e != nil {
		http.Error(w, "library busy", 503)
		return
	}
	defer tx.Rollback()
	var gen int
	e = tx.QueryRow("select generation from items where id=? and favorite=1", id).Scan(&gen)
	if errors.Is(e, sql.ErrNoRows) {
		jsonOut(w, map[string]bool{"success": true})
		return
	}
	if e == nil {
		_, e = tx.Exec("update items set favorite=0,cleanup_through=max(cleanup_through,generation),generation=generation+1 where id=?", id)
	}
	if e == nil {
		_, e = tx.Exec("delete from progress where episode_id in (select id from episodes where item_id=?)", id)
	}
	if e == nil {
		_, e = tx.Exec("delete from online_progress where id like ?", id+":%")
	}
	if e == nil {
		_, e = tx.Exec("delete from history where id=?", id)
	}
	if e == nil {
		_, e = tx.Exec("update episodes set status='cancelled' where item_id=?", id)
	}
	if e != nil || tx.Commit() != nil {
		http.Error(w, "remove failed", 500)
		return
	}
	for key, cancel := range s.cancel {
		if strings.HasPrefix(key, id+"/") {
			cancel()
		}
	}
	if e = s.clean(id, gen); e != nil {
		http.Error(w, "cleanup pending", 503)
		return
	}
	jsonOut(w, map[string]bool{"success": true})
}
func (s *service) clean(id string, gen int) error {
	if !idPattern.MatchString(id) {
		return errors.New("invalid item id")
	}
	root := filepath.Join(s.media, id)
	entries, e := os.ReadDir(root)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	hasNewer := false
	for _, entry := range entries {
		v, e := strconv.Atoi(strings.TrimPrefix(entry.Name(), "g"))
		if e == nil && entry.Name() == fmt.Sprintf("g%d", v) {
			if v <= gen {
				if e = os.RemoveAll(filepath.Join(root, entry.Name())); e != nil {
					return e
				}
			} else {
				hasNewer = true
			}
		}
	}
	var fav int
	if e = s.db.QueryRow("select favorite from items where id=? and cleanup_through=?", id, gen).Scan(&fav); e != nil {
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		return e
	}
	if fav == 0 && !hasNewer {
		if e = os.RemoveAll(root); e != nil {
			return e
		}
	}
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = tx.QueryRow("select favorite from items where id=? and cleanup_through=?", id, gen).Scan(&fav); e != nil {
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		return e
	}
	if fav == 0 {
		for _, q := range []struct {
			stmt string
			args []any
		}{
			{"delete from progress where episode_id in (select id from episodes where item_id=?)", []any{id}},
			{"delete from online_progress where id like ?", []any{id + ":%"}},
			{"delete from history where id=?", []any{id}},
			{"delete from episodes where item_id=?", []any{id}},
			{"delete from items where id=? and favorite=0 and cleanup_through=?", []any{id, gen}},
		} {
			if _, e = tx.Exec(q.stmt, q.args...); e != nil {
				return e
			}
		}
		return tx.Commit()
	}
	if _, e = tx.Exec("update items set cleanup_through=0 where id=? and cleanup_through=?", id, gen); e != nil {
		return e
	}
	return tx.Commit()
}
func jsonError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *service) retry(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Redownload bool `json:"redownload"`
	}
	if r.Body != nil {
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
		if err != nil && !errors.Is(err, io.EOF) {
			jsonError(w, http.StatusBadRequest, "invalid request")
			return
		}
	}
	if req.Redownload {
		s.redownload(w, r)
		return
	}
	_, e := s.db.Exec("update episodes set attempts=0,retry_at=0,status='queued' where item_id=? and status in ('error','paused')", r.PathValue("id"))
	if e == nil {
		_, e = s.db.Exec("update items set next_check=0 where id=? and favorite=1", r.PathValue("id"))
	}
	if e != nil {
		http.Error(w, "retry failed", 500)
		return
	}
	jsonOut(w, map[string]bool{"success": true})
}

func (s *service) redownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idPattern.MatchString(id) {
		jsonError(w, http.StatusNotFound, "收藏项不存在")
		return
	}
	s.jobs.Lock()
	defer s.jobs.Unlock()
	tx, e := s.db.Begin()
	if e != nil {
		jsonError(w, http.StatusServiceUnavailable, "library busy")
		return
	}
	defer tx.Rollback()
	var gen int
	e = tx.QueryRow("select generation from items where id=? and favorite=1", id).Scan(&gen)
	if errors.Is(e, sql.ErrNoRows) {
		jsonError(w, http.StatusNotFound, "收藏项不存在")
		return
	}
	if e != nil {
		jsonError(w, http.StatusInternalServerError, "重新下载失败")
		return
	}
	nextGen := gen + 1
	if _, e = tx.Exec("update items set generation=?, cleanup_through=max(cleanup_through, ?), next_check=0, error=null, updated_at=? where id=? and favorite=1 and generation=?", nextGen, gen, now(), id, gen); e != nil {
		jsonError(w, http.StatusInternalServerError, "重新下载失败")
		return
	}
	if _, e = tx.Exec("update episodes set generation=?, status='queued', entry=null, error=null, attempts=0, retry_at=0, bytes=0, total=0, completed=0 where item_id=?", nextGen, id); e != nil {
		jsonError(w, http.StatusInternalServerError, "重新下载失败")
		return
	}
	if e = tx.Commit(); e != nil {
		jsonError(w, http.StatusInternalServerError, "重新下载失败")
		return
	}
	for key, cancel := range s.cancel {
		if strings.HasPrefix(key, id+"/") {
			cancel()
		}
	}
	if e = s.clean(id, gen); e != nil {
		log.Printf("redownload cleanup deferred item=%s gen=%d: %v", id, gen, e)
	}
	jsonOut(w, map[string]any{"success": true, "generation": nextGen})
}
func (s *service) catalog(ctx context.Context, id string, gen int, src source, vod string) error {
	u, e := url.Parse(src.URL)
	if e != nil {
		return e
	}
	q := u.Query()
	q.Set("ac", "videolist")
	q.Set("ids", vod)
	u.RawQuery = q.Encode()
	res, e := s.fetch(ctx, u.String(), "GET", "")
	if e != nil {
		return e
	}
	defer res.Body.Close()
	var data struct {
		List []struct {
			Play string `json:"vod_play_url"`
		}
	}
	b, e := bounded(res.Body, 8<<20)
	if e != nil || res.StatusCode != 200 || json.Unmarshal(b, &data) != nil || len(data.List) == 0 {
		return errors.New("catalog unavailable")
	}
	type episode struct{ title, raw string }
	var chosen []episode
	for _, group := range strings.Split(data.List[0].Play, "$$$") {
		var set []episode
		hls := false
		for _, line := range strings.Split(group, "#") {
			k, v, ok := strings.Cut(line, "$")
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if ok && k != "" && (strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://")) {
				set = append(set, episode{k, v})
				hls = hls || extension(v) == ".m3u8"
			}
		}
		if len(chosen) == 0 || hls {
			chosen = set
		}
		if hls {
			break
		}
	}
	if len(chosen) == 0 || len(chosen) > 10000 {
		return errors.New("invalid episode list")
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	resDB, e := tx.Exec("update items set next_check=?,error=null where id=? and generation=? and favorite=1", now()+refreshMillis(), id, gen)
	if e != nil {
		return e
	}
	if n, _ := resDB.RowsAffected(); n == 0 {
		return nil
	}
	seen := map[string]bool{}
	for i, ep := range chosen {
		if seen[ep.title] {
			return errors.New("duplicate episode")
		}
		seen[ep.title] = true
		_, e = tx.Exec(`insert into episodes(id,item_id,episode_key,title,ordinal,url,generation) values(?,?,?,?,?,?,?) on conflict(item_id,episode_key) do update set title=excluded.title,ordinal=excluded.ordinal,url=case when episodes.status='ready' then episodes.url else excluded.url end`, digest(id + "\n" + ep.title)[:32], id, ep.title, ep.title, i, ep.raw, gen)
		if e != nil {
			return e
		}
	}
	return tx.Commit()
}

func refreshMillis() int64 {
	value, err := strconv.ParseInt(env("LIBRARY_REFRESH_MS", "1800000"), 10, 64)
	if err != nil {
		return 1800000
	}
	return max(value, 60000)
}
