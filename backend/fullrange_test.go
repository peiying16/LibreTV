package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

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
