package agentcmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/clock"
)

func TestAgentEnrollmentCommand(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	base := t.TempDir()
	var registry agents.Registry
	c.Assert(registry.Bind(filepath.Join(base, "server"), "server", 1, clock.Real{}), qt.IsNil)
	defer registry.Close()
	cmd := agents.Command{Action: "create", ID: "5d904f1d-9f4e-489b-a181-bcf0a4617a26", Name: "Remote"}
	dir := filepath.Join(base, "worker")
	args := []string{"enroll", "-data", dir, "-address", "tasks.example.org:8444"}
	for _, bad := range [][]string{nil, {"other"}, {"enroll"}, {"enroll", "-address"}, {"enroll", "unexpected"}} {
		c.Assert(run(bad, new(bytes.Buffer)), qt.IsNotNil)
	}
	// Allow validation and lock acquisition, but never start a connection
	// to the synthetic enrollment endpoint, even if a flag is ignored.
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	for version := int64(1); version <= 2; version++ {
		result, err := registry.Manage(t.Context(), "owner", cmd)
		c.Assert(err, qt.IsNil)
		raw, err := json.Marshal(result)
		c.Assert(err, qt.IsNil)
		c.Assert(Main(args, bytes.NewReader(raw), io.Discard), qt.Equals, 0)
		c.Assert(run(args, bytes.NewReader(raw)), qt.IsNotNil)
		enrolled, err := agents.LoadHost(dir)
		c.Assert(err, qt.IsNil)
		c.Assert(enrolled.Version, qt.Equals, version)
		c.Assert(enrolled.Token == result.Issued, qt.IsTrue)
		c.Assert(serve(stopped, []string{"-data", dir}), qt.IsNil)
		ca := filepath.Join(base, "missing.pem")
		c.Assert(serve(stopped, []string{"-data", dir, "-ca", ca}), qt.ErrorMatches, "cannot load trusted CA")
		checkReaderOptions(stopped, c, base, dir)
		args = append(args, "-replace")
		cmd = agents.Command{Action: "reset", ID: cmd.ID, Expected: version}
	}
}

func TestWorkerExitStatus(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var out bytes.Buffer
	c.Assert(Main(nil, new(bytes.Buffer), &out), qt.Equals, 1)
	c.Assert(out.String(), qt.Contains, "taskline-agent")
	r, w := io.Pipe()
	c.Assert(r.Close(), qt.IsNil)
	c.Assert(Main(nil, new(bytes.Buffer), w), qt.Equals, 2)
	c.Assert(w.Close(), qt.IsNil)
}

func TestAgentServeRequiresEnrollment(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, args := range [][]string{
		{"serve"}, {"serve", "-data"}, {"serve", "-data", "relative"}, {"serve", "-data", t.TempDir(), "extra"}, {"serve", "-data", t.TempDir()},
	} {
		c.Assert(run(args, new(bytes.Buffer)), qt.IsNotNil)
	}
}

func checkReaderOptions(stopped context.Context, c *qt.C, base, dir string) {
	c.Helper()
	path := filepath.Join(base, "readers.json")
	args := []string{"-data", dir, "-profiles", path, "-ca", filepath.Join(base, "missing.pem")}
	c.Assert(os.WriteFile(path, []byte("[]"), 0o600), qt.IsNil)
	c.Assert(serve(stopped, args), qt.ErrorMatches, "invalid or unavailable private worker profiles")
	row := `[{"connection_id":"00000000-0000-4000-8000-000000000033","profile_id":"00000000-0000-4000-8000-000000000034",
 "reader":{"classification":"read","provider":"slack","resource":"CPLAN","account":"TACME/UONE/acme",
 "executable":"/absolute/path/reader","directory":"/private/work","tool":"read_messages",
 "definition_sha256":"` + strings.Repeat("a", 64) + `"}}]`
	c.Assert(os.WriteFile(path, []byte(row), 0o600), qt.IsNil)
	c.Assert(serve(stopped, args), qt.ErrorMatches, "cannot load trusted CA")
}
