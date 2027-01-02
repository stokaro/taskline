package server

import (
	"bytes"
	"embed"
	"net/http"
	"time"
)

// Browser builds are checked against the protocol by apps/web. Keep
// development files, source maps and directory listings off the origin.
//
//go:embed web/*.js web/*.html web/*.css web/*.svg
var browserFiles embed.FS

func browserAsset(w http.ResponseWriter, r *http.Request) {
	const js = "text/javascript; charset=utf-8"
	files := map[string]struct{ name, media string }{
		"/":          {"web/index.html", "text/html; charset=utf-8"},
		"/mark.svg":  {"web/mark.svg", "image/svg+xml"},
		"/style.css": {"web/style.css", "text/css; charset=utf-8"},
		"/api.js":    {"web/api.js", js},
		"/main.js":   {"web/main.js", js},
		"/panels.js": {"web/panels.js", js},
		"/ui.js":     {"web/ui.js", js},
		"/push.js":   {"web/push.js", js},
		"/sw.js":     {"web/sw.js", js},
	}
	asset, ok := files[r.URL.Path]
	if !ok || r.URL.RawPath != "" || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	body, err := browserFiles.ReadFile(asset.name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", asset.media)
	http.ServeContent(w, r, asset.name, time.Time{}, bytes.NewReader(body))
}
