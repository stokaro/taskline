package application_test

import (
	"errors"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

// collected returns a collection with the objects a, b and c collected.
func (e *env) collected(org domain.OrganizationID) *collection {
	e.c.Helper()
	k := e.collect(e.addSource(org, domain.EngineAPI), fake.Config{})
	for i, id := range []string{"a", "b", "c"} {
		k.put(id, "Task "+id, i+1)
	}
	k.ok(run{})
	return k
}

func (e *env) accept(p domain.CaptureProposal) (application.MutationResult, error) {
	return e.svc.AcceptProposal(e.c.Context(), e.actor, application.AcceptProposal{
		Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
}

func (e *env) dismiss(p domain.CaptureProposal) (application.MutationResult, error) {
	return e.svc.DismissProposal(e.c.Context(), e.actor, application.DismissProposal{
		Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
}

// Accepting a proposal is what makes a task: with the text of the
// evidence, the organization of the source connection as an explicit
// assignment, and provenance that says the content was copied from the
// source, so the organization's key may process it and the task counts as
// collected evidence, not typed text.
func TestAcceptProposalCreatesTheTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme").ID()
	k := e.collected(acme)
	p := k.pending("a")
	before := e.store.snapshot()

	res, err := e.accept(p)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	task := res.Task()
	r := task.Record()
	c.Assert(r.Title, qt.Equals, "Task a")
	c.Assert(r.Details, qt.Equals, "Body of Task a")
	c.Assert(r.GroupID.IsZero(), qt.IsTrue)
	c.Assert(task.Organization(), qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme})
	c.Assert(res.Affected, qt.HasLen, 2)
	c.Assert(res.Affected[0].Kind, qt.Equals, application.KindTask)
	c.Assert(res.Affected[1], qt.Equals, application.Affected{Kind: application.KindProposal, ID: p.ID().String(), Revision: 2})

	accepted, _ := k.proposal("a")
	c.Assert(accepted.State(), qt.Equals, domain.ProposalAccepted)
	c.Assert(accepted.Task(), qt.Equals, task.ID())
	c.Assert(accepted.Record().DecidedBy, qt.Equals, e.actor.Principal)

	// The provenance: a copied creation edge that names a source origin
	// of the connection, the object and its version, and the explicit
	// assignment as a manual edge of the organization.
	after := e.store.snapshot()
	c.Assert(after.tasks, qt.HasLen, len(before.tasks)+1)
	c.Assert(after.origins, qt.HasLen, len(before.origins)+1)
	edges := after.edges[len(before.edges):]
	c.Assert(edges, qt.HasLen, 2)
	creation, assignment := edges[0].Record(), edges[1].Record()
	c.Assert(creation.Relation, qt.Equals, domain.RelationCopied)
	c.Assert(creation.Field, qt.Equals, "")
	c.Assert(edges[0].Creation(), qt.IsTrue)
	origin := after.origins[creation.SourceOrigin].Record()
	ev := k.evidence("a")
	c.Assert(origin.Kind, qt.Equals, domain.SourceConnector)
	c.Assert(origin.SourceRef, qt.Equals, "source_connection:"+k.conn.ID().String())
	c.Assert(origin.ExternalObjectID, qt.Equals, "a")
	c.Assert(origin.ExternalVersion, qt.Equals, "r1")
	c.Assert(origin.URL, qt.Equals, ev.URL)
	c.Assert(origin.Origin, qt.Equals, domain.OrganizationOrigin(acme))
	c.Assert(assignment.Relation, qt.Equals, domain.RelationManual)
	c.Assert(assignment.Field, qt.Equals, domain.FieldOrganization)
	c.Assert(assignment.Assignment.ID, qt.Equals, acme)

	// Key routing sees content of Acme alone in a task of Acme.
	origins := e.originsOf(task.ID())
	c.Assert(origins.Effective, qt.Equals, acme)
	c.Assert(origins.Origins.Origins(), qt.CmpEquals(cmpDomain), []domain.Origin{domain.OrganizationOrigin(acme)})
	c.Assert(origins.OrganizationKeyEligible(acme), qt.IsTrue)

	// The task links to the source object.
	links := e.detail(task.ID()).Links
	c.Assert(links, qt.HasLen, 1)
	link := links[0].Record()
	c.Assert(link.Kind, qt.Equals, domain.LinkSourceReference)
	c.Assert(link.Target, qt.Equals, ev.URL)
	c.Assert(link.SourceOrigin, qt.Equals, creation.SourceOrigin)

	// Collection made nothing else: the other proposals still wait.
	k.pending("b")
	k.pending("c")
}

// A task from a personal source inherits the organization of its group,
// and its content has a personal origin.
func TestAcceptProposalOfAPersonalSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(domain.OrganizationID{})
	res, err := e.accept(k.pending("a"))
	c.Assert(err, qt.IsNil)
	task := res.Task()
	c.Assert(task.Organization(), qt.Equals, domain.Inherited())
	origins := e.originsOf(task.ID())
	c.Assert(origins.Effective.IsZero(), qt.IsTrue)
	c.Assert(origins.Origins.Origins(), qt.CmpEquals(cmpDomain), []domain.Origin{domain.PersonalOrigin()})
	snap := e.store.snapshot()
	c.Assert(snap.edges, qt.HasLen, 1, qt.Commentf("no assignment edge for an inherited organization"))
}

// A repeated request returns the same task and makes no second one; a
// second decision on the same proposal is refused, and so is an accept at
// a revision the source has moved past.
func TestAcceptProposalOnceOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(e.createOrg("Acme").ID())
	p := k.pending("a")
	cmd := application.AcceptProposal{Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision()}
	first, err := e.svc.AcceptProposal(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	tasks := len(e.store.snapshot().tasks)
	again, err := e.svc.AcceptProposal(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task().ID(), qt.Equals, first.Task().ID())
	c.Assert(e.store.snapshot().tasks, qt.HasLen, tasks)

	accepted, _ := k.proposal("a")
	_, err = e.accept(accepted)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.dismiss(accepted)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.store.snapshot().tasks, qt.HasLen, tasks)

	// The source edits b after the caller saw it: the accept at the old
	// revision conflicts and carries the proposal as it is now.
	seen := k.pending("b")
	k.put("b", "Task b, rewritten", 11)
	k.ok(run{})
	_, err = e.accept(seen)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	conflict, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue)
	current, ok := conflict.Current.(application.ProposalEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(current.Proposal.Revision(), qt.Equals, domain.Revision(2))
	res, err := e.accept(current.Proposal)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Task().Record().Title, qt.Equals, "Task b, rewritten")
}

func TestAcceptProposalRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(e.createOrg("Acme").ID())
	p := k.pending("a")
	missing, err := domain.ProposalIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	group := e.groupID()
	for name, tc := range map[string]struct {
		cmd  application.AcceptProposal
		want error
	}{
		"no key":      {application.AcceptProposal{Workspace: e.ws, ID: p.ID(), ExpectedRevision: 1}, domain.ErrValidation},
		"no proposal": {application.AcceptProposal{Workspace: e.ws, Key: e.key(), ExpectedRevision: 1}, domain.ErrValidation},
		"no revision": {application.AcceptProposal{Workspace: e.ws, Key: e.key(), ID: p.ID()}, domain.ErrValidation},
		"unknown proposal": {
			application.AcceptProposal{Workspace: e.ws, Key: e.key(), ID: missing, ExpectedRevision: 1}, application.ErrNotFound,
		},
		"unknown group": {
			application.AcceptProposal{Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: 1, Group: group}, domain.ErrValidation,
		},
	} {
		// The cases share the store and run in turn: what follows the loop
		// checks that none of them left anything behind.
		_, err = e.svc.AcceptProposal(t.Context(), e.actor, tc.cmd)
		c.Assert(err, qt.ErrorIs, tc.want, qt.Commentf(name))
		if !tc.cmd.Group.IsZero() {
			// A dismissal names no group.
			continue
		}
		_, err = e.svc.DismissProposal(t.Context(), e.actor, application.DismissProposal{
			Workspace: tc.cmd.Workspace, Key: tc.cmd.Key, ID: tc.cmd.ID, ExpectedRevision: tc.cmd.ExpectedRevision,
		})
		c.Assert(err, qt.ErrorIs, tc.want, qt.Commentf(name))
	}
	// Nothing was created, no origin was left behind and the proposal
	// still waits at its revision.
	snap := e.store.snapshot()
	c.Assert(snap.tasks, qt.HasLen, 0)
	c.Assert(snap.origins, qt.HasLen, 0)
	c.Assert(k.pending("a").Revision(), qt.Equals, domain.Revision(1))
}

