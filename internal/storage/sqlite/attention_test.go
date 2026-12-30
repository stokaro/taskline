package sqlite_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func (e *provenanceEnv) prefer(c *qt.C, edit application.AttentionEdit) application.AttentionRule {
	c.Helper()
	cmd := application.SetAttention{Workspace: e.ws, Key: e.f.key(), AttentionEdit: edit}
	result, err := e.svc.SetAttention(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	replay, err := e.svc.SetAttention(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	rule, ok := result.Entity.(application.AttentionRule)
	c.Assert(ok, qt.IsTrue)
	c.Assert(replay.Entity, qt.DeepEquals, rule)
	return rule
}

func TestAttentionPriorityBeforeLimitAndSourceRollback(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	item := contract.Item{
		ExternalID: "due", Version: "v1", Kind: "issue", Title: "Earliest", Status: contract.StatusOpen,
		URL:     e.source.URLPrefixes(contract.Source{Account: e.account, Resource: e.resource})[0] + "due",
		DueDate: "2026-12-10", CreatedAt: sourceMinute(1), UpdatedAt: sourceMinute(1),
	}
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	for i := range 11 {
		for j := range 2 {
			id := fmt.Sprintf("routine-%d-%d", i, j)
			e.put(id, id, 11+i*10+j)
		}
		e.scan(c)
	}
	scope := application.AttentionScope{Kind: "source", ID: e.conn.ID().String()}
	list := func(view string, after domain.ProposalID) application.ProposalPage {
		c.Helper()
		page, err := e.svc.ListProposals(bounded(c), e.owner, application.ListProposals{
			Workspace: e.ws, Attention: view, Limit: 20, After: after,
		})
		c.Assert(err, qt.IsNil)
		return page
	}
	page := list("review", domain.ProposalID{})
	c.Assert(page.Proposals, qt.HasLen, 20)
	c.Assert(page.More, qt.IsTrue)
	c.Assert(page.Proposals[0].Evidence.Title, qt.Equals, "Earliest")
	last := list("review", page.Proposals[19].Proposal.ID())
	c.Assert(last.Proposals, qt.HasLen, 3)
	c.Assert(last.More, qt.IsFalse)
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Decisions").ID())
	recordSourceContextItem(c, e, "routine-0-0", "One decision", target)
	e.prefer(c, application.AttentionEdit{AttentionScope: scope, Treatment: "surface"})
	suppressed := e.prefer(c, application.AttentionEdit{AttentionScope: scope, Expected: 1, Treatment: "suppress", Reason: "Weekly review"})
	c.Assert(suppressed.Revision, qt.Equals, domain.Revision(2))
	c.Assert(changesOfContext(c, e.provenanceEnv, target).Changes, qt.HasLen, 0)
	visible := list("review", domain.ProposalID{})
	c.Assert(titlesOf(visible.Proposals), qt.DeepEquals, []string{"Earliest"})
	c.Assert(list("held", domain.ProposalID{}).More, qt.IsTrue)
	e.put("routine-0-0", "A materially revised decision", 121)
	e.scan(c)
	news := changesOfContext(c, e.provenanceEnv, target)
	c.Assert(news.Changes, qt.HasLen, 1)
	c.Assert(news.Changes[0].Change.Source.Revision, qt.Equals, domain.Revision(2))
	assertContextSeenRestores(c, e.provenanceEnv)
	history, err := e.svc.Attention(bounded(c), e.owner, application.AttentionQuery{Workspace: e.ws, AttentionScope: scope, Revision: 2})
	c.Assert(err, qt.IsNil)
	c.Assert(*history, qt.DeepEquals, suppressed)
	undo := e.prefer(c, application.AttentionEdit{AttentionScope: scope, Expected: 2, Restore: 1})
	c.Assert(undo.Treatment, qt.Equals, "surface")
	c.Assert(undo.Revision, qt.Equals, domain.Revision(3))
	c.Assert(list("held", domain.ProposalID{}).Proposals, qt.HasLen, 0)
	c.Assert(list("review", domain.ProposalID{}).More, qt.IsTrue)
}

func TestAttentionTopicControlsDigestIndependentlyOfSeen(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "personal")
	task := reviewTask(c, e.provenanceEnv, "Discuss")
	target := domain.TaskContext(task.ID())
	scope := application.AttentionScope{Kind: target.Kind(), ID: target.ID()}
	recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "A decision")
	e.prefer(c, application.AttentionEdit{AttentionScope: scope, Treatment: "suppress", Reason: "Waiting"})
	e.plan(c, 0)
	held := func() application.ContextChange {
		c.Helper()
		page, err := e.svc.ListContextChanges(bounded(c), e.owner, application.ContextChangeQuery{Workspace: e.ws, Target: target, Held: true})
		c.Assert(err, qt.IsNil)
		c.Assert(page.Changes, qt.HasLen, 1)
		return page.Changes[0].Change
	}
	c.Assert(held().FeedbackReason, qt.Equals, "Waiting")
	e.prefer(c, application.AttentionEdit{AttentionScope: scope, Expected: 1, Treatment: "digest", Until: e.f.clock.Now().Add(time.Hour)})
	c.Assert(held().Feedback, qt.Equals, "digest")
	e.send(c)
	c.Assert(e.bots.sent("personal"), qt.HasLen, 1)
	c.Assert(held().Sequence, qt.Equals, int64(1))
	metrics, err := e.svc.SourceMetrics(bounded(c), e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics.AcceptedDigests, qt.Equals, int64(1))
	c.Assert(metrics.PreferenceChanges, qt.Equals, int64(2))
	c.Assert(metrics.MaterialChanges, qt.Equals, int64(1))
	c.Assert(metrics.ChangesSeen, qt.Equals, int64(0))
	c.Assert(metrics.ReviewCommands, qt.Equals, int64(3))
	e.f.clock.advance(time.Hour)
	c.Assert(changesOfContext(c, e.provenanceEnv, target).Changes, qt.HasLen, 1)
	c.Assert(readTaskWithReview(c, e.provenanceEnv, task.ID()).Task.Revision(), qt.Equals, task.Revision())
}

