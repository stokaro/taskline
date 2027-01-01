package servercmd

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json/v2"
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
	"github.com/stokaro/taskline/internal/transport/local/ipc"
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
	checkAgentCLI(c, data)
	out.Reset()
	dest := filepath.Join(root, "copy.sqlite")
	args := []string{"backup", "-runtime", cfg.Runtime, "-data", data, "-out", dest}
	c.Assert(run(ctx, args, &out), qt.IsNil)
	info, err := os.Stat(dest)
	c.Assert(err, qt.IsNil)
	c.Assert(info.Size() > 0, qt.IsTrue)
	c.Assert(out.Len() > 0, qt.IsTrue)
	c.Assert(run(ctx, args, io.Discard), qt.IsNotNil)
	checkSupportCLI(c, data, root)
}

func checkSupportCLI(c *qt.C, data, root string) {
	c.Helper()
	args := []string{"support", "-data", data}
	var out bytes.Buffer
	c.Assert(run(c.Context(), args, &out), qt.IsNil)
	c.Assert(out.String(), qt.Contains, `"failed":true`)
	c.Assert(out.String(), qt.Contains, `"last_success"`)
	c.Assert(out.String(), qt.Contains, `"token_version":2`)
	for _, private := range []string{"Travel", "team/alpha", "copy.sqlite", root, "tla_"} {
		c.Assert(out.String(), qt.Not(qt.Contains), private)
	}
	out.Reset()
	path := filepath.Join(root, "review.json")
	args = append(args, "-out", path)
	c.Assert(run(c.Context(), args, &out), qt.IsNil)
	raw, err := os.ReadFile(filepath.Clean(path))
	c.Assert(err, qt.IsNil)
	c.Assert(raw, qt.DeepEquals, out.Bytes())
	c.Assert(run(c.Context(), args, io.Discard), qt.ErrorIs, os.ErrExist)
	c.Assert(run(c.Context(), []string{"support", "-data", data, "-out", "relative"}, io.Discard), qt.IsNotNil)
}

// Keep the socket name within Darwin's Unix socket path limit.
func shortRoot(c *qt.C) string {
	c.Helper()
	root, err := os.MkdirTemp("/tmp", "tl-ops")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(root), qt.IsNil) })
	return root
}

func checkAgentCLI(c *qt.C, data string) {
	c.Helper()
	invoke := func(action string, options ...string) ipc.AgentResult {
		c.Helper()
		var out bytes.Buffer
		args := append([]string{"agents", action, "-data", data}, options...)
		c.Assert(run(c.Context(), args, &out), qt.IsNil)
		var result ipc.AgentResult
		c.Assert(json.Unmarshal(out.Bytes(), &result), qt.IsNil)
		c.Assert(result.Agents, qt.HasLen, 1)
		return result
	}
	grant := `{"connection_id":"00000000-0000-4000-8000-000000000002","profile_id":"00000000-0000-4000-8000-000000000003",` +
		`"capability":"delta","resource":"team/alpha"}`
	first := invoke("create", "-name", "Travel", "-grant", grant)
	c.Assert(len(first.Issued), qt.Equals, 47)
	c.Assert(first.Agents[0].Grants, qt.HasLen, 1)
	listed := invoke("list")
	c.Assert(listed.Issued == "", qt.IsTrue)
	c.Assert(listed.Agents, qt.DeepEquals, first.Agents)
	id := first.Agents[0].ID
	reset := invoke("reset", "-id", id, "-revision", "1")
	c.Assert(reset.Issued != first.Issued, qt.IsTrue)
	c.Assert(run(c.Context(), []string{"agents", "reset", "-data", data, "-id", id, "-revision", "1"}, io.Discard), qt.IsNotNil)
}
