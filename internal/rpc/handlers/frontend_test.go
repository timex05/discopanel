package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestFrontendEncoding(t *testing.T) {
	const file = "_app/immutable/app.js"
	h := NewFrontendHandler(fstest.MapFS{
		file:         {Data: []byte("plain")},
		file + ".br": {Data: []byte("brotli")},
		file + ".gz": {Data: []byte("gzip")},
		"index.html": {Data: []byte("index")},
	})
	for _, tc := range []struct{ accept, encoding, body string }{
		{"", "", "plain"},
		{"gzip, deflate, br", "br", "brotli"},
		{"gzip, br;q=0.5", "gzip", "gzip"},
		{"gzip;q=0, br;q=0", "", "plain"},
		{"GZIP", "gzip", "gzip"},
		{"gzip, identity;q=0.5", "gzip", "gzip"},
		{"br;q=0.2, identity", "", "plain"},
	} {
		t.Run(tc.accept, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/"+file, nil)
			r.Header.Set("Accept-Encoding", tc.accept)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || w.Body.String() != tc.body ||
				w.Header().Get("Content-Encoding") != tc.encoding ||
				w.Header().Get("Vary") != "Accept-Encoding" ||
				!strings.Contains(w.Header().Get("Content-Type"), "javascript") ||
				!strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
				t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body.String())
			}
		})
	}
	r := httptest.NewRequest("GET", "/servers/unknown", nil)
	r.Header.Set("Accept-Encoding", "br")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Body.String() != "index" || w.Header().Get("Content-Encoding") != "" {
		t.Fatal(w)
	}
}
