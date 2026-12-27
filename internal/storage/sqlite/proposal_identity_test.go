package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestReviewedProposalsKeepOneCanonicalTaskAndCanSeparate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("release", "Review the release", 1)
	e.put("repeat", "Review request in another thread", 2)
	e.put("different", "Review the security policy", 3)
	e.scan(c)
	bySource := func() map[string]application.ProposalView {
		out := map[string]application.ProposalView{}
		pending := e.proposals(c)
		for i := range pending {
			out[pending[i].Evidence.ExternalID] = pending[i]
		}
		return out
	}
	initial := bySource()
	link := func(anchor, member application.ProposalView) {
		_, err := e.svc.AssociateProposals(bounded(c), e.owner, application.AssociateProposals{
			Workspace: e.ws, Key: e.f.key(), Anchor: anchor.Proposal.ID(), AnchorRevision: anchor.Proposal.Revision(),
			Member: member.Proposal.ID(), MemberRevision: member.Proposal.Revision(),
		})
		c.Assert(err, qt.IsNil)
	}
	link(initial["release"], initial["repeat"])
	linked := bySource()
	link(linked["release"], linked["different"])
	linked = bySource()
	candidate := linked["release"].Candidate.ID
	c.Assert(candidate.IsZero(), qt.IsFalse)
	c.Assert(linked["repeat"].Candidate.ID, qt.Equals, candidate)
	c.Assert(linked["different"].Candidate.ID, qt.Equals, candidate)
	ctx := bounded(c)
	results := make(chan error, 2)
	for _, id := range []string{"release", "repeat"} {
		p := linked[id].Proposal
		cmd := application.AcceptProposal{Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision()}
		go func() {
			_, err := e.svc.AcceptProposal(ctx, e.owner, cmd)
			results <- err
		}()
	}
	var accepted, refused int
	for range 2 {
		switch err := <-results; {
		case err == nil:
			accepted++
		case errors.Is(err, domain.ErrValidation):
			refused++
		default:
			c.Fatalf("unexpected proposal acceptance result: %v", err)
		}
	}
	c.Assert(accepted, qt.Equals, 1)
	c.Assert(refused, qt.Equals, 1)
	c.Assert(taskTitles(c, e.f.path), qt.HasLen, 1)
	pending := bySource()
	other, ok := pending["repeat"]
	if !ok {
		other = pending["release"]
	}
	canonical := other.CandidateTask
	c.Assert(canonical.ID().IsZero(), qt.IsFalse)
	c.Assert(other.Candidate.Task, qt.Equals, canonical.ID())
	_, err := e.svc.AttachProposal(ctx, e.owner, application.AttachProposal{
		Workspace: e.ws, Key: e.f.key(), ID: other.Proposal.ID(), ExpectedRevision: other.Proposal.Revision(),
		Task: canonical.ID(), ExpectedTaskRevision: canonical.Revision(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(taskTitles(c, e.f.path), qt.HasLen, 1)
	different := pending["different"].Proposal
	_, err = e.svc.SeparateProposal(ctx, e.owner, application.SeparateProposal{
		Workspace: e.ws, Key: e.f.key(), ID: different.ID(), Expected: different.Revision(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(bySource()["different"].Candidate.ID.IsZero(), qt.IsTrue)
	_, err = e.svc.AcceptProposal(ctx, e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: different.ID(), ExpectedRevision: different.Revision() + 1,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(taskTitles(c, e.f.path), qt.HasLen, 2)
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM proposal_identity_decisions`), qt.DeepEquals, []int{4})
	c.Assert(e.s.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		c.Assert(tx.BindProposalCandidate(ctx, e.ws, candidate, e.f.newTask(e.s, "Another task").ID()), qt.ErrorIs,
			application.ErrRevisionConflict, qt.Commentf("a candidate keeps the task it was bound to"))
		return tx.BindProposalCandidate(ctx, e.ws, candidate, canonical.ID())
	}), qt.IsNil)
	checkRestoredIdentity(c, e, other.Proposal.ID(), application.ProposalCandidate{ID: candidate, Task: canonical.ID()})
}

func checkRestoredIdentity(c *qt.C, e *collectionEnv, proposal domain.ProposalID, want application.ProposalCandidate) {
	c.Helper()
	_, before := export(c, e.s)
	backup := filepath.Join(c.TempDir(), "identity.sqlite")
	backUp(c, e.s, backup)
	c.Assert(e.s.Close(), qt.IsNil)
	_, err := sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	restored := e.f.open()
	c.Assert(restored.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		got, readErr := tx.ProposalCandidate(ctx, e.ws, proposal)
		c.Assert(got, qt.Equals, want)
		return readErr
	}), qt.IsNil)
	_, after := export(c, restored)
	c.Assert(after.Tables["proposal_candidates"], qt.Equals, before.Tables["proposal_candidates"])
	c.Assert(after.Tables["proposal_identity_decisions"], qt.Equals, before.Tables["proposal_identity_decisions"])
}