// A dismissal is durable: whatever the source does afterwards, and
// however often it is read again, the object is not proposed again. The
// evidence still follows the source.
func TestDismissedProposalSurvivesReprocessing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(e.createOrg("Acme").ID())
	p := k.pending("a")
	res, err := e.dismiss(p)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	entity, ok := res.Entity.(application.ProposalEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(entity.Proposal.State(), qt.Equals, domain.ProposalDismissed)
	dismissed := entity.Proposal

	// A repeat of the request returns the same answer.
	cmd := application.DismissProposal{Workspace: e.ws, Key: e.key(), ID: k.pending("b").ID(), ExpectedRevision: 1}
	first, err := e.svc.DismissProposal(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	again, err := e.svc.DismissProposal(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Entity, qt.CmpEquals(cmpDomain), first.Entity)

	k.put("a", "Task a, edited", 11)
	k.ok(run{})
	k.ok(run{resync: true})
	k.source.Delete(sourceAccount, sourceResource, "a", minute(40))
	k.ok(run{})
	k.put("a", "Task a, back again", 50)
	k.ok(run{})
	still, _ := k.proposal("a")
	c.Assert(still, qt.Equals, dismissed, qt.Commentf("reprocessing touched a dismissed proposal"))
	c.Assert(k.evidence("a").Title, qt.Equals, "Task a, back again")
	c.Assert(k.evidence("a").Revision, qt.Equals, domain.Revision(4))
	c.Assert(e.store.snapshot().collection.proposals, qt.HasLen, 3)
	c.Assert(e.store.snapshot().tasks, qt.HasLen, 0)
}

// An accepted proposal is not touched by later scans either: the task is
// the user's, and the source neither edits nor deletes it.
func TestAcceptedTaskIsNotChangedByTheSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(e.createOrg("Acme").ID())
	res, err := e.accept(k.pending("a"))
	c.Assert(err, qt.IsNil)
	task := res.Task()
	accepted, _ := k.proposal("a")
	k.put("a", "Task a, edited at the source", 11)
	k.ok(run{})
	k.source.Delete(sourceAccount, sourceResource, "a", minute(21))
	k.ok(run{})
	still, _ := k.proposal("a")
	c.Assert(still, qt.Equals, accepted)
	c.Assert(e.store.snapshot().tasks[task.ID()], qt.Equals, task)
	c.Assert(e.store.snapshot().tasks, qt.HasLen, 1, qt.Commentf("no second task"))
}

// Once the accepted task is purged, the proposal stays accepted without
// it, so the object is still not proposed again.
func TestPurgedTaskLeavesTheDecision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collected(e.createOrg("Acme").ID())
	res, err := e.accept(k.pending("a"))
	c.Assert(err, qt.IsNil)
	task := res.Task()
	e.deleteTask(task)
	e.clock.advance(application.DefaultRetention())
	purged, err := e.svc.PurgeDeleted(t.Context(), e.actor.Principal, application.DefaultRetention())
	c.Assert(err, qt.IsNil)
	c.Assert(purged.Tasks, qt.Equals, 1)

	kept, ok := k.proposal("a")
	c.Assert(ok, qt.IsTrue)
	c.Assert(kept.State(), qt.Equals, domain.ProposalAccepted)
	c.Assert(kept.Task().IsZero(), qt.IsTrue)
	c.Assert(e.store.snapshot().origins, qt.HasLen, 0, qt.Commentf("the purge takes the origin only this task named"))
	k.put("a", "Task a again", 11)
	k.ok(run{})
	after, _ := k.proposal("a")
	c.Assert(after, qt.Equals, kept)
	c.Assert(e.store.snapshot().collection.proposals, qt.HasLen, 3)
}

