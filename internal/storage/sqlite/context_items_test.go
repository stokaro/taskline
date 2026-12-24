package sqlite_test

import (
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestContextItemsKeepVersionsAndRecheckOnlyTheirEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("a", "Review date December 10", 1)
	e.put("b", "Release lead assigned", 2)
	e.scan(c)
	first := recordSourceContextItem(c, e, "a", "The review is December 10.", domain.ContextTarget{})
	second := recordSourceContextItem(c, e, "b", "The release lead was chosen.", domain.ContextTarget{})
	a := first.Statement.Evidence[0]
	e.put("a", "Review date December 12", 11)
	e.scan(c)

	page, err := e.svc.ListContextItems(bounded(c), e.owner, application.ListContextItems{Workspace: e.ws, Evidence: a.Evidence, Limit: 1})
	c.Assert(err, qt.IsNil)
	c.Assert(page.More, qt.IsFalse)
	c.Assert(page.Items, qt.HasLen, 1)
	same(c, page.Items[0].Item, first)
	c.Assert(page.Items[0].Verification, qt.Equals, application.ContextVerificationDue)
	other, err := e.svc.GetContextItem(bounded(c), e.owner, e.ws, second.ID, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(other.Verification, qt.Equals, application.ContextVerified)

	cmd := application.RecordContextItem{Workspace: e.ws, Key: e.f.key(), ID: first.ID, Expected: first.Revision, Statement: first.Statement}
	_, err = e.svc.RecordContextItem(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	cmd.Key = e.f.key()
	cmd.Statement.State, cmd.Statement.Reason = domain.ContextDisputed, "The source shows a different date."
	res, err := e.svc.RecordContextItem(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	repeated, err := e.svc.RecordContextItem(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(repeated.Replayed, qt.IsTrue)
	same(c, repeated.Entity, res.Entity)
	old, err := e.svc.GetContextItem(bounded(c), e.owner, e.ws, first.ID, first.Revision)
	c.Assert(err, qt.IsNil)
	same(c, old.Item, first)

	backup := filepath.Join(c.TempDir(), "context.sqlite")
	backUp(c, e.s, backup)
	_, want := export(c, e.s)
	c.Assert(e.s.Close(), qt.IsNil)
	r, err := sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	for _, table := range []string{"context_items", "context_item_versions", "context_item_evidence"} {
		c.Assert(r.Manifest.Tables[table], qt.Equals, want.Tables[table])
	}
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	head, err := e.svc.GetContextItem(bounded(c), e.owner, e.ws, first.ID, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(head.Item.Statement.State, qt.Equals, domain.ContextDisputed)
	c.Assert(head.Verification, qt.Equals, application.ContextVerificationDue)
}

func recordSourceContextItem(c *qt.C, e *collectionEnv, external, text string, target domain.ContextTarget) domain.ContextItem {
	c.Helper()
	var refs []domain.EvidenceRef
	proposals := e.proposals(c)
	for i := range proposals {
		evidence := &proposals[i].Evidence
		if evidence.ExternalID == external {
			refs = append(refs, domain.EvidenceRef{Evidence: evidence.ID, Revision: evidence.Revision})
		}
	}
	c.Assert(refs, qt.HasLen, 1)
	res, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Target: target, Statement: domain.ContextStatement{
			Kind: domain.ContextFact, State: domain.ContextCurrent, Text: text, Evidence: refs,
		},
	})
	c.Assert(err, qt.IsNil)
	item, ok := res.Entity.(application.ContextItemEntity)
	c.Assert(ok, qt.IsTrue)
	return item.Item
}

// TestAContextItemKeepsEveryCitation: an item that cites two sources reads
// back with both, and is a dependent of each.
func TestAContextItemKeepsEveryCitation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("a", "Review date December 10", 1)
	e.put("b", "Release lead assigned", 2)
	e.scan(c)
	var refs []domain.EvidenceRef
	for _, p := range e.proposals(c) {
		refs = append(refs, domain.EvidenceRef{Evidence: p.Evidence.ID, Revision: p.Evidence.Revision})
	}
	c.Assert(refs, qt.HasLen, 2)
	_, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Statement: domain.ContextStatement{
			Kind: domain.ContextFact, State: domain.ContextCurrent, Text: "The lead reviews on December 10.", Evidence: refs,
		},
	})
	c.Assert(err, qt.IsNil)
	for _, ref := range refs {
		page, err := e.svc.ListContextItems(bounded(c), e.owner, application.ListContextItems{Workspace: e.ws, Evidence: ref.Evidence})
		c.Assert(err, qt.IsNil)
		c.Assert(page.Items, qt.HasLen, 1)
		c.Assert(page.Items[0].Item.Statement.Evidence, qt.HasLen, 2)
	}
}
