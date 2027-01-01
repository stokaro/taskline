package servercmd

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core/server"
)

func TestServerHealthAndBackup(t *testing.T) {
	c := qt.New(t)
	root := shortRoot(c)
	data := filepath.Join(root, "server")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c.Assert(run(ctx, []string{"init", "-data", data}, io.Discard), qt.IsNil)
	seed := httptest.NewTLSServer(http.NotFoundHandler())
	cert := seed.TLS.Certificates[0]
	seed.Close()
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	c.Assert(err, qt.IsNil)
	ready := make(chan net.Addr, 1)
	cfg := server.Config{
		Directory: server.Directory(data), Runtime: filepath.Join(data, "run"),
		Origin: "https://tasks.example.org", Address: "127.0.0.1:0", Key: filepath.Join(root, "key"), Cert: filepath.Join(root, "cert"),
		Ready: func(addr net.Addr) { ready <- addr },
	}
	c.Assert(os.WriteFile(cfg.Key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600), qt.IsNil)
	c.Assert(os.WriteFile(cfg.Cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600), qt.IsNil)
	done := make(chan error, 1)
	go func() { done <- cfg.Serve(ctx) }()
	select {
	case <-ready:
	case failure := <-done:
		t.Fatalf("server exited before ready: %v", failure)
	case <-ctx.Done():
		t.Fatal("server startup timed out")
	}
	defer func() { cancel(); c.Check(<-done, qt.IsNil) }()
	var out bytes.Buffer
	c.Assert(run(ctx, []string{"health", "-data", data}, &out), qt.IsNil)
	c.Assert(out.String(), qt.Contains, "running schema ")
	out.Reset()
	dest := filepath.Join(root, "copy.sqlite")
	args := []string{"backup", "-runtime", cfg.Runtime, "-data", data, "-out", dest}
	c.Assert(run(ctx, args, &out), qt.IsNil)
	info, err := os.Stat(dest)
	c.Assert(err, qt.IsNil)
	c.Assert(info.Size() > 0, qt.IsTrue)
	c.Assert(out.Len() > 0, qt.IsTrue)
	c.Assert(run(ctx, args, io.Discard), qt.IsNotNil)
}

// Keep the socket name within Darwin's Unix socket path limit.
func shortRoot(c *qt.C) string {
	c.Helper()
	root, err := os.MkdirTemp("/tmp", "tl-ops")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(root), qt.IsNil) })
	return root
}