// The list shows the pending proposals by default, the latest first, with
// their evidence and their source, and continues after a proposal.
func TestListProposals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme").ID()
	k := e.collected(acme)
	_, err := e.dismiss(k.pending("b"))
	c.Assert(err, qt.IsNil)
	list := func(q application.ListProposals) application.ProposalPage {
		q.Workspace = e.ws
		page, lerr := e.svc.ListProposals(t.Context(), e.actor, q)
		c.Assert(lerr, qt.IsNil)
		return page
	}
	titles := func(p application.ProposalPage) []string {
		var out []string
		for _, v := range p.Proposals {
			out = append(out, v.Evidence.Title)
		}
		return out
	}
	pending := list(application.ListProposals{})
	c.Assert(titles(pending), qt.DeepEquals, []string{"Task c", "Task a"})
	c.Assert(pending.More, qt.IsFalse)
	v := pending.Proposals[0]
	c.Assert(v.Provider, qt.Equals, "github")
	c.Assert(v.Account, qt.Equals, sourceAccount)
	c.Assert(v.Organization, qt.Equals, acme)
	c.Assert(v.Proposal.State(), qt.Equals, domain.ProposalPending)

	c.Assert(titles(list(application.ListProposals{States: []domain.ProposalState{domain.ProposalDismissed}})), qt.DeepEquals,
		[]string{"Task b"})
	all := application.ListProposals{States: domain.ProposalStates(), Limit: 2}
	first := list(all)
	c.Assert(titles(first), qt.DeepEquals, []string{"Task c", "Task b"})
	c.Assert(first.More, qt.IsTrue)
	all.After = first.Proposals[1].Proposal.ID()
	rest := list(all)
	c.Assert(titles(rest), qt.DeepEquals, []string{"Task a"})
	c.Assert(rest.More, qt.IsFalse)

	for name, q := range map[string]application.ListProposals{
		"no workspace":   {},
		"unknown state":  {Workspace: e.ws, States: []domain.ProposalState{"maybe"}},
		"state twice":    {Workspace: e.ws, States: []domain.ProposalState{domain.ProposalPending, domain.ProposalPending}},
		"negative limit": {Workspace: e.ws, Limit: -1},
	} {
		_, err = e.svc.ListProposals(t.Context(), e.actor, q)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf(name))
	}
	unknown, err := domain.ProposalIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ListProposals(t.Context(), e.actor, application.ListProposals{Workspace: e.ws, After: unknown})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListProposals(t.Context(), application.Actor{Principal: e.principal()}, application.ListProposals{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a principal who is no member sees no workspace"))
}

// An MCP client decides proposals with its scopes: an admin client reads
// no proposal, a read-only client lists them but neither accepts nor
// dismisses one, each denial is audited once and changes nothing, and a
// client with the write scope accepts one. The accepted task belongs to
// the source's organization at once, as an explicit assignment that
// needs no approval.
func TestProposalsByAnMCPClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		acme := e.createOrg("Acme").ID()
		k := e.collected(acme)
		p := k.pending("a")
		login := func(name string, scopes domain.Scopes) application.Actor {
			_, tok := e.register(name, scopes)
			return e.login(name, tok)
		}
		admin, reader, writer := login("admin", domain.ScopeAdmin), login("reader", domain.ScopeRead), login("writer", 0)

		_, err := e.svc.ListProposals(t.Context(), admin, application.ListProposals{Workspace: e.ws})
		c.Assert(err, qt.ErrorIs, application.ErrForbidden)
		page, err := e.svc.ListProposals(t.Context(), reader, application.ListProposals{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		c.Assert(page.Proposals, qt.HasLen, 3)

		before := e.store.snapshot()
		_, err = e.svc.AcceptProposal(t.Context(), reader, application.AcceptProposal{
			Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
		})
		c.Assert(err, qt.ErrorIs, application.ErrForbidden)
		synctest.Wait()
		c.Assert(deniedOnce(before, e.store.snapshot(), application.CommandAcceptProposal, application.ReasonMissingScope), qt.IsTrue)
		before = e.store.snapshot()
		_, err = e.svc.DismissProposal(t.Context(), reader, application.DismissProposal{
			Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
		})
		c.Assert(err, qt.ErrorIs, application.ErrForbidden)
		synctest.Wait()
		c.Assert(deniedOnce(before, e.store.snapshot(), application.CommandDismissProposal, application.ReasonMissingScope), qt.IsTrue)

		res, err := e.svc.AcceptProposal(t.Context(), writer, application.AcceptProposal{
			Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
		})
		c.Assert(err, qt.IsNil)
		c.Assert(res.Task().Organization(), qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme})
		got, _ := k.proposal("a")
		c.Assert(got.State(), qt.Equals, domain.ProposalAccepted)
	})
}
