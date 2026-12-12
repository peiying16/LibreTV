package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var errNoSpace = errors.New("disk reserve reached")

type reservedFile struct {
	file      *os.File
	reserve   uint64
	remaining int64
}

func (f *reservedFile) Write(p []byte) (int, error) {
	if f.remaining < int64(len(p)) {
		var st syscall.Statfs_t
		if e := syscall.Fstatfs(int(f.file.Fd()), &st); e != nil {
			return 0, e
		}
		free := uint64(st.Bavail) * uint64(st.Bsize)
		if free < f.reserve+uint64(len(p)) {
			return 0, errNoSpace
		}
		f.remaining = min(int64(free-f.reserve), 8<<20)
	}
	n, e := f.file.Write(p)
	f.remaining -= int64(n)
	return n, e
}

type job struct {
	id, item, root string
	gen            int
}

func (s *service) worker(ctx context.Context) {
	// A single Go process owns the queue. An interrupted download resumes from published files.
	_, e := s.db.Exec("update episodes set status='queued' where status='downloading'")
	if e != nil {
		log.Print("could not recover download queue")
	}
	slots, _ := strconv.Atoi(env("LIBRARY_CONCURRENT_DOWNLOADS", "2"))
	if slots < 1 || slots > 4 {
		slots = 2
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var active sync.WaitGroup
	defer active.Wait()
	for ctx.Err() == nil {
		s.db.Exec("insert into worker_status(id,heartbeat) values(1,?) on conflict(id) do update set heartbeat=excluded.heartbeat", now())
		var id, vod, sourceJSON string
		var gen int
		if s.db.QueryRow("select id,cleanup_through from items where cleanup_through>0 limit 1").Scan(&id, &gen) == nil {
			s.jobs.Lock()
			s.clean(id, gen)
			s.jobs.Unlock()
		}
		if s.db.QueryRow("select id,generation,source,vod_id from items where favorite=1 and next_check<=? order by next_check limit 1", now()).Scan(&id, &gen, &sourceJSON, &vod) == nil {
			var src source
			json.Unmarshal([]byte(sourceJSON), &src)
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := s.catalog(c, id, gen, src, vod)
			cancel()
			if err != nil {
				s.db.Exec("update items set error='来源刷新失败',next_check=? where id=? and generation=?", now()+60000, id, gen)
			}
		}
		s.jobs.Lock()
		for len(s.cancel) < slots {
			var j job
			e := s.db.QueryRow(`select e.id,e.item_id,e.url,e.generation from episodes e join items i on e.item_id=i.id where i.favorite=1 and i.next_check>0 and e.generation=i.generation and status in ('queued','error','paused') and attempts<5 and retry_at<=? order by i.updated_at desc,ordinal limit 1`, now()).Scan(&j.id, &j.item, &j.root, &j.gen)
			if e != nil {
				break
			}
			result, e := s.db.Exec("update episodes set status='downloading',attempts=attempts+1,error=null where id=? and generation=? and status in ('queued','error','paused')", j.id, j.gen)
			if e != nil {
				break
			}
			if n, _ := result.RowsAffected(); n == 0 {
				continue
			}
			c, cancel := context.WithCancel(ctx)
			key := fmt.Sprintf("%s/%d/%s", j.item, j.gen, j.id)
			s.cancel[key] = cancel
			active.Add(1)
			go func() {
				defer active.Done()
				err := s.download(c, j)
				s.jobs.Lock()
				defer s.jobs.Unlock()
				if c.Err() == nil {
					if errors.Is(err, errNoSpace) {
						s.db.Exec("update episodes set status='paused',attempts=0,retry_at=?,error='磁盘空间不足' where id=? and generation=? and status='downloading'", now()+60000, j.id, j.gen)
					} else if err != nil {
						log.Printf("download failed item=%s ep=%s url=%s: %v", j.item, j.id, j.root, err)
						s.db.Exec("update episodes set status='error',retry_at=?,error='下载失败，稍后重试' where id=? and generation=? and status='downloading'", now()+60000, j.id, j.gen)
					} else {
						s.db.Exec("update episodes set status='ready',entry=? where id=? and generation=? and status='downloading'", assetName(j.root), j.id, j.gen)
					}
				}
				delete(s.cancel, key)
				cancel()
			}()
		}
		s.jobs.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (s *service) download(ctx context.Context, j job) error {
	dir := filepath.Join(s.media, j.item, fmt.Sprintf("g%d", j.gen), j.id)
	s.jobs.Lock()
	e := ctx.Err()
	if e == nil {
		e = os.MkdirAll(dir, 0750)
	}
	s.jobs.Unlock()
	if e != nil {
		return e
	}
	seen := map[string]bool{}
	queue := []string{j.root}
	var size int64
	for i := 0; i < len(queue); i++ {
		if e = ctx.Err(); e != nil {
			return e
		}
		raw := queue[i]
		if seen[raw] {
			continue
		}
		seen[raw] = true
		if len(seen) > 100000 {
			return errors.New("archive too large")
		}
		name := filepath.Join(dir, assetName(raw))
		var manifest []byte
		if f, err := os.Open(name); err == nil {
			var magic [7]byte
			f.ReadAt(magic[:], 0)
			if string(magic[:]) == "#EXTM3U" {
				manifest, e = bounded(f, 4<<20)
			}
			st, se := f.Stat()
			f.Close()
			if e != nil {
				return e
			}
			if se != nil {
				return se
			}
			size += st.Size()
		} else if !os.IsNotExist(err) {
			return err
		} else {
			var disk syscall.Statfs_t
			if err = syscall.Statfs(dir, &disk); err != nil {
				return err
			}
			reserve, _ := strconv.ParseUint(env("LIBRARY_MIN_FREE_BYTES", "67108864"), 10, 64)
			if uint64(disk.Bavail)*uint64(disk.Bsize) < reserve {
				return errNoSpace
			}
			res, err := s.asset(ctx, raw, "")
			if err != nil {
				return err
			}
			rd := bufio.NewReader(res.Body)
			magic, _ := rd.Peek(7)
			var body io.Reader = rd
			if res.StatusCode != 200 {
				res.Body.Close()
				return errors.New("origin unavailable")
			}
			if i == 0 && extension(raw) == ".m3u8" && !bytes.Equal(magic, []byte("#EXTM3U")) {
				res.Body.Close()
				return errors.New("invalid HLS entry")
			}
			if strings.Contains(res.Header.Get("Content-Type"), "text/html") {
				res.Body.Close()
				return errors.New("unexpected HTML response")
			}
			if bytes.Equal(magic, []byte("#EXTM3U")) {
				b, err := bounded(rd, 4<<20)
				if err != nil {
					res.Body.Close()
					return err
				}
				if !bytes.Contains(b, []byte("#EXT-X-STREAM-INF:")) && !bytes.Contains(b, []byte("#EXT-X-ENDLIST")) {
					res.Body.Close()
					return errors.New("unsupported live playlist")
				}
				text, err := normalize(string(b), res.Request.URL.String())
				if err != nil {
					res.Body.Close()
					return err
				}
				manifest = []byte(text)
				body = bytes.NewReader(manifest)
			}
			tmp := name + ".dl"
			f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
			if err != nil {
				res.Body.Close()
				return err
			}
			n, err := io.Copy(&reservedFile{file: f, reserve: reserve}, body)
			closeErr := f.Close()
			res.Body.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				return err
			}
			if n == 0 {
				return errors.New("empty download")
			}
			s.jobs.Lock()
			err = ctx.Err()
			if err == nil {
				err = os.Rename(tmp, name)
			}
			s.jobs.Unlock()
			if err != nil {
				return err
			}
			size += n
		}
		if manifest != nil {
			_, e = rewrite(string(manifest), func(child string) (string, error) {
				if !seen[child] {
					queue = append(queue, child)
				}
				return child, nil
			})
			if e != nil {
				return e
			}
		}
		_, e = s.db.Exec("update episodes set completed=?,total=?,bytes=? where id=? and generation=? and status='downloading'", i+1, len(queue), size, j.id, j.gen)
		if e != nil {
			return e
		}
	}
	return nil
}