func TestAttentionGroupsBeforePagingAndHonorsTopicOverrides(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("unrelated", "Another request", 1)
	e.scan(c)
	for i := range 11 {
		for j := range 2 {
			id := fmt.Sprintf("related-%d-%d", i, j)
			e.put(id, id, 11+i*10+j)
		}
		e.scan(c)
	}
	for i := range 21 {
		pending := e.proposals(c)
		anchor, member := pending[0].Proposal, pending[i+1].Proposal
		_, err := e.svc.AssociateProposals(bounded(c), e.owner, application.AssociateProposals{
			Workspace: e.ws, Key: e.f.key(), Anchor: anchor.ID(), AnchorRevision: anchor.Revision(),
			Member: member.ID(), MemberRevision: member.Revision(),
		})
		c.Assert(err, qt.IsNil)
	}
	q := application.ListProposals{Workspace: e.ws, Attention: "review", Limit: 20}
	list := func() application.ProposalPage {
		c.Helper()
		page, err := e.svc.ListProposals(bounded(c), e.owner, q)
		c.Assert(err, qt.IsNil)
		return page
	}
	page := list()
	c.Assert(page.Proposals, qt.HasLen, 2)
	c.Assert(page.More, qt.IsFalse)
	c.Assert(page.Proposals[1].Evidence.ExternalID, qt.Equals, "unrelated")
	c.Assert(page.Proposals[0].RelatedCount, qt.Equals, 22)
	first := page.Proposals[0].Proposal
	q.RelatedTo = first.ID()
	members := list()
	c.Assert(members.Proposals, qt.HasLen, 20)
	c.Assert(members.More, qt.IsTrue)
	q.After = members.Proposals[19].Proposal.ID()
	last := list()
	c.Assert(last.Proposals, qt.HasLen, 2)
	c.Assert(last.More, qt.IsFalse)
	ids := map[domain.ProposalID]bool{}
	for _, rows := range [][]application.ProposalView{members.Proposals, last.Proposals} {
		for i := range rows {
			ids[rows[i].Proposal.ID()] = true
		}
	}
	c.Assert(ids, qt.HasLen, 22)
	result, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: first.ID(), ExpectedRevision: first.Revision(),
	})
	c.Assert(err, qt.IsNil)
	q.After, q.RelatedTo = domain.ProposalID{}, domain.ProposalID{}
	source := application.AttentionScope{Kind: "source", ID: e.conn.ID().String()}
	e.prefer(c, application.AttentionEdit{AttentionScope: source, Treatment: "suppress"})
	c.Assert(list().Proposals, qt.HasLen, 0)
	topic := application.AttentionScope{Kind: "task", ID: result.Task().ID().String()}
	e.prefer(c, application.AttentionEdit{AttentionScope: topic, Treatment: "surface"})
	c.Assert(list().Proposals, qt.HasLen, 1)
	c.Assert(list().Proposals[0].RelatedCount, qt.Equals, 21)
	q.Attention = "held"
	c.Assert(titlesOf(list().Proposals), qt.DeepEquals, []string{"Another request"})
}

