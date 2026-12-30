package application_test

import (
	"fmt"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) associate(anchor, member domain.CaptureProposal) (application.MutationResult, error) {
	return e.svc.AssociateProposals(e.c.Context(), e.actor, application.AssociateProposals{
		Workspace: e.ws, Key: e.key(), Anchor: anchor.ID(), AnchorRevision: anchor.Revision(),
		Member: member.ID(), MemberRevision: member.Revision(),
	})
}

func (e *env) separate(p domain.CaptureProposal) (application.MutationResult, error) {
	return e.svc.SeparateProposal(e.c.Context(), e.actor, application.SeparateProposal{
		Workspace: e.ws, Key: e.key(), ID: p.ID(), Expected: p.Revision(),
	})
}

func (e *env) attach(p domain.CaptureProposal, task domain.Task) (application.MutationResult, error) {
	return e.svc.AttachProposal(e.c.Context(), e.actor, application.AttachProposal{
		Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(), Task: task.ID(), ExpectedTaskRevision: task.Revision(),
	})
}

// proposalView returns the pending proposal of the object as a list
// shows it.
func (k *collection) view(id string) application.ProposalView {
	k.e.c.Helper()
	want := k.pending(id).ID()
	page, err := k.e.svc.ListProposals(k.e.c.Context(), k.e.actor, application.ListProposals{Workspace: k.e.ws})
	k.e.c.Assert(err, qt.IsNil)
	for i := range page.Proposals {
		if page.Proposals[i].Proposal.ID() == want {
			return page.Proposals[i]
		}
	}
	k.e.c.Fatalf("no proposal of %s in the list", id)
	return application.ProposalView{}
}

// TestAssociatedProposalsMakeOneTask: proposals of one candidate make one
// task, and one that is separated from it makes its own.
func TestAssociatedProposalsMakeOneTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i, id := range []string{"release", "repeat", "other", "third", "fourth"} {
		k.put(id, "Review "+id, i+1)
	}
	k.ok(run{})
	first, err := e.associate(k.pending("release"), k.pending("repeat"))
	c.Assert(err, qt.IsNil)
	c.Assert(first.Affected, qt.HasLen, 2, qt.Commentf("both proposals have a new candidate"))
	c.Assert(first.Affected[0].ID, qt.Equals, k.pending("repeat").ID().String())
	entries := e.lastAudit().Affected
	c.Assert(entries[0].Fields[len(entries[0].Fields)-1], qt.Equals, "candidate_id")
	candidate := k.view("release").Candidate.ID
	c.Assert(candidate.IsZero(), qt.IsFalse)
	c.Assert(k.view("repeat").Candidate.ID == candidate, qt.IsTrue)
	second, err := e.associate(k.pending("release"), k.pending("other"))
	c.Assert(err, qt.IsNil)
	c.Assert(second.Affected, qt.HasLen, 1, qt.Commentf("the anchor has a candidate already"))
	c.Assert(k.view("other").Candidate.ID == candidate, qt.IsTrue)
	revision := k.pending("other").Revision()
	_, err = e.associate(k.pending("release"), k.pending("other"))
	c.Assert(err, qt.IsNil)
	c.Assert(k.pending("other").Revision(), qt.Equals, revision, qt.Commentf("it is a member already"))

	_, err = e.associate(k.pending("third"), k.pending("fourth"))
	c.Assert(err, qt.IsNil)
	c.Assert(k.view("third").Candidate.ID == candidate, qt.IsFalse)
	_, err = e.associate(k.pending("release"), k.pending("fourth"))
	c.Assert(err, qt.ErrorMatches, ".*separate the proposal from its current candidate first.*")

	accepted, err := e.accept(k.pending("release"))
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	view := k.view("repeat")
	c.Assert(view.Candidate.Task == task.ID(), qt.IsTrue)
	c.Assert(view.CandidateTask.ID() == task.ID(), qt.IsTrue)
	_, err = e.accept(k.pending("repeat"))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("the candidate has its task"))
	elsewhere := e.create("Elsewhere").Task()
	_, err = e.attach(k.pending("repeat"), elsewhere)
	c.Assert(err, qt.ErrorMatches, ".*attach to the candidate's task or separate.*")
	attached, err := e.attach(k.pending("repeat"), task)
	c.Assert(err, qt.IsNil)
	c.Assert(attached.Task().ID() == task.ID(), qt.IsTrue)

	apart, err := e.separate(k.pending("other"))
	c.Assert(err, qt.IsNil)
	c.Assert(apart.Affected, qt.HasLen, 1)
	c.Assert(k.view("other").Candidate, qt.Equals, application.ProposalCandidate{})
	revision = k.pending("other").Revision()
	_, err = e.separate(k.pending("other"))
	c.Assert(err, qt.IsNil)
	c.Assert(k.pending("other").Revision(), qt.Equals, revision, qt.Commentf("it had no candidate any more"))
	_, err = e.accept(k.pending("other"))
	c.Assert(err, qt.IsNil)
	c.Assert(e.store.snapshot().identities, qt.HasLen, 6)

	// A candidate whose task is gone shows none.
	e.deleteTask(e.read(task.ID()).Task)
	_, err = e.associate(k.pending("third"), k.pending("fourth"))
	c.Assert(err, qt.IsNil)
	c.Assert(k.view("fourth").CandidateTask.ID().IsZero(), qt.IsTrue)
}

func TestProposalIdentityRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.put("a", "Review a", 1)
	k.put("b", "Review b", 2)
	k.put("done", "Review done", 3)
	k.ok(run{})
	a, b, done := k.pending("a"), k.pending("b"), k.pending("done")
	_, err := e.dismiss(done)
	c.Assert(err, qt.IsNil)
	done, _ = k.proposal("done")
	unknown, err := domain.ProposalIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	valid := application.AssociateProposals{Anchor: a.ID(), AnchorRevision: 1, Member: b.ID(), MemberRevision: 1}
	for name, tc := range map[string]struct {
		edit func(*application.AssociateProposals)
		want error
	}{
		"no anchor":          {func(cmd *application.AssociateProposals) { cmd.Anchor = domain.ProposalID{} }, domain.ErrValidation},
		"no anchor revision": {func(cmd *application.AssociateProposals) { cmd.AnchorRevision = 0 }, domain.ErrValidation},
		"no member":          {func(cmd *application.AssociateProposals) { cmd.Member = domain.ProposalID{} }, domain.ErrValidation},
		"no member revision": {func(cmd *application.AssociateProposals) { cmd.MemberRevision = 0 }, domain.ErrValidation},
		"itself":             {func(cmd *application.AssociateProposals) { cmd.Member = cmd.Anchor }, domain.ErrValidation},
		"an unknown anchor":  {func(cmd *application.AssociateProposals) { cmd.Anchor = unknown }, application.ErrNotFound},
		"an unknown member":  {func(cmd *application.AssociateProposals) { cmd.Member = unknown }, application.ErrNotFound},
		"a changed anchor":   {func(cmd *application.AssociateProposals) { cmd.AnchorRevision = 2 }, application.ErrRevisionConflict},
		"a changed member":   {func(cmd *application.AssociateProposals) { cmd.MemberRevision = 2 }, application.ErrRevisionConflict},
		"a decided anchor": {func(cmd *application.AssociateProposals) {
			cmd.Anchor, cmd.AnchorRevision = done.ID(), done.Revision()
		}, domain.ErrValidation},
		"a decided member": {func(cmd *application.AssociateProposals) {
			cmd.Member, cmd.MemberRevision = done.ID(), done.Revision()
		}, domain.ErrValidation},
	} {
		cmd := valid
		cmd.Workspace, cmd.Key = e.ws, e.key()
		tc.edit(&cmd)
		_, err = e.svc.AssociateProposals(t.Context(), e.actor, cmd)
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%s", name))
	}
	_, err = e.separate(done)
	c.Assert(err, qt.ErrorMatches, ".*separate a pending proposal.*")
	for _, cmd := range []application.SeparateProposal{{}, {ID: a.ID()}} {
		cmd.Workspace, cmd.Key = e.ws, e.key()
		_, err = e.svc.SeparateProposal(t.Context(), e.actor, cmd)
		c.Check(err, qt.ErrorIs, domain.ErrValidation)
	}
	_, err = e.svc.SeparateProposal(t.Context(), e.actor, application.SeparateProposal{
		Workspace: e.ws, Key: e.key(), ID: a.ID(), Expected: 2,
	})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
}

