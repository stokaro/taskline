package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
)

func TestAgentBudgetBindings(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "bindings.json")
	cfg := Config{Directory: Directory(dir), AgentBudgets: path}
	opts := core.Options{Clock: clock.Real{}}
	const profile = "00000000-0000-4000-8000-000000000033"
	const cred = "00000000-0000-4000-8000-000000000034"
	const valid = `{"` + profile + `":{"engine":"claude","credential_id":"` + cred + `"}}`
	c.Assert(os.WriteFile(path, []byte(valid), 0o600), qt.IsNil)
	c.Assert(initJobs(&cfg, &opts), qt.IsNotNil)
	cfg.AgentAddress = "127.0.0.1:0"
	cfg.AgentBudgets = "bindings.json"
	c.Assert(initJobs(&cfg, &opts), qt.IsNotNil)
	cfg.AgentBudgets = path
	for _, bad := range []string{
		"{}", "null", "[", strings.Replace(valid, profile, "bad", 1), strings.Replace(valid, cred, "bad", 1),
		strings.Replace(valid, "claude", "other", 1), strings.Replace(valid, `"engine"`, `"key":"test","engine"`, 1),
	} {
		c.Assert(os.WriteFile(path, []byte(bad), 0o600), qt.IsNil)
		c.Assert(initJobs(&cfg, &opts), qt.IsNotNil)
		c.Assert(cfg.Coordinator, qt.IsNil)
	}
	c.Assert(os.WriteFile(path, []byte(valid), 0o600), qt.IsNil)
	c.Assert(initJobs(&cfg, &opts), qt.IsNil)
	c.Assert(cfg.Coordinator, qt.IsNotNil)
	c.Assert(opts.AgentJobs, qt.IsNotNil)
	c.Assert(opts.AgentBudgets[profile].Credential, qt.Equals, cred)
	c.Assert(opts.AgentBudgets[profile].Engine, qt.Equals, "claude")
	first := opts.AgentJobs
	c.Assert(initJobs(&cfg, &opts), qt.IsNil)
	c.Assert(opts.AgentJobs, qt.Equals, first)
	cfg.Coordinator = nil
	c.Assert(os.WriteFile(path, []byte(strings.Replace(valid, "claude", "codex", 1)), 0o600), qt.IsNil)
	c.Assert(initJobs(&cfg, &opts), qt.IsNil)
	c.Assert(opts.AgentBudgets[profile].Engine, qt.Equals, "codex")
	cfg.AgentAddress = ""
	cfg.AgentBudgets = ""
	cfg.Coordinator = nil
	c.Assert(initJobs(&cfg, &opts), qt.IsNil)
	c.Assert(cfg.Coordinator, qt.IsNil)
}
