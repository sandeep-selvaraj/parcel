// Package web serves the dashboard: a single-page app built from web/
// (Astro, Tailwind and Preact) and embedded in the binary. It talks to the
// same /api/v1 endpoints as the CLI, authenticating with an API token kept
// in the browser. Run `npm run build` in web/ to regenerate static/.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed static
var files embed.FS

// Handler serves static assets, and index.html for any other path so
// client-side routes like /apps/web work on reload. Files under /assets/
// have content hashes in their names, so browsers may keep them forever.
func Handler() http.Handler {
	root, _ := fs.Sub(files, "static")
	assets := http.FileServer(http.FS(root))
	index, _ := fs.ReadFile(root, "index.html")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h := w.Header()
		// Everything is same-origin; nothing is inline. The token lives
		// in localStorage, so keeping injected script out matters.
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; "+
			"img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")

		p := path.Clean("/" + r.URL.Path)
		if p != "/" && !strings.HasSuffix(p, "/") {
			if f, err := root.Open(strings.TrimPrefix(p, "/")); err == nil {
				st, _ := f.Stat()
				f.Close()
				if st != nil && !st.IsDir() {
					if strings.HasPrefix(p, "/assets/") {
						h.Set("Cache-Control", "public, max-age=31536000, immutable")
					} else {
						h.Set("Cache-Control", "no-cache")
					}
					assets.ServeHTTP(w, r)
					return
				}
			}
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}
