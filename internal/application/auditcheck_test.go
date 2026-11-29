package application_test

import (
	"regexp"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
)

// TestCheckAuditRecord covers each pair of an outcome and a client kind,
// with the reasons this build gives it and some it does not.
func TestCheckAuditRecord(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const (
		applied   = application.OutcomeApplied
		unchanged = application.OutcomeUnchanged
		denied    = application.OutcomeDenied
		local     = application.ClientLocal
		mcpClient = application.ClientMCP
		system    = application.ClientSystem
	)
	valid := []application.AuditRecord{
		{Outcome: applied, ClientKind: local},
		{Outcome: applied, ClientKind: mcpClient},
		{Outcome: applied, ClientKind: system, Reason: application.ReasonTZRulesChanged},
		{Outcome: unchanged, ClientKind: local, Reason: application.ReasonUnchanged},
		{Outcome: unchanged, ClientKind: mcpClient, Reason: application.ReasonUnchanged},
		{Outcome: denied, ClientKind: mcpClient, Reason: application.ReasonMissingScope},
		{Outcome: denied, ClientKind: mcpClient, Reason: application.ReasonOwnerOnly},
	}
	for _, r := range valid {
		c.Assert(application.CheckAuditRecord(r), qt.IsNil, qt.Commentf("%+v", r))
	}
	invalid := map[string]application.AuditRecord{
		`unknown client kind "cron"`: {Outcome: applied, ClientKind: "cron"},
		`unknown outcome "failed"`:   {Outcome: "failed", ClientKind: local},
		// A replay writes no audit record, so none has its outcome.
		`an audit record has no outcome already_applied`: {Outcome: application.OutcomeAlreadyApplied, ClientKind: local},
		`the reason "tz_rules_changed" does not go with the outcome applied and the client kind local`: {
			Outcome: applied, ClientKind: local, Reason: application.ReasonTZRulesChanged,
		},
		`the reason "" does not go with the outcome applied and the client kind system`: {Outcome: applied, ClientKind: system},
		`the reason "unchanged" does not go with the outcome applied and the client kind system`: {
			Outcome: applied, ClientKind: system, Reason: application.ReasonUnchanged,
		},
		`the reason "unchanged" does not go with the outcome unchanged and the client kind system`: {
			Outcome: unchanged, ClientKind: system, Reason: application.ReasonUnchanged,
		},
		`the reason "" does not go with the outcome unchanged and the client kind local`: {Outcome: unchanged, ClientKind: local},
		`the reason "owner_only" does not go with the outcome denied and the client kind local`: {
			Outcome: denied, ClientKind: local, Reason: application.ReasonOwnerOnly,
		},
		`the reason "unchanged" does not go with the outcome denied and the client kind mcp_client`: {
			Outcome: denied, ClientKind: mcpClient, Reason: application.ReasonUnchanged,
		},
	}
	for want, r := range invalid {
		c.Assert(application.CheckAuditRecord(r), qt.ErrorMatches, regexp.QuoteMeta(want), qt.Commentf("%+v", r))
	}
}
