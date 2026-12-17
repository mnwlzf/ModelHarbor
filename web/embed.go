// Package web embeds the built React admin console and serves it for SPA routes.
//
// The Go binary stays a single deployable artifact (DEC-004). The frontend is
// built with `npm run build` in this directory before `go build`.
package web

import (
	"compress/gzip"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var embedded embed.FS

// Handler serves built assets and falls back to index.html for client routes.
// It is the browser-entry handler; every management API remains behind the Go
// admin authentication middleware.
func Handler() http.Handler {
	dist, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic("web: embedded dist is missing: " + err.Error())
	}
	assets := http.FileServer(http.FS(dist))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// FR-UX-021: an uncompressed 300 kB script costs seconds on a remote link.
		// Text assets are gzipped on the fly; Range and HEAD requests keep the raw
		// body so Content-Length and byte ranges stay correct.
		w.Header().Add("Vary", "Accept-Encoding")
		gz := newGzipWriter(w, r, compressiblePath(r.URL.Path))
		defer gz.Close()
		w = gz

		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean != "" {
			if info, err := fs.Stat(dist, clean); err == nil && !info.IsDir() {
				if strings.Contains(path.Base(clean), ".") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				assets.ServeHTTP(w, r)
				return
			}
			// A missing file with an extension is an asset 404, not a client route.
			if strings.Contains(path.Base(clean), ".") {
				http.NotFound(w, r)
				return
			}
		}

		// SPA deep links (for example /upstream) get the application shell.
		index, err := fs.ReadFile(dist, "index.html")
		if err != nil {
			http.Error(w, "frontend is not built", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(index)
	})
}

// compressiblePath reports whether a path is worth compressing. Only text
// payloads are gzipped; images and fonts are already compressed.
func compressiblePath(urlPath string) bool {
	switch strings.ToLower(path.Ext(urlPath)) {
	case ".js", ".mjs", ".css", ".html", ".json", ".map", ".svg", ".txt", ".webmanifest":
		return true
	case "":
		// No extension means the SPA shell (index.html) for a client route.
		return true
	default:
		return false
	}
}

// gzipWriter compresses a text response when the client accepts gzip. It never
// touches 304/204/206 responses, and it drops Content-Length because the encoded
// length is unknown up front.
type gzipWriter struct {
	http.ResponseWriter
	enabled     bool
	wroteHeader bool
	gz          *gzip.Writer
}

func newGzipWriter(w http.ResponseWriter, r *http.Request, compressible bool) *gzipWriter {
	accepted := strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
	headOrRange := r.Method == http.MethodHead || r.Header.Get("Range") != ""
	return &gzipWriter{ResponseWriter: w, enabled: compressible && accepted && !headOrRange}
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	if g.enabled && code != http.StatusNotModified && code != http.StatusNoContent &&
		code != http.StatusPartialContent {
		header := g.ResponseWriter.Header()
		header.Del("Content-Length")
		header.Set("Content-Encoding", "gzip")
		g.gz = gzip.NewWriter(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipWriter) Write(data []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.gz != nil {
		return g.gz.Write(data)
	}
	return g.ResponseWriter.Write(data)
}

// Flush keeps streaming responses working when this writer is in the chain.
func (g *gzipWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if flusher, ok := g.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (g *gzipWriter) Close() {
	if g.gz != nil {
		_ = g.gz.Close()
	}
}
