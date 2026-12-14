// Package web embeds the built React admin console and serves it for SPA routes.
//
// The Go binary stays a single deployable artifact (DEC-004). The frontend is
// built with `npm run build` in this directory before `go build`.
package web

import (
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
