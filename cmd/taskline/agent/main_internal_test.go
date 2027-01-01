package main

import (
	"bytes"
	"encoding/json/v2"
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
		c.Assert(run(args, bytes.NewReader(raw)), qt.IsNil)
		c.Assert(run(args, bytes.NewReader(raw)), qt.IsNotNil)
		enrolled, err := agents.LoadHost(dir)
		c.Assert(err, qt.IsNil)
		c.Assert(enrolled.Version, qt.Equals, version)
		c.Assert(enrolled.Token == result.Issued, qt.IsTrue)
		args = append(args, "-replace")
		cmd = agents.Command{Action: "reset", ID: cmd.ID, Expected: version}
	}
}
