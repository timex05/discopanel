package handlers

import (
	"io/fs"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

func init() {
	if err := mime.AddExtensionType(".webmanifest", "application/manifest+json"); err != nil {
		panic(err)
	}
}

var apiPrefixes = []string{"/api/", "/discopanel.v1.", "/discopanel.agent.", "/grpc.reflection.", "/connect."}

func NewFrontendHandler(build fs.FS) http.Handler {
	files := http.FS(build)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, prefix := range apiPrefixes {
			if strings.HasPrefix(r.URL.Path, prefix) {
				http.NotFound(w, r)
				return
			}
		}
		if !serveFile(w, r, files, r.URL.Path) && !serveFile(w, r, files, "/index.html") {
			http.NotFound(w, r)
		}
	})
}

func serveFile(w http.ResponseWriter, r *http.Request, files http.FileSystem, name string) bool {
	f, err := files.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		return false
	}
	w.Header().Set("Cache-Control", cachePolicy(name))
	w.Header().Add("Vary", "Accept-Encoding")
	// Serve the build's compressed bytes under the original filename and MIME type.
	if encoding, suffix := preferredEncoding(r.Header.Values("Accept-Encoding")); suffix != "" {
		if compressed, err := files.Open(name + suffix); err == nil {
			defer compressed.Close()
			w.Header().Set("Content-Encoding", encoding)
			f = compressed
		}
	}
	http.ServeContent(w, r, name, stat.ModTime(), f)
	return true
}

func cachePolicy(name string) string {
	if strings.HasPrefix(name, "/_app/immutable/") {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache"
}

// Prefer Brotli when the client gives both formats equal weight.
func preferredEncoding(headers []string) (string, string) {
	weights := map[string]float64{}
	for _, header := range headers {
		for entry := range strings.SplitSeq(header, ",") {
			name, params, err := mime.ParseMediaType(entry)
			if err != nil {
				continue
			}
			weight := 1.0
			if q, ok := params["q"]; ok {
				weight, err = strconv.ParseFloat(q, 64)
				if err != nil || !(weight >= 0 && weight <= 1) {
					continue
				}
			}
			weights[name] = weight
		}
	}
	quality := func(name string) float64 {
		if q, ok := weights[name]; ok {
			return q
		}
		return weights["*"]
	}
	br, gzip := quality("br"), quality("gzip")
	if br > 0 && br >= gzip && br >= weights["identity"] {
		return "br", ".br"
	}
	if gzip > 0 && gzip >= weights["identity"] {
		return "gzip", ".gz"
	}
	return "", ""
}