func TestAttentionCannotHideAnExplicitDeadlineOnCitedEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	source := contract.Source{Account: e.account, Resource: e.resource}
	e.source.PutRaw(e.account, e.resource, contract.Item{
		ExternalID: "due", Version: "v1", Kind: "issue", Title: "Review today", Status: contract.StatusOpen,
		URL: e.source.URLPrefixes(source)[0] + "due", DueDate: "2026-12-10", CreatedAt: sourceMinute(1), UpdatedAt: sourceMinute(1),
	})
	e.put("routine", "Background", 2)
	e.scan(c)
	task := reviewTask(c, e.provenanceEnv, "No deadline")
	for _, target := range []domain.ContextTarget{domain.TaskContext(task.ID()), domain.GroupContext(e.work)} {
		topic := application.AttentionScope{Kind: target.Kind(), ID: target.ID()}
		e.prefer(c, application.AttentionEdit{AttentionScope: topic, Treatment: "suppress"})
		due := recordSourceContextItem(c, e, "due", "Due today", target)
		other := recordSourceContextItem(c, e, "routine", "An ordinary update", target)
		refs := []domain.EvidenceRef{other.Statement.Evidence[0], due.Statement.Evidence[0]}
		_, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
			Workspace: e.ws, Key: e.f.key(), Target: target,
			Statement: domain.ContextStatement{Kind: domain.ContextFact, State: domain.ContextCurrent, Text: "Two citations", Evidence: refs},
		})
		c.Assert(err, qt.IsNil)
		news, err := e.svc.ListContextChanges(bounded(c), e.owner, application.ContextChangeQuery{Workspace: e.ws, Target: target})
		c.Assert(err, qt.IsNil)
		c.Assert(news.Changes, qt.HasLen, 2)
		c.Assert(news.Changes[0].Change.Item, qt.Equals, due.ID)
		c.Assert(news.Changes[1].View.Item.Statement.Text, qt.Equals, "Two citations")
	}
}

func TestAttentionBoundsRoutineDigestsAcrossChannelsWithoutDroppingAny(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	for i := range application.MaxHourlyDigests + 1 {
		e.addBot(c, fmt.Sprintf("bot-%d", i))
	}
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Review").ID())
	recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "One change")
	e.send(c)
	accepted := func(want int64) {
		c.Helper()
		metrics, err := e.svc.SourceMetrics(bounded(c), e.owner, e.ws)
		c.Assert(err, qt.IsNil)
		c.Assert(metrics.AcceptedDigests, qt.Equals, want)
		c.Assert(metrics.ChangesSeen, qt.Equals, int64(0))
	}
	accepted(4)
	e.f.clock.advance(59 * time.Minute)
	e.send(c)
	accepted(4)
	e.f.clock.advance(time.Minute)
	e.send(c)
	accepted(5)
	c.Assert(e.states(c), qt.HasLen, 5)
	c.Assert(changesOfContext(c, e.provenanceEnv, target).Changes, qt.HasLen, 1)
}

