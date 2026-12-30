package domain_test

import (
	"strings"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func evidenceRefs(c *qt.C, n int) []domain.EvidenceRef {
	c.Helper()
	out := make([]domain.EvidenceRef, n)
	for i := range out {
		id, err := domain.EvidenceIDFrom(uuid.UUID{6: 0x40, 8: 0x80, 15: byte(i + 1)})
		c.Assert(err, qt.IsNil)
		out[i] = domain.EvidenceRef{Evidence: id, Revision: 1}
	}
	return out
}

func TestContextItemsAreChecked(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	valid := domain.ContextItem{
		Workspace: parsed(c, domain.ParseWorkspaceID), ID: parsed(c, domain.ParseContextItemID), Revision: 1,
		RecordedBy: parsed(c, domain.ParsePrincipalID), ObservedAt: at, RecordedAt: at,
		Statement: domain.ContextStatement{Kind: domain.ContextFact, State: domain.ContextCurrent, Text: "Due Friday"},
	}
	for name, tc := range map[string]struct {
		edit  func(*domain.ContextItem)
		field string
	}{
		"a fact":                  {func(*domain.ContextItem) {}, ""},
		"a decision":              {func(i *domain.ContextItem) { i.Statement.Kind = domain.ContextDecision }, ""},
		"a proposal":              {func(i *domain.ContextItem) { i.Statement.State = domain.ContextProposed }, ""},
		"no workspace":            {func(i *domain.ContextItem) { i.Workspace = domain.WorkspaceID{} }, "id"},
		"no ID":                   {func(i *domain.ContextItem) { i.ID = domain.ContextItemID{} }, "id"},
		"no author":               {func(i *domain.ContextItem) { i.RecordedBy = domain.PrincipalID{} }, "id"},
		"revision 0":              {func(i *domain.ContextItem) { i.Revision = 0 }, "id"},
		"never observed":          {func(i *domain.ContextItem) { i.ObservedAt = time.Time{} }, "observed_at"},
		"never recorded":          {func(i *domain.ContextItem) { i.RecordedAt = time.Time{} }, "observed_at"},
		"observed after it":       {func(i *domain.ContextItem) { i.ObservedAt = at.Add(1) }, "observed_at"},
		"no text":                 {func(i *domain.ContextItem) { i.Statement.Text = " " }, "text"},
		"a text too long":         {func(i *domain.ContextItem) { i.Statement.Text = strings.Repeat("t", 1001) }, "text"},
		"the longest text":        {func(i *domain.ContextItem) { i.Statement.Text = strings.Repeat("t", 1000) }, ""},
		"a reason too long":       {func(i *domain.ContextItem) { i.Statement.Reason = strings.Repeat("r", 501) }, "reason"},
		"the longest reason":      {func(i *domain.ContextItem) { i.Statement.Reason = strings.Repeat("r", 500) }, ""},
		"no kind":                 {func(i *domain.ContextItem) { i.Statement.Kind = "" }, "kind"},
		"an unknown state":        {func(i *domain.ContextItem) { i.Statement.State = "lost" }, "state"},
		"disputed with no reason": {func(i *domain.ContextItem) { i.Statement.State = domain.ContextDisputed }, "reason"},
		"disputed": {func(i *domain.ContextItem) {
			i.Statement.State, i.Statement.Reason = domain.ContextDisputed, "Sam disagrees"
		}, ""},
		"an end alone":    {func(i *domain.ContextItem) { i.Statement.EffectiveUntil = at }, ""},
		"a start alone":   {func(i *domain.ContextItem) { i.Statement.EffectiveFrom = at }, ""},
		"an empty period": {func(i *domain.ContextItem) { i.Statement.EffectiveFrom, i.Statement.EffectiveUntil = at, at }, "effective_until"},
		"a period":        {func(i *domain.ContextItem) { i.Statement.EffectiveFrom, i.Statement.EffectiveUntil = at, at.Add(1) }, ""},
		"the most evidence": {func(i *domain.ContextItem) {
			i.Statement.Evidence = evidenceRefs(c, domain.MaxContextEvidence)
		}, ""},
		"too much evidence": {func(i *domain.ContextItem) {
			i.Statement.Evidence = evidenceRefs(c, domain.MaxContextEvidence+1)
		}, "evidence"},
		"evidence cited twice": {func(i *domain.ContextItem) {
			i.Statement.Evidence = append(evidenceRefs(c, 2), evidenceRefs(c, 1)...)
		}, "evidence"},
		"evidence at revision 0": {func(i *domain.ContextItem) {
			i.Statement.Evidence = evidenceRefs(c, 1)
			i.Statement.Evidence[0].Revision = 0
		}, "evidence"},
		"evidence without an ID": {func(i *domain.ContextItem) { i.Statement.Evidence = []domain.EvidenceRef{{Revision: 1}} }, "evidence"},
	} {
		item := valid
		tc.edit(&item)
		checkField(c, name, item.Check(), tc.field)
	}
}

func TestStatementValidityIsHalfOpen(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	start := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	s := domain.ContextStatement{EffectiveFrom: start, EffectiveUntil: end}
	c.Assert(s.OutsideWindow(start.Add(-1)), qt.Equals, "future")
	c.Assert(s.OutsideWindow(start), qt.Equals, "")
	c.Assert(s.OutsideWindow(end.Add(-1)), qt.Equals, "")
	c.Assert(s.OutsideWindow(end), qt.Equals, "expired")
	c.Assert(s.OutsideWindow(end.Add(1)), qt.Equals, "expired")
	s.EffectiveUntil = time.Time{}
	c.Assert(s.OutsideWindow(end), qt.Equals, "")
	s.EffectiveFrom = time.Time{}
	c.Assert(s.OutsideWindow(start), qt.Equals, "")
}

func TestRetentionPinsExactlyOneFieldAndOneSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	valid := domain.ContextItem{
		Workspace: parsed(c, domain.ParseWorkspaceID), ID: parsed(c, domain.ParseContextItemID), Revision: 1,
		Target:     domain.TaskContext(parsed(c, domain.ParseTaskID)),
		RecordedBy: parsed(c, domain.ParsePrincipalID), ObservedAt: at, RecordedAt: at,
		Statement: domain.ContextStatement{
			Kind: domain.ContextDecision, State: domain.ContextCurrent, Text: "Keep the task deadline",
			KeepField: "deadline", TaskRevision: 1, Evidence: evidenceRefs(c, 1),
		},
	}
	c.Assert(valid.Check(), qt.IsNil)
	for name, edit := range map[string]func(*domain.ContextItem){
		"wrong scope":      func(i *domain.ContextItem) { i.Target = domain.GroupContext(parsed(c, domain.ParseGroupID)) },
		"workspace":        func(i *domain.ContextItem) { i.Target = domain.ContextTarget{} },
		"missing field":    func(i *domain.ContextItem) { i.Statement.KeepField = "" },
		"unknown field":    func(i *domain.ContextItem) { i.Statement.KeepField = "title" },
		"missing revision": func(i *domain.ContextItem) { i.Statement.TaskRevision = 0 },
		"fact":             func(i *domain.ContextItem) { i.Statement.Kind = domain.ContextFact },
		"proposal":         func(i *domain.ContextItem) { i.Statement.State = domain.ContextProposed },
		"missing proof":    func(i *domain.ContextItem) { i.Statement.Evidence = nil },
		"extra source":     func(i *domain.ContextItem) { i.Statement.Evidence = evidenceRefs(c, 2) },
		"future":           func(i *domain.ContextItem) { i.Statement.EffectiveFrom = at },
		"expiry":           func(i *domain.ContextItem) { i.Statement.EffectiveUntil = at },
	} {
		item := valid
		edit(&item)
		c.Check(item.Check(), qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", name))
	}
}
