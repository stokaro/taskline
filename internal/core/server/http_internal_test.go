package server

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
)

func TestHTTPServerBudgets(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	srv := newHTTPServer(http.NotFoundHandler(), tls.Certificate{})
	c.Assert(srv.TLSConfig.MinVersion, qt.Equals, uint16(tls.VersionTLS13))
	c.Assert(srv.ReadHeaderTimeout, qt.Equals, 5*time.Second)
	c.Assert(srv.ReadTimeout, qt.Equals, 15*time.Second)
	c.Assert(srv.WriteTimeout, qt.Equals, 20*time.Second)
	c.Assert(srv.IdleTimeout, qt.Equals, time.Minute)
	c.Assert(srv.MaxHeaderBytes, qt.Equals, 32<<10)
}

func TestDrainClosesRequestAfterGrace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, http.NoBody)
	c.Assert(err, qt.IsNil)
	done := make(chan error, 1)
	go func() {
		resp, callErr := server.Client().Do(req)
		if callErr == nil {
			callErr = resp.Body.Close()
		}
		done <- callErr
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("request did not start")
	}
	// The test server has no write timeout. The grace period is zero.
	closed := make(chan error, 1)
	closed <- http.ErrServerClosed
	c.Assert(drain(ctx, server.Config, closed), qt.ErrorIs, context.DeadlineExceeded)
	c.Assert(<-done, qt.IsNotNil)
	c.Assert(ctx.Err(), qt.IsNil)
}

func TestBrowserAssetUsesTheEmbeddedRepresentation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	asset, err := browserFiles.ReadFile("web/main.js")
	c.Assert(err, qt.IsNil)
	for _, tc := range []struct {
		requested string
		status    int
		expected  []byte
	}{{"", http.StatusOK, asset}, {"bytes=8-23", http.StatusPartialContent, asset[8:24]}} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/main.js", nil)
		if tc.requested != "" {
			req.Header.Set("Range", tc.requested)
		}
		w := httptest.NewRecorder()
		browserAsset(w, req)
		c.Assert(w.Code, qt.Equals, tc.status)
		c.Assert(w.Body.Bytes(), qt.DeepEquals, tc.expected)
		c.Assert(w.Header().Get("Content-Type"), qt.Equals, "text/javascript; charset=utf-8")
	}
}