func TestRestoreRejectsUnreadableOrMissingAttentionHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ change, want string }{
		{"UPDATE attention_preferences SET recorded_at='never'", "parse a stored time"},
		{"DELETE FROM attention_preferences WHERE revision=1", "missing attention preference revision"},
		{"UPDATE attention_preferences SET reason=' extra '", "trimmed line"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newProvenanceEnv(c)
			scope := application.AttentionScope{Kind: "group", ID: e.work.String()}
			e.prefer(c, application.AttentionEdit{AttentionScope: scope, Treatment: "surface"})
			e.prefer(c, application.AttentionEdit{AttentionScope: scope, Expected: 1, Treatment: "digest"})
			path := filepath.Join(c.TempDir(), "history.sqlite")
			backUp(c, e.s, path)
			c.Assert(e.s.Close(), qt.IsNil)
			(&fixture{c: c, path: path}).exec(tc.change)
			_, err := sqlite.Restore(bounded(c), path, e.f.options(nil), keepAll)
			c.Assert(err, qt.ErrorMatches, ".*"+tc.want+".*")
			c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM attention_preferences"), qt.DeepEquals, []int{2})
		})
	}
}

func TestAttentionRetryKeepsItsAdmissionAfterAnAmbiguousOutcome(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "first")
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Review").ID())
	recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "One change")
	e.bots.bot([]byte("first")).fail = &channels.FaultError{Code: domain.FaultUnavailable, Op: "send", Ambiguous: true}
	e.send(c)
	c.Assert(e.states(c), qt.DeepEquals, []string{"first:scheduled:[1]"})
	for i := range 4 {
		e.addBot(c, fmt.Sprintf("bot-%d", i))
	}
	e.send(c)
	check := func(want int64) {
		c.Helper()
		metrics, err := e.svc.SourceMetrics(bounded(c), e.owner, e.ws)
		c.Assert(err, qt.IsNil)
		c.Assert(metrics.AcceptedDigests, qt.Equals, want)
		c.Assert(metrics.ChangesSeen, qt.Equals, int64(0))
	}
	check(3)
	e.f.clock.advance(2 * time.Minute)
	e.send(c)
	check(4)
	c.Assert(e.bots.sent("first"), qt.HasLen, 1)
	e.f.clock.advance(58 * time.Minute)
	e.send(c)
	check(5)
	c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM digest_admissions"), qt.DeepEquals, []int{1})
}

func TestRestoreRejectsAnUnreadableDigestAdmission(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "first")
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Review").ID())
	recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "One change")
	e.send(c)
	path := filepath.Join(c.TempDir(), "admission.sqlite")
	backUp(c, e.s, path)
	c.Assert(e.s.Close(), qt.IsNil)
	(&fixture{c: c, path: path}).exec("UPDATE digest_admissions SET admitted_at='never'")
	_, err := sqlite.Restore(bounded(c), path, e.f.options(nil), keepAll)
	c.Assert(err, qt.ErrorMatches, ".*digest admission.*parse a stored time.*")
}

// A process can die between claiming a digest and calling the provider.
// The budget is consumed by that claim even if no outcome was saved.
func TestAttentionReservesCapacityBeforeAnyProviderResponse(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "first")
	target := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Review").ID())
	recordContextChange(c, e.provenanceEnv, target, domain.ContextItem{}, "One change")
	e.plan(c, 1)
	counts := func() []string {
		c.Helper()
		return column[string](c, e.f.raw(), "SELECT admitted_at FROM digest_admissions")
	}
	c.Assert(counts(), qt.HasLen, 0)
	var d application.ChannelDelivery
	now := domain.Instant(e.f.clock.Now())
	c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error {
		pending, err := tx.OpenChannelDeliveries(ctx, e.ws, domain.DeliveryScheduled, now, 2)
		c.Assert(err, qt.IsNil)
		c.Assert(pending, qt.HasLen, 1)
		d = pending[0]
		d.State, d.Attempts, d.UpdatedAt = domain.DeliveryAttempted, 1, now
		return tx.SaveChannelDelivery(ctx, d)
	}), qt.IsNil)
	first := counts()
	c.Assert(first, qt.HasLen, 1)
	c.Assert(e.bots.sent("first"), qt.HasLen, 0)
	d.Attempts, d.UpdatedAt = 2, now.Add(2*time.Hour)
	c.Assert(write(c, e.s, func(ctx context.Context, tx application.Tx) error {
		return tx.SaveChannelDelivery(ctx, d)
	}), qt.IsNil)
	c.Assert(counts(), qt.DeepEquals, first)
}
