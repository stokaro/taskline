package servercmd

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
)

func TestExplicitBootstrap(t *testing.T) {
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	var out bytes.Buffer
	for _, args := range [][]string{
		nil,
		{"init"},
		{"init", "-data", "relative"},
		{"rotate", "-data", dir},
		{"serve", "-data", dir},
		{"health", "-data", dir},
		{"backup", "-data", dir},
		{"invalid", "-data", dir},
	} {
		c.Assert(run(t.Context(), args, &out), qt.IsNotNil)
		c.Assert(out.Len(), qt.Equals, 0)
	}
	unique := map[string]bool{}
	for _, action := range []string{"init", "reader", "rotate"} {
		c.Assert(run(t.Context(), []string{action, "-data", dir}, &out), qt.IsNil)
		token := strings.TrimSpace(out.String())
		c.Assert(strings.HasPrefix(token, "tlsrv_"), qt.IsTrue)
		c.Assert(unique[token], qt.IsFalse)
		unique[token] = true
		out.Reset()
	}
	c.Assert(run(t.Context(), []string{"init", "-data", dir}, &out), qt.IsNotNil)
	c.Assert(run(t.Context(), []string{"check", "-data", dir, "-origin", "https://server.example"}, &out), qt.IsNotNil)
	c.Assert(out.Len(), qt.Equals, 0)
}

func TestServerExitStatus(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var out, diagnostic bytes.Buffer
	c.Assert(Main([]string{"init", "-data", filepath.Join(t.TempDir(), "state")}, &out, &diagnostic), qt.Equals, 0)
	c.Assert(strings.HasPrefix(out.String(), "tlsrv_"), qt.IsTrue)
	c.Assert(diagnostic.Len(), qt.Equals, 0)
	out.Reset()
	c.Assert(Main([]string{"init", "-missing"}, &out, &diagnostic), qt.Equals, 1)
	c.Assert(out.Len(), qt.Equals, 0)
	c.Assert(diagnostic.String(), qt.Contains, "missing")
	reader, writer := io.Pipe()
	c.Assert(reader.Close(), qt.IsNil)
	c.Assert(Main(nil, &out, writer), qt.Equals, 2)
	c.Assert(writer.Close(), qt.IsNil)
}

func TestAgentCommandErrors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var out bytes.Buffer
	for _, args := range [][]string{
		{"agents"},
		{"agents", "create", "-data", "relative"},
		{"agents", "create", "-grant", `{"unknown":"value"}`},
		{"agents", "list", "-data", t.TempDir(), "extra"},
		{"agents", "create", "-data", t.TempDir(), "-name", "Travel"},
	} {
		c.Assert(run(t.Context(), args, &out), qt.IsNotNil)
		c.Assert(out.Len(), qt.Equals, 0)
	}
}