// TestProposalMatchesTheTaskOfItsLinks: a proposal whose text links the
// source of exactly one task of its organization names that task.
func TestProposalMatchesTheTaskOfItsLinks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme, beta := e.createOrg("Acme").ID(), e.createOrg("Beta").ID()
	k := e.collect(e.addSource(acme, domain.EngineAPI), fake.Config{})
	k.put("first", "The first issue", 1)
	k.put("second", "The second issue", 2)
	k.ok(run{})
	tasks := map[string]domain.Task{}
	for _, id := range []string{"first", "second"} {
		res, err := e.accept(k.pending(id))
		c.Assert(err, qt.IsNil)
		tasks[id] = res.Task()
	}
	link := func(id string) string { return "see <" + k.evidence(id).URL + ">" }
	many := make([]string, 0, 9)
	for i := range 9 {
		many = append(many, fmt.Sprintf("https://pages.example/%d", i))
	}
	for i, tc := range []struct {
		body string
		want string
	}{
		{"no link", ""},
		{link("first"), "first"},
		{link("first") + " and again " + link("first"), "first"},
		{link("first") + " and " + link("second"), ""},
		{strings.Join(many[:6], " ") + " " + link("first"), "first"},
		{strings.Join(many, " ") + " " + link("first"), ""},
		{"http://pages.example " + link("second"), "second"},
	} {
		id := fmt.Sprint("mention-", i)
		k.source.Put(sourceAccount, sourceResource, fake.Object{ID: id, Title: "Mention", Body: tc.body, At: minute(20 + 10*i)})
		k.ok(run{})
		var want domain.TaskID
		if tc.want != "" {
			want = tasks[tc.want].ID()
		}
		c.Check(k.view(id).MatchingTask.ID() == want, qt.IsTrue, qt.Commentf("%s", tc.body))
	}
	// The address of a source is matched up to 2048 bytes.
	long := issue("9", 101)
	long.URL += "/" + strings.Repeat("x", 2047-len(long.URL))
	far := k.acceptedIssue(long)
	k.source.Put(sourceAccount, sourceResource, fake.Object{ID: "far", Title: "Mention", Body: long.URL, At: minute(110)})
	k.ok(run{})
	c.Assert(k.view("far").MatchingTask.ID() == far.ID(), qt.IsTrue)
	first := e.read(tasks["first"].ID()).Task
	e.assign(first, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: beta})
	c.Assert(k.view("mention-1").MatchingTask.ID().IsZero(), qt.IsTrue, qt.Commentf("the task is of another organization now"))
}

// Three independent provider connections and object IDs, one confirmed
// request. A later request on the same project needs its own evidence.
func TestOneCommitmentAcrossThreeSources(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	org := e.createOrg("Synthetic").ID()
	source := func(provider, id, title string) *collection {
		k := e.collect(e.addProvider(org, domain.EngineAPI, provider), fake.Config{})
		k.put(id, title, 1)
		k.ok(run{})
		return k
	}
	slack := source("slack", "thread-1", "Review the draft")
	mail := source("gmail", "mail-2", "Please review this draft")
	issues := source("github", "issue-3", "Review draft")
	for _, member := range []domain.CaptureProposal{slack.pending("thread-1"), mail.pending("mail-2")} {
		_, err := e.associate(issues.pending("issue-3"), member)
		c.Assert(err, qt.IsNil)
	}
	accepted, err := e.accept(mail.pending("mail-2"))
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	for _, other := range []struct {
		k  *collection
		id string
	}{{slack, "thread-1"}, {issues, "issue-3"}} {
		c.Assert(other.k.view(other.id).CandidateTask.ID(), qt.Equals, task.ID())
		_, err = e.attach(other.k.pending(other.id), e.current(task.ID()))
		c.Assert(err, qt.IsNil)
	}
	detail := e.detail(task.ID())
	c.Assert(detail.Links, qt.HasLen, 3)
	c.Assert(detail.Origins.OrganizationKeyEligible(org), qt.IsTrue)
	_, err = e.transition(task.ID(), detail.Task.Task.Revision(), domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	slack.put("thread-1", "Could you review the draft?", 20)
	for _, src := range []*collection{issues, slack, mail, slack} {
		src.ok(run{resync: true})
	}
	c.Assert(e.store.snapshot().tasks, qt.HasLen, 1)
	c.Assert(e.current(task.ID()).Status(), qt.Equals, domain.StatusCompleted)
	c.Assert(e.store.snapshot().collection.proposals, qt.HasLen, 3)
	slack.put("thread-1/reply-4", "Review next month's draft", 30)
	slack.ok(run{})
	next := slack.view("thread-1/reply-4")
	c.Assert(next.Candidate.ID.IsZero(), qt.IsTrue)
	c.Assert(next.MatchingTask.ID().IsZero(), qt.IsTrue)
	c.Assert(next.Evidence.ExternalID, qt.Equals, "thread-1/reply-4")
	_, err = e.accept(next.Proposal)
	c.Assert(err, qt.IsNil)
	c.Assert(e.store.snapshot().tasks, qt.HasLen, 2)
}
