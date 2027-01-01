package agentcmd

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"path/filepath"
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
		c.Assert(serve([]string{"-data", dir, "-ca", filepath.Join(base, "missing.pem")}), qt.ErrorMatches, "cannot load trusted CA")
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
