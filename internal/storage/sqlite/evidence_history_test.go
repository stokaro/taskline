package sqlite_test

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

func TestEvidenceHistorySeparatesVerificationAndAvailability(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{Mode: fake.ModeWindow})
	e.put("a", "Request for review", 1)
	e.scan(c)
	initial := e.proposals(c)[0].Evidence
	c.Assert(initial.VerifiedAt, qt.Equals, initial.ObservedAt)

	e.f.clock.advance(time.Minute)
	e.resync(c)
	confirmed := e.proposals(c)[0].Evidence
	c.Assert(confirmed.Revision, qt.Equals, initial.Revision)
	c.Assert(confirmed.VerifiedAt.After(initial.VerifiedAt), qt.IsTrue)
	c.Assert(confirmed.VerifiedAt, qt.Equals, confirmed.ObservedAt)

	e.f.clock.advance(time.Minute)
	e.put("a", "Revised request for review", 2)
	e.resync(c)
	edited := e.proposals(c)[0].Evidence
	c.Assert(edited.Revision, qt.Equals, initial.Revision+1)
	c.Assert(edited.VerifiedAt, qt.Equals, edited.ChangedAt)

	e.f.clock.advance(time.Minute)
	e.source.Delete(e.account, e.resource, "a", sourceMinute(21))
	e.resync(c)
	missing := e.proposals(c, domain.ProposalSuperseded)[0].Evidence
	c.Assert(missing.State, qt.Equals, application.EvidenceMissing)
	c.Assert(missing.UpdatedAt, qt.Equals, edited.UpdatedAt)
	c.Assert(missing.ObservedAt, qt.Equals, edited.ObservedAt)
	c.Assert(missing.VerifiedAt, qt.Equals, edited.VerifiedAt)
	c.Assert(missing.ChangedAt.After(edited.ChangedAt), qt.IsTrue)

	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		latest, err := tx.EvidenceRevisions(ctx, e.ws, initial.ID, 0, 2)
		c.Assert(err, qt.IsNil)
		c.Assert(latest, qt.DeepEquals, []application.EvidenceRevision{
			missing.MaterialRevision(contract.ChangeMissing), edited.MaterialRevision(contract.ChangeChanged),
		})
		older, err := tx.EvidenceRevisions(ctx, e.ws, initial.ID, latest[1].Revision, 2)
		c.Assert(err, qt.IsNil)
		c.Assert(older, qt.DeepEquals, []application.EvidenceRevision{initial.MaterialRevision(contract.ChangeNew)})
		return nil
	})
	c.Assert(err, qt.IsNil)
}
