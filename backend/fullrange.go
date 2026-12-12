package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
)

const maxRangeChunks = 64

var byteRange = regexp.MustCompile(`(?i)^bytes ([0-9]+)-([0-9]+)/([0-9]+)$`)

func parseByteRange(h string) (start, last, size int64, ok bool) {
	fields := byteRange.FindStringSubmatch(h)
	if fields == nil {
		return 0, 0, 0, false
	}
	var e1, e2, e3 error
	start, e1 = strconv.ParseInt(fields[1], 10, 64)
	last, e2 = strconv.ParseInt(fields[2], 10, 64)
	size, e3 = strconv.ParseInt(fields[3], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || size <= 0 || start < 0 || last < start || last >= size {
		return 0, 0, 0, false
	}
	return start, last, size, true
}

// Some CDNs answer an ordinary GET with a 206 covering the entire object.
func acceptFullRange(res *http.Response) error {
	return completePartialRange(context.Background(), res, nil)
}

// completePartialRange normalizes a 206 response to a full 200 OK body,
// stitching remaining byte ranges via next if the CDN truncated the initial 206.
func completePartialRange(ctx context.Context, res *http.Response, next func(context.Context, int64) (*http.Response, error)) error {
	start, last, size, ok := parseByteRange(res.Header.Get("Content-Range"))
	if !ok {
		return errors.New("incomplete upstream range")
	}
	chunkLen := last + 1
	if start != 0 || res.Uncompressed || (res.ContentLength >= 0 && res.ContentLength != chunkLen) {
		return errors.New("inconsistent upstream range")
	}
	first := &exactBody{ReadCloser: res.Body, remaining: chunkLen}
	if last == size-1 {
		res.Body = first
	} else {
		if next == nil {
			return errors.New("incomplete upstream range")
		}
		res.Body = &rangeStitchBody{
			ctx:       ctx,
			next:      next,
			cur:       first,
			chunkEnd:  last,
			total:     size,
			etag:      res.Header.Get("ETag"),
			lastMod:   res.Header.Get("Last-Modified"),
			chunks:    1,
			maxChunks: maxRangeChunks,
		}
	}
	res.StatusCode = http.StatusOK
	res.Status = "200 OK"
	res.Header.Del("Content-Range")
	res.ContentLength = size
	res.Header.Set("Content-Length", strconv.FormatInt(size, 10))
	return nil
}

type rangeStitchBody struct {
	ctx       context.Context
	next      func(context.Context, int64) (*http.Response, error)
	cur       io.ReadCloser
	offset    int64
	chunkEnd  int64
	total     int64
	etag      string
	lastMod   string
	chunks    int
	maxChunks int
}

func (b *rangeStitchBody) Read(p []byte) (int, error) {
	for {
		if b.cur == nil {
			if b.offset >= b.total {
				return 0, io.EOF
			}
			if b.offset != b.chunkEnd+1 || b.chunks >= b.maxChunks {
				return 0, errors.New("incomplete upstream range")
			}
			resp, err := b.next(b.ctx, b.offset)
			if err != nil {
				return 0, err
			}
			if resp.StatusCode != http.StatusPartialContent || resp.Uncompressed {
				resp.Body.Close()
				return 0, errors.New("unexpected continuation status")
			}
			rStart, rLast, rSize, ok := parseByteRange(resp.Header.Get("Content-Range"))
			if !ok || rStart != b.offset || rSize != b.total || (resp.ContentLength >= 0 && resp.ContentLength != rLast-rStart+1) {
				resp.Body.Close()
				return 0, errors.New("inconsistent continuation range")
			}
			if b.etag != "" {
				if resp.Header.Get("ETag") != b.etag {
					resp.Body.Close()
					return 0, errors.New("upstream ETag changed")
				}
			} else if b.lastMod != "" && resp.Header.Get("Last-Modified") != b.lastMod {
				resp.Body.Close()
				return 0, errors.New("upstream Last-Modified changed")
			}
			b.cur = &exactBody{ReadCloser: resp.Body, remaining: rLast - rStart + 1}
			b.chunkEnd = rLast
			b.chunks++
		}
		n, err := b.cur.Read(p)
		if n > 0 {
			b.offset += int64(n)
		}
		if err == io.EOF {
			closeErr := b.cur.Close()
			b.cur = nil
			if closeErr != nil {
				return n, closeErr
			}
			if b.offset < b.total {
				if n > 0 {
					return n, nil
				}
				continue
			}
			return n, io.EOF
		}
		return n, err
	}
}

func (b *rangeStitchBody) Close() error {
	if b.cur != nil {
		err := b.cur.Close()
		b.cur = nil
		return err
	}
	return nil
}

type exactBody struct {
	io.ReadCloser
	remaining int64
}

func (b *exactBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if int64(n) > b.remaining {
		return 0, errors.New("upstream body exceeds declared range")
	}
	b.remaining -= int64(n)
	if err == io.EOF && b.remaining != 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}
