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
