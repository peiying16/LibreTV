package main

import (
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
)

var wholeRange = regexp.MustCompile(`(?i)^bytes 0-([0-9]+)/([0-9]+)$`)

// Some CDNs answer an ordinary GET with a 206 covering the entire object.
func acceptFullRange(res *http.Response) error {
	fields := wholeRange.FindStringSubmatch(res.Header.Get("Content-Range"))
	if fields == nil {
		return errors.New("incomplete upstream range")
	}
	last, e1 := strconv.ParseInt(fields[1], 10, 64)
	size, e2 := strconv.ParseInt(fields[2], 10, 64)
	if e1 != nil || e2 != nil || size <= 0 || last != size-1 || res.Uncompressed || (res.ContentLength >= 0 && res.ContentLength != size) {
		return errors.New("inconsistent upstream range")
	}
	res.Body = &exactBody{ReadCloser: res.Body, remaining: size}
	res.StatusCode = http.StatusOK
	res.Status = "200 OK"
	res.Header.Del("Content-Range")
	res.ContentLength = size
	res.Header.Set("Content-Length", strconv.FormatInt(size, 10))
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
