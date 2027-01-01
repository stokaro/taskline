package server_test

import (
	"net/http"
	"testing"

	qt "github.com/frankban/quicktest"
)

func TestWebAssetsStayPublicAndSeparate(t *testing.T) {
	c := qt.New(t)
	cfg, client := setup(t)
	_, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	base, stop := serve(t, cfg)
	defer stop()
	visitor := browser{client: client, base: base}
	for _, path := range []string{"/", "/mark.svg", "/style.css", "/api.js", "/main.js", "/panels.js", "/ui.js", "/push.js", "/sw.js"} {
		cookies := visitor.do(t, http.MethodGet, path, "", http.StatusOK, nil)
		c.Assert(cookies, qt.HasLen, 0)
	}
	for _, path := range []string{"/index.html", "/api.js?token=redacted", "/web/", "/src/main.ts", "/main.js.map", "/access.json"} {
		visitor.do(t, http.MethodGet, path, "", http.StatusNotFound, nil)
	}
	visitor.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusUnauthorized, nil)
}
