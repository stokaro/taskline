package server

import (
	"encoding/json/v2"
	"errors"
	"path/filepath"

	"github.com/stokaro/taskline/internal/agentjobs"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/privfile"
)

func (cfg Config) budgets() (map[string]agents.Budget, error) {
	out := map[string]agents.Budget{}
	if cfg.AgentBudgets == "" {
		return out, nil
	}
	invalid := errors.New("invalid agent budget bindings")
	if cfg.AgentAddress == "" || !filepath.IsAbs(cfg.AgentBudgets) {
		return nil, invalid
	}
	raw, err := privfile.Read(cfg.AgentBudgets, 1<<20)
	if err != nil || json.Unmarshal(raw, &out, json.RejectUnknownMembers(true)) != nil || len(out) == 0 {
		return nil, invalid
	}
	for profile, binding := range out {
		_, pErr := domain.ParseSourceAccessProfileID(profile)
		_, cErr := domain.ParseCredentialID(binding.Credential)
		if pErr != nil || cErr != nil || binding.Engine != "claude" && binding.Engine != "codex" {
			return nil, invalid
		}
	}
	return out, nil
}

func initJobs(cfg *Config, opts *core.Options) error {
	budgets, err := cfg.budgets()
	if err != nil {
		return err
	}
	if cfg.AgentAddress == "" || cfg.Coordinator != nil {
		return nil
	}
	jobs, err := agentjobs.New(cfg.Directory.path("agent-jobs"), opts.Clock)
	if err != nil {
		return err
	}
	opts.AgentJobs = jobs
	opts.AgentBudgets = budgets
	cfg.Coordinator = jobs
	return nil
}
