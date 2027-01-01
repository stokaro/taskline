package server

import (
	"crypto/tls"
	"net/http"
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
