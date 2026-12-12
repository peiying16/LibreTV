package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type trackBody struct {
	io.Reader
	closed bool
}

func (b *trackBody) Close() error {
	b.closed = true
	return nil
}

func TestFullRange(t *testing.T) {
	for _, c := range []struct {
		header, body string
		ok           bool
	}{{"bytes 0-3/4", "abcd", true}, {"bytes 1-3/4", "bcd", false}, {"bytes 0-2/4", "abc", false}, {"bytes 0-3/*", "abcd", false}, {"bytes 0-3/4", "ab", false}, {"bytes 0-3/4", "abcde", false}} {
		r := &http.Response{Header: http.Header{"Content-Range": {c.header}}, ContentLength: -1, Body: io.NopCloser(strings.NewReader(c.body))}
		err := acceptFullRange(r)
		if err == nil {
			_, err = io.ReadAll(r.Body)
		}
		if (err == nil) != c.ok {
			t.Fatalf("%s (%q): %v", c.header, c.body, err)
		}
	}
}

func TestCompletePartialRange(t *testing.T) {
	makeResp := func(status int, cr, etag, lastMod, body string, cl int64) (*http.Response, *trackBody) {
		h := http.Header{}
		if cr != "" {
			h.Set("Content-Range", cr)
		}
		if etag != "" {
			h.Set("ETag", etag)
		}
		if lastMod != "" {
			h.Set("Last-Modified", lastMod)
		}
		tb := &trackBody{Reader: strings.NewReader(body)}
		return &http.Response{
			StatusCode:    status,
			Header:        h,
			ContentLength: cl,
			Body:          tb,
		}, tb
	}

	t.Run("2-chunk stitch with matching ETag", func(t *testing.T) {
		r, _ := makeResp(http.StatusPartialContent, "bytes 0-3/7", `"v1"`, "", "abcd", 4)
		var gotOffsets []int64
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			gotOffsets = append(gotOffsets, offset)
			resp, _ := makeResp(http.StatusPartialContent, "bytes 4-6/7", `"v1"`, "", "efg", 3)
			return resp, nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if r.StatusCode != http.StatusOK || r.ContentLength != 7 || r.Header.Get("Content-Range") != "" || r.Header.Get("Content-Length") != "7" {
			t.Fatalf("unexpected normalized response: status=%d cl=%d headers=%v", r.StatusCode, r.ContentLength, r.Header)
		}
		out, err := io.ReadAll(r.Body)
		if err != nil || string(out) != "abcdefg" {
			t.Fatalf("read failed: out=%q err=%v", out, err)
		}
		if len(gotOffsets) != 1 || gotOffsets[0] != 4 {
			t.Fatalf("unexpected offsets: %v", gotOffsets)
		}
	})

	t.Run("3-chunk stitch with matching ETag", func(t *testing.T) {
		r, _ := makeResp(http.StatusPartialContent, "bytes 0-2/9", `"v3"`, "", "abc", 3)
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			switch offset {
			case 3:
				resp, _ := makeResp(http.StatusPartialContent, "bytes 3-5/9", `"v3"`, "", "def", 3)
				return resp, nil
			case 6:
				resp, _ := makeResp(http.StatusPartialContent, "bytes 6-8/9", `"v3"`, "", "ghi", 3)
				return resp, nil
			default:
				return nil, fmt.Errorf("unexpected offset %d", offset)
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out, err := io.ReadAll(r.Body)
		if err != nil || string(out) != "abcdefghi" {
			t.Fatalf("read failed: out=%q err=%v", out, err)
		}
	})

	t.Run("matching Last-Modified without ETag", func(t *testing.T) {
		lm := "Mon, 07 Dec 2026 05:22:06 GMT"
		r, _ := makeResp(http.StatusPartialContent, "bytes 0-1/5", "", lm, "ab", 2)
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			resp, _ := makeResp(http.StatusPartialContent, "bytes 2-4/5", "", lm, "cde", 3)
			return resp, nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out, err := io.ReadAll(r.Body)
		if err != nil || string(out) != "abcde" {
			t.Fatalf("read failed: out=%q err=%v", out, err)
		}
	})

	t.Run("ETag mismatch closes continuation body", func(t *testing.T) {
		r, _ := makeResp(http.StatusPartialContent, "bytes 0-1/4", `"v1"`, "", "ab", 2)
		var tb2 *trackBody
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			var resp *http.Response
			resp, tb2 = makeResp(http.StatusPartialContent, "bytes 2-3/4", `"v2"`, "", "cd", 2)
			return resp, nil
		})
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		if _, err := io.ReadAll(r.Body); err == nil {
			t.Fatal("expected ETag mismatch error")
		}
		if tb2 == nil || !tb2.closed {
			t.Fatal("expected continuation body to be closed on ETag mismatch")
		}
	})

	t.Run("Last-Modified mismatch without ETag", func(t *testing.T) {
		r, _ := makeResp(http.StatusPartialContent, "bytes 0-1/4", "", "Mon, 07 Dec 2026 05:22:06 GMT", "ab", 2)
		var tb2 *trackBody
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			var resp *http.Response
			resp, tb2 = makeResp(http.StatusPartialContent, "bytes 2-3/4", "", "Tue, 08 Dec 2026 05:22:06 GMT", "cd", 2)
			return resp, nil
		})
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		if _, err := io.ReadAll(r.Body); err == nil {
			t.Fatal("expected Last-Modified mismatch error")
		}
		if tb2 == nil || !tb2.closed {
			t.Fatal("expected continuation body to be closed on Last-Modified mismatch")
		}
	})

	t.Run("continuation returns 200 OK instead of 206", func(t *testing.T) {
		r, _ := makeResp(http.StatusPartialContent, "bytes 0-1/4", `"v1"`, "", "ab", 2)
		var tb2 *trackBody
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			var resp *http.Response
			resp, tb2 = makeResp(http.StatusOK, "", `"v1"`, "", "cd", 2)
			return resp, nil
		})
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		if _, err := io.ReadAll(r.Body); err == nil {
			t.Fatal("expected error when continuation returns 200")
		}
		if tb2 == nil || !tb2.closed {
			t.Fatal("expected continuation body to be closed")
		}
	})

	t.Run("non-contiguous start offset or mismatched total", func(t *testing.T) {
		for _, cr := range []string{"bytes 3-3/4", "bytes 1-3/4", "bytes 2-3/5"} {
			r, _ := makeResp(http.StatusPartialContent, "bytes 0-1/4", `"v1"`, "", "ab", 2)
			var tb2 *trackBody
			err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
				var resp *http.Response
				resp, tb2 = makeResp(http.StatusPartialContent, cr, `"v1"`, "", "cd", -1)
				return resp, nil
			})
			if err != nil {
				t.Fatalf("unexpected setup error: %v", err)
			}
			if _, err := io.ReadAll(r.Body); err == nil {
				t.Fatalf("expected error for Content-Range %q", cr)
			}
			if tb2 == nil || !tb2.closed {
				t.Fatalf("expected continuation body to be closed for %q", cr)
			}
		}
	})

	t.Run("early EOF or excess bytes in chunk", func(t *testing.T) {
		for _, chunk := range []string{"c", "cde"} {
			r, _ := makeResp(http.StatusPartialContent, "bytes 0-1/4", `"v1"`, "", "ab", 2)
			err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
				resp, _ := makeResp(http.StatusPartialContent, "bytes 2-3/4", `"v1"`, "", chunk, 2)
				return resp, nil
			})
			if err != nil {
				t.Fatalf("unexpected setup error: %v", err)
			}
			if _, err := io.ReadAll(r.Body); err == nil {
				t.Fatalf("expected error for chunk body %q", chunk)
			}
		}
	})

	t.Run("exceeding maxChunks limit", func(t *testing.T) {
		total := int64(maxRangeChunks + 1)
		r, _ := makeResp(http.StatusPartialContent, fmt.Sprintf("bytes 0-0/%d", total), `"v1"`, "", "a", 1)
		calls := 0
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			calls++
			resp, _ := makeResp(http.StatusPartialContent, fmt.Sprintf("bytes %d-%d/%d", offset, offset, total), `"v1"`, "", "x", 1)
			return resp, nil
		})
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		if _, err := io.ReadAll(r.Body); err == nil {
			t.Fatal("expected maxChunks error")
		}
		if calls != maxRangeChunks-1 {
			t.Fatalf("expected %d continuation calls before limit, got %d", maxRangeChunks-1, calls)
		}
	})

	t.Run("closing early stops without fetching next chunk", func(t *testing.T) {
		r, tb1 := makeResp(http.StatusPartialContent, "bytes 0-3/8", `"v1"`, "", "abcd", 4)
		called := false
		err := completePartialRange(context.Background(), r, func(_ context.Context, offset int64) (*http.Response, error) {
			called = true
			resp, _ := makeResp(http.StatusPartialContent, "bytes 4-7/8", `"v1"`, "", "efgh", 4)
			return resp, nil
		})
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		buf := make([]byte, 2)
		n, err := r.Body.Read(buf)
		if err != nil || n != 2 || string(buf) != "ab" {
			t.Fatalf("partial read failed: n=%d buf=%q err=%v", n, buf, err)
		}
		if err := r.Body.Close(); err != nil {
			t.Fatalf("close failed: %v", err)
		}
		if !tb1.closed {
			t.Fatal("expected initial body to be closed")
		}
		if called {
			t.Fatal("expected no continuation fetch after early Close()")
		}
	})
}
