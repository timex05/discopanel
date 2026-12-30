package handlers

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestFrontendEncoding(t *testing.T) {
	const file = "_app/immutable/app.js"
	largeBr := bytes.Repeat([]byte("b"), 5000)
	h := NewFrontendHandler(fstest.MapFS{
		file:                          {Data: []byte("plain")},
		file + ".br":                  {Data: []byte("brotli")},
		file + ".gz":                  {Data: []byte("gzip")},
		"_app/immutable/large.js":     {Data: bytes.Repeat([]byte("p"), 10000)},
		"_app/immutable/large.js.br":  {Data: largeBr},
		"_app/immutable/gzonly.js":    {Data: []byte("plain-gz")},
		"_app/immutable/gzonly.js.gz": {Data: []byte("gzip-only")},
		"index.html":                  {Data: []byte("index")},
	})
	for _, tc := range []struct{ accept, encoding, body string }{
		{"", "", "plain"},
		{"gzip, deflate, br", "br", "brotli"},
		{"gzip, br;q=0.5", "gzip", "gzip"},
		{"gzip;q=0, br;q=0", "", "plain"},
		{"GZIP", "gzip", "gzip"},
		{"gzip, identity;q=0.5", "gzip", "gzip"},
		{"br;q=0.2, identity", "", "plain"},
		{"br;q=0.2, gzip;q=0, *;q=0.8", "", "plain"},
	} {
		t.Run(tc.accept, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/"+file, nil)
			r.Header.Set("Accept-Encoding", tc.accept)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || w.Body.String() != tc.body ||
				w.Header().Get("Content-Encoding") != tc.encoding ||
				w.Header().Get("Content-Length") != strconv.Itoa(len(tc.body)) ||
				w.Header().Get("Vary") != "Accept-Encoding" ||
				!strings.Contains(w.Header().Get("Content-Type"), "javascript") ||
				!strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
				t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body.String())
			}
		})
	}

	// Fallback from .br to .gz when only .gz exists.
	r := httptest.NewRequest("GET", "/_app/immutable/gzonly.js", nil)
	r.Header.Set("Accept-Encoding", "br, gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || w.Body.String() != "gzip-only" {
		t.Fatalf("gz fallback got %d %v %q", w.Code, w.Header(), w.Body.String())
	}

	// Precompressed HEAD and >2 KB GET responses over HTTP must preserve Content-Length.
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequest(method, srv.URL+"/_app/immutable/large.js", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept-Encoding", "br")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK ||
			resp.Header.Get("Content-Encoding") != "br" ||
			resp.ContentLength != int64(len(largeBr)) ||
			resp.Header.Get("Content-Length") != strconv.Itoa(len(largeBr)) {
			t.Fatalf("%s large.js got %d len=%d hdr=%v", method, resp.StatusCode, resp.ContentLength, resp.Header)
		}
		if method == http.MethodGet && !bytes.Equal(body, largeBr) {
			t.Fatalf("GET body length = %d, want %d", len(body), len(largeBr))
		}
		if method == http.MethodHead && len(body) != 0 {
			t.Fatalf("HEAD returned %d body bytes", len(body))
		}
	}

	r = httptest.NewRequest("GET", "/servers/unknown", nil)
	r.Header.Set("Accept-Encoding", "br")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Body.String() != "index" || w.Header().Get("Content-Encoding") != "" {
		t.Fatal(w)
	}

	// Range requests on precompressed assets must keep 206 Partial Content length.
	r = httptest.NewRequest("GET", "/_app/immutable/large.js", nil)
	r.Header.Set("Accept-Encoding", "br")
	r.Header.Set("Range", "bytes=0-99")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Header().Get("Content-Length") != "100" || w.Body.Len() != 100 {
		t.Fatalf("range got %d hdr=%v len=%d", w.Code, w.Header(), w.Body.Len())
	}
}
