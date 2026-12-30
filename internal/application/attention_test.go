package application_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func TestAttentionIsExplicitPersonalAndReversible(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Original").Task()
	src := e.addSource(e.createOrg("Team").ID(), domain.EngineAPI)
	for _, scope := range []application.AttentionScope{
		{Kind: "task", ID: task.ID().String()},
		{Kind: "group", ID: e.root("Topic").ID().String()},
		{Kind: "source", ID: src.ID().String()},
	} {
		q := application.AttentionQuery{Workspace: e.ws, AttentionScope: scope}
		current, err := e.svc.Attention(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		c.Assert(current, qt.IsNil)
		edit := application.AttentionEdit{
			AttentionScope: scope, Treatment: "digest", Reason: "Weekly review",
			Until: e.clock.Now().Add(time.Hour),
		}
		cmd := application.SetAttention{Workspace: e.ws, Key: e.key(), AttentionEdit: edit}
		r, err := e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.IsNil)
		retry, err := e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.IsNil)
		c.Assert(retry.Replayed, qt.IsTrue)
		c.Assert(retry.Entity, qt.DeepEquals, r.Entity)
		cmd.Treatment = "surface"
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
		cmd.Key = e.key()
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

		cmd.Key, cmd.Expected = e.key(), 1
		cmd.Reason, cmd.Until = "", time.Time{}
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.IsNil)
		cmd.Key, cmd.Expected, cmd.Restore, cmd.Treatment = e.key(), 2, 1, ""
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.IsNil)
		current, err = e.svc.Attention(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		c.Assert(current.Revision, qt.Equals, domain.Revision(3))
		c.Assert(current.Reason, qt.Equals, edit.Reason)
		c.Assert(current.Treatment, qt.Equals, edit.Treatment)
		c.Assert(current.Until, qt.Equals, edit.Until)
		q.Revision = 1
		historical, err := e.svc.Attention(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		c.Assert(*historical, qt.DeepEquals, r.Entity)
		e.clock.advance(time.Hour)
		cmd.Key, cmd.Expected = e.key(), 3
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	c.Assert(e.current(task.ID()), qt.Equals, task)
}

func TestAttentionRejectsInconsistentAndUnauthorizedEdits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	scope := application.AttentionScope{Kind: "group", ID: e.root("Work").ID().String()}
	q := application.AttentionQuery{Workspace: e.ws, AttentionScope: scope}
	_, err := e.svc.Attention(t.Context(), application.Actor{}, q)
	c.Assert(err, qt.IsNotNil)
	q.Revision = -1
	_, err = e.svc.Attention(t.Context(), e.actor, q)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)
	edit := application.AttentionEdit{AttentionScope: scope, Treatment: "surface"}
	cmd := application.SetAttention{Workspace: e.ws, Key: e.key(), AttentionEdit: edit}
	_, err = e.svc.SetAttention(t.Context(), reader, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, token := e.register("assistant", domain.ScopeRead|domain.ScopeWrite)
	assistant := e.login("assistant", token)
	_, err = e.svc.SetAttention(t.Context(), assistant, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	q.Revision = 0
	_, err = e.svc.Attention(t.Context(), assistant, q)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	for _, target := range []application.AttentionScope{{Kind: "source", ID: e.taskID().String()}, {Kind: "task", ID: e.taskID().String()}} {
		cmd.AttentionScope, cmd.Key = target, e.key()
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	}
	for i := range 2 {
		cmd.AttentionEdit, cmd.Key = edit, e.key()
		cmd.Expected = domain.Revision(i)
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.IsNil)
	}
	for _, bad := range []application.AttentionEdit{
		{Expected: -1},
		{Expected: 2, Treatment: "other"},
		{Expected: 2, Treatment: "surface", Until: e.clock.Now()},
		{Expected: 2, Treatment: "digest", Reason: strings.Repeat("x", 201)},
		{Expected: 2, Restore: -1},
		{Expected: 2, Restore: 2},
		{Expected: 2, Restore: 3},
		{Expected: 2, Restore: 1, Treatment: "suppress"},
		{Expected: 2, Restore: 1, Reason: "other"},
		{Expected: 2, Restore: 1, Until: e.clock.Now().Add(time.Hour)},
	} {
		bad.AttentionScope = scope
		cmd.AttentionEdit, cmd.Key = bad, e.key()
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	for _, bad := range []application.AttentionScope{{Kind: "all", ID: scope.ID}, {Kind: "source", ID: "bad"}, {Kind: "task"}} {
		cmd.AttentionScope, cmd.Key = bad, e.key()
		_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
		q.AttentionScope, q.Revision = bad, 0
		_, err = e.svc.Attention(t.Context(), e.actor, q)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
}

func TestAttentionRuleTimeAndRevisionBoundaries(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	r := application.AttentionRule{Treatment: "suppress"}
	r.Kind, r.ID = "task", e.taskID().String()
	r.RecordedAt = e.clock.Now()
	c.Assert(r.Check(), qt.IsNotNil)
	r.Revision = 1
	c.Assert(r.Check(), qt.IsNil)
	r.Until = r.RecordedAt
	c.Assert(r.Check(), qt.ErrorIs, domain.ErrValidation)
	r.Until = r.RecordedAt.Add(time.Microsecond)
	c.Assert(r.Check(), qt.IsNil)
	r.RecordedAt = time.Time{}
	c.Assert(r.Check(), qt.IsNotNil)
}

func TestOnlyPendingProposalsMayUseTheAttentionQueue(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	for _, queue := range []string{"review", "held"} {
		q := application.ListProposals{Workspace: e.ws, Attention: queue}
		_, err := e.svc.ListProposals(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		q.States = []domain.ProposalState{domain.ProposalDismissed}
		_, err = e.svc.ListProposals(t.Context(), e.actor, q)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	_, err := e.svc.ListProposals(t.Context(), e.actor, application.ListProposals{Workspace: e.ws, Attention: "other"})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestReviewQueueExposesOnlyCurrentPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.collected(e.createOrg("Team").ID())
	q := application.ListProposals{Workspace: e.ws, Attention: "review", Limit: 1}
	first, err := e.svc.ListProposals(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(first.More, qt.IsTrue)
	c.Assert(first.Proposals, qt.HasLen, 1)
	q.After = first.Proposals[0].Proposal.ID()
	q.Limit = 2
	next, err := e.svc.ListProposals(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(next.More, qt.IsFalse)
	c.Assert(next.Proposals, qt.HasLen, 2)
	c.Assert(next.Proposals[0].Proposal.ID() == q.After, qt.IsFalse)
	c.Assert(next.Proposals[0].RelatedCount, qt.Equals, 1)
	q.Attention, q.RelatedTo = "", q.After
	_, err = e.svc.ListProposals(t.Context(), e.actor, q)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestPreferenceDoesNotFollowAStaleMergedTarget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	root, member := e.create("Original").Task(), e.create("Second").Task()
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), true))
	c.Assert(err, qt.IsNil)
	cmd := application.SetAttention{Workspace: e.ws, Key: e.key()}
	cmd.Kind, cmd.ID, cmd.Treatment = "task", member.ID().String(), "suppress"
	_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.SplitTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), false))
	c.Assert(err, qt.IsNil)
	cmd.Key = e.key()
	_, err = e.svc.SetAttention(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
}
