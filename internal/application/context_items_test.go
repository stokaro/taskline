package application_test

import (
	"encoding/json/v2"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

// cmpContext compares the identifiers of context entities by value.
var cmpContext = cmpopts.EquateComparable(domain.ContextItemID{}, domain.ContextTarget{})

// issueURL is the address of an object in the fake source.
func issueURL(id string) string {
	source := contract.Source{Account: sourceAccount, Resource: sourceResource}
	return fake.New(fake.Config{Provider: "github"}).URLPrefixes(source)[0] + id
}

// issue is an open object of the fake source with an assignee and a due
// date, which its own objects do not have.
func issue(id string, at int) contract.Item {
	return contract.Item{
		ExternalID: id, Version: "v" + id + minute(at).Format("1504"), Kind: "issue", URL: issueURL(id), Title: "Issue " + id,
		Body: "Body", Status: contract.StatusOpen, DueDate: "2026-12-10", CreatedAt: minute(at), UpdatedAt: minute(at),
		Attributes: contract.AssigneeAttributes(contract.Party{Name: "Sam Ruiz", Handle: "sam"}),
	}
}

// collectIssues scans the items into a new collection of a connection
// whose last run completed.
func (e *env) collectIssues(items ...contract.Item) *collection {
	e.c.Helper()
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.add(items...)
	return k
}

func (k *collection) add(items ...contract.Item) {
	k.e.c.Helper()
	for i := range items {
		k.source.PutRaw(sourceAccount, sourceResource, items[i])
	}
	k.ok(run{})
}

func (k *collection) ref(id string) domain.EvidenceRef {
	k.e.c.Helper()
	ev := k.evidence(id)
	return domain.EvidenceRef{Evidence: ev.ID, Revision: ev.Revision}
}

// completed records a finished run of the resource with the coverage.
func (k *collection) completed(coverage application.Coverage) {
	k.e.c.Helper()
	id, err := domain.SourceRunIDFrom(k.e.uuid())
	k.e.c.Assert(err, qt.IsNil)
	k.e.store.mu.Lock()
	defer k.e.store.mu.Unlock()
	if k.e.store.state.collection.runs == nil {
		k.e.store.state.collection.runs = map[domain.SourceRunID]application.SourceRun{}
	}
	at := k.e.clock.Now()
	k.e.store.state.collection.runs[id] = application.SourceRun{
		ID: id, Workspace: k.e.ws, Connection: k.conn.ID(), Resource: sourceResource, State: application.RunStateSucceeded, Attempt: 1,
		StartedAt: at, FinishedAt: at, LeaseUntil: at, Coverage: coverage, Generation: int64(len(k.e.store.state.collection.runs)) + 1,
	}
}

func fact(text string, refs ...domain.EvidenceRef) domain.ContextStatement {
	return domain.ContextStatement{Kind: domain.ContextFact, State: domain.ContextCurrent, Text: text, Evidence: refs}
}

func (e *env) record(cmd application.RecordContextItem) (domain.ContextItem, error) {
	e.c.Helper()
	cmd.Workspace, cmd.Key = e.ws, e.key()
	res, err := e.svc.RecordContextItem(e.c.Context(), e.actor, cmd)
	if err != nil {
		return domain.ContextItem{}, err
	}
	entity, ok := res.Entity.(application.ContextItemEntity)
	e.c.Assert(ok, qt.IsTrue)
	return entity.Item, nil
}

func (e *env) mustRecord(target domain.ContextTarget, statement domain.ContextStatement) domain.ContextItem {
	e.c.Helper()
	item, err := e.record(application.RecordContextItem{Target: target, Statement: statement})
	e.c.Assert(err, qt.IsNil)
	return item
}

func (e *env) unseen(target domain.ContextTarget, limit int) application.ContextChangePage {
	e.c.Helper()
	q := application.ContextChangeQuery{Workspace: e.ws, Target: target, Limit: limit}
	page, err := e.svc.ListContextChanges(e.c.Context(), e.actor, q)
	e.c.Assert(err, qt.IsNil)
	return page
}

func (e *env) seen(target domain.ContextTarget, ids ...int64) (application.ContextSeenEntity, error) {
	e.c.Helper()
	res, err := e.svc.MarkContextSeen(e.c.Context(), e.actor, application.MarkContextSeen{
		Workspace: e.ws, Key: e.key(), Target: target, ChangeIDs: ids,
	})
	if err != nil {
		return application.ContextSeenEntity{}, err
	}
	entity, ok := res.Entity.(application.ContextSeenEntity)
	e.c.Assert(ok, qt.IsTrue)
	return entity, nil
}

func (e *env) view(id domain.ContextItemID, revision domain.Revision) application.ContextItemView {
	e.c.Helper()
	view, err := e.svc.GetContextItem(e.c.Context(), e.actor, e.ws, id, revision)
	e.c.Assert(err, qt.IsNil)
	return view
}

func TestRecordContextItemKeepsEveryVersion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	first := e.mustRecord(target, fact("The review is on Thursday."))
	c.Assert(first.Revision, qt.Equals, domain.Revision(1))
	c.Assert(first.RecordedBy == e.actor.Principal, qt.IsTrue)
	c.Assert(first.ObservedAt, qt.Equals, first.RecordedAt)

	observed := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	edit := application.RecordContextItem{
		ID: first.ID, Target: target, Expected: 1, Observed: observed, Statement: fact("The review is on Friday."),
	}
	edit.Statement.EffectiveFrom, edit.Statement.EffectiveUntil = observed, observed.Add(time.Hour)
	second, err := e.record(edit)
	c.Assert(err, qt.IsNil)
	c.Assert(second.Revision, qt.Equals, domain.Revision(2))
	c.Assert(second.ObservedAt, qt.Equals, observed)
	c.Assert(second.Statement.EffectiveUntil, qt.Equals, observed.Add(time.Hour))
	c.Assert(e.view(first.ID, 0).Item.Revision, qt.Equals, domain.Revision(2))
	c.Assert(e.view(first.ID, 1).Item.Statement.Text, qt.Equals, "The review is on Thursday.")
	c.Assert(e.lastAudit().Affected[0].Before, qt.Equals, domain.Revision(1))
	c.Assert(e.lastAudit().Affected[0].After, qt.Equals, domain.Revision(2))

	_, err = e.record(edit)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	edit.Expected = 2
	edit.Statement.Kind = domain.ContextDecision
	_, err = e.record(edit)
	c.Assert(err, qt.ErrorMatches, ".*target and kind are fixed.*")
	edit.Statement.Kind, edit.Target = domain.ContextFact, domain.ContextTarget{}
	_, err = e.record(edit)
	c.Assert(err, qt.ErrorMatches, ".*target and kind are fixed.*")
}

func TestRecordContextItemRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Prepare the briefing").Task()
	target := domain.TaskContext(task.ID())
	itemID, err := domain.ContextItemIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	unknownID, err := domain.ContextItemIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	evidenceID, err := domain.EvidenceIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	missing := domain.EvidenceRef{Evidence: evidenceID, Revision: 1}
	disputed := fact("x", missing)
	disputed.State, disputed.Reason = domain.ContextDisputed, "Sam disagrees"
	noTask, noGroup := domain.TaskContext(e.taskID()), domain.GroupContext(e.groupID())
	for name, tc := range map[string]struct {
		cmd  application.RecordContextItem
		want error
	}{
		"a negative revision":      {application.RecordContextItem{ID: itemID, Expected: -1, Statement: fact("x")}, domain.ErrValidation},
		"a revision of no item":    {application.RecordContextItem{Expected: 1, Statement: fact("x")}, domain.ErrValidation},
		"an unknown item":          {application.RecordContextItem{ID: unknownID, Expected: 1, Statement: fact("x")}, application.ErrNotFound},
		"an empty statement":       {application.RecordContextItem{Statement: fact(" ")}, domain.ErrValidation},
		"unknown evidence":         {application.RecordContextItem{Statement: fact("x", missing)}, application.ErrNotFound},
		"a dispute over unknown":   {application.RecordContextItem{Statement: disputed}, application.ErrNotFound},
		"an unknown task":          {application.RecordContextItem{Target: noTask, Statement: fact("x")}, application.ErrNotFound},
		"an unknown group":         {application.RecordContextItem{Target: noGroup, Statement: fact("x")}, application.ErrNotFound},
		"observed in the future":   {application.RecordContextItem{Observed: e.now().Add(time.Hour), Statement: fact("x")}, domain.ErrValidation},
		"a chosen ID of a new one": {application.RecordContextItem{ID: itemID, Target: target, Statement: fact("x")}, nil},
		"in the workspace":         {application.RecordContextItem{Statement: fact("x")}, nil},
	} {
		_, err = e.record(tc.cmd)
		if tc.want == nil {
			c.Check(err, qt.IsNil, qt.Commentf("%s", name))
			continue
		}
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%s", name))
	}
	e.deleteTask(task)
	_, err = e.record(application.RecordContextItem{Target: target, Statement: fact("x")})
	c.Assert(err, qt.ErrorMatches, ".*the context target was deleted.*")
	_, err = e.svc.RecordContextItem(t.Context(), e.actor, application.RecordContextItem{Workspace: e.ws, Statement: fact("x")})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("no key"))
}

// TestAFactIsVerifiedByItsEvidence follows one fact through the states of
// the evidence it cites.
func TestAFactIsVerifiedByItsEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1), issue("2", 2))
	one, two := k.ref("1"), k.ref("2")
	item := e.mustRecord(domain.ContextTarget{}, fact("Due Thursday", two, one))
	c.Assert(e.view(item.ID, 0).Verification, qt.Equals, application.ContextVerified)
	c.Assert(e.view(item.ID, 0).VerifiedAt, qt.Equals, k.evidence("1").VerifiedAt)
	single := e.mustRecord(domain.ContextTarget{}, fact("Due Thursday", two))
	c.Assert(e.view(single.ID, 0).VerifiedAt, qt.Equals, k.evidence("2").VerifiedAt)
	alone := e.mustRecord(domain.ContextTarget{}, fact("Said on the phone"))
	c.Assert(e.view(alone.ID, 0).VerifiedAt, qt.Equals, alone.RecordedAt)
	proposed := fact("Maybe Friday")
	proposed.State = domain.ContextProposed
	c.Assert(e.view(e.mustRecord(domain.ContextTarget{}, proposed).ID, 0).Verification, qt.Equals, application.ContextVerificationUnknown)

	k.completed(application.CoverageBlocked)
	c.Assert(e.view(item.ID, 0).Verification, qt.Equals, application.ContextVerificationUnknown, qt.Commentf("the source is blocked since"))
	k.completed(application.CoverageComplete)
	first := e.mustRecord(domain.ContextTarget{}, fact("Due Thursday", one))
	verified := k.evidence("1").VerifiedAt
	moved := issue("1", 9)
	moved.DueDate = "2026-12-12"
	k.add(moved)
	c.Assert(k.ref("1").Revision, qt.Equals, one.Revision+1)
	c.Assert(e.view(item.ID, 0).Verification, qt.Equals, application.ContextVerificationDue)
	c.Assert(k.evidence("1").VerifiedAt.After(verified), qt.IsTrue)
	c.Assert(e.view(first.ID, 0).VerifiedAt, qt.Equals, verified, qt.Commentf("the cited revision was verified then"))
	_, err := e.record(application.RecordContextItem{Statement: fact("Due Thursday", one)})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict, qt.Commentf("a current fact cites current evidence"))
	disputed := fact("Due Thursday", one)
	disputed.State, disputed.Reason = domain.ContextDisputed, "It moved"
	e.mustRecord(domain.ContextTarget{}, disputed)

	gone := issue("2", 12)
	gone.Deleted = true
	k.add(gone)
	c.Assert(e.view(item.ID, 0).Verification, qt.Equals, application.ContextVerificationUnknown)
}

func TestListContextItemsPages(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1))
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	ref := k.ref("1")
	cited := e.mustRecord(target, fact("Cited", ref))
	for range application.MaxContextItems {
		e.mustRecord(target, fact("Another"))
	}
	list := func(q application.ListContextItems) (application.ContextItemPage, error) {
		q.Workspace = e.ws
		return e.svc.ListContextItems(t.Context(), e.actor, q)
	}
	page, err := list(application.ListContextItems{Target: target})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Items, qt.HasLen, application.MaxContextItems)
	c.Assert(page.More, qt.IsTrue)
	rest, err := list(application.ListContextItems{Target: target, After: page.Items[len(page.Items)-1].Item.ID, Limit: 1})
	c.Assert(err, qt.IsNil)
	c.Assert(rest.Items, qt.HasLen, 1)
	c.Assert(rest.More, qt.IsFalse)
	dependents, err := list(application.ListContextItems{Evidence: ref.Evidence})
	c.Assert(err, qt.IsNil)
	c.Assert(dependents.Items, qt.HasLen, 1)
	c.Assert(dependents.Items[0].Item.ID == cited.ID, qt.IsTrue)
	e.mustRecord(target, fact("Cited twice", ref))
	dependents, err = list(application.ListContextItems{Evidence: ref.Evidence, Limit: 1})
	c.Assert(err, qt.IsNil)
	c.Assert(dependents.Items, qt.HasLen, 1)
	c.Assert(dependents.More, qt.IsTrue)
	for _, bad := range []application.ListContextItems{
		{Limit: -1}, {Limit: application.MaxContextItems + 1}, {Target: target, Evidence: ref.Evidence},
	} {
		_, err = list(bad)
		c.Check(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%+v", bad))
	}
	_, err = e.svc.ListContextItems(t.Context(), e.actor, application.ListContextItems{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.GetContextItem(t.Context(), e.actor, e.ws, cited.ID, -1)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.GetContextItem(t.Context(), e.actor, e.ws, cited.ID, 2)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	stranger := application.Actor{Principal: e.principal()}
	_, err = e.svc.GetContextItem(t.Context(), stranger, e.ws, cited.ID, 0)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListContextItems(t.Context(), stranger, application.ListContextItems{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestContextChangesFillTheirPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	for _, text := range []string{"Ask Sam", "Ask Ada", "Ask Grace"} {
		e.mustRecord(target, fact(text))
	}
	page := e.unseen(target, 2)
	c.Assert(page.Changes, qt.HasLen, 2)
	c.Assert(page.More, qt.IsTrue)
	page = e.unseen(target, 3)
	c.Assert(page.Changes, qt.HasLen, 3)
	c.Assert(page.More, qt.IsFalse)
}

func TestContextChangesAreSeenOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1))
	k.completed(application.CoverageComplete)
	e.clock.advance(time.Minute)
	e.process(1)
	e.process(1)
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	first := e.mustRecord(target, fact("Due Thursday", k.ref("1")))
	e.mustRecord(target, fact("Ask Sam"))
	page := e.unseen(target, 1)
	c.Assert(page.More, qt.IsTrue)
	c.Assert(page.CoverageIncomplete, qt.IsFalse)
	c.Assert(page.Changes, qt.HasLen, 1)
	c.Assert(page.Changes[0].View.Item.ID == first.ID, qt.IsTrue)
	c.Assert(page.Changes[0].SourceURL, qt.Equals, "")
	id := page.Changes[0].Change.Sequence

	_, err := e.seen(target, id, id+1)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("the second change was never shown"))
	ack, err := e.seen(target, id)
	c.Assert(err, qt.IsNil)
	c.Assert(ack.Marked, qt.Equals, 1)
	c.Assert(ack.ChangeIDs, qt.DeepEquals, []int64{id})
	entry := e.lastAudit().Affected[0]
	c.Assert(entry.After, qt.Equals, entry.Before+1)
	c.Assert(entry.After, qt.Equals, ack.Revision)
	again, err := e.seen(target, id)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Marked, qt.Equals, 0)
	c.Assert(again.Revision, qt.Equals, ack.Revision, qt.Commentf("nothing changed"))
	c.Assert(e.unseen(target, 20).Changes, qt.HasLen, 1)
	c.Assert(e.unseen(target, 1).More, qt.IsFalse, qt.Commentf("the page holds the last change"))
	most := make([]int64, application.MaxContextChanges)
	for i := range most {
		most[i] = 1000 + int64(i)
	}
	_, err = e.seen(target, most...)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.Not(qt.ErrorMatches), ".*bounded set of distinct.*", qt.Commentf("the set is as large as allowed"))

	// The same statement with other white space is no change; one with
	// another reason is.
	_, err = e.record(application.RecordContextItem{
		ID: first.ID, Expected: 1, Target: target, Statement: fact("Due\n Thursday", k.ref("1")),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(e.unseen(target, 20).Changes, qt.HasLen, 1)
	reasoned := fact("Due Thursday", k.ref("1"))
	reasoned.Reason = "Sam said so"
	_, err = e.record(application.RecordContextItem{ID: first.ID, Expected: 2, Target: target, Statement: reasoned})
	c.Assert(err, qt.IsNil)
	c.Assert(e.unseen(target, 20).Changes, qt.HasLen, 2)

	moved := issue("1", 9)
	moved.DueDate = "2026-12-12"
	k.add(moved)
	changes := e.unseen(target, 20).Changes
	c.Assert(changes, qt.HasLen, 3)
	c.Assert(changes[2].Change.Source, qt.Equals, k.ref("1"))
	c.Assert(changes[2].SourceURL, qt.Equals, issueURL("1"))
	c.Assert(changes[2].View.Verification, qt.Equals, application.ContextVerificationDue)

	other := domain.TaskContext(e.create("Another").Task().ID())
	_, err = e.seen(other, changes[2].Change.Sequence)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	for _, bad := range [][]int64{nil, {0}, {-1, 2}, {3, 3}, make([]int64, application.MaxContextChanges+1)} {
		_, err = e.seen(target, bad...)
		c.Check(err, qt.ErrorMatches, ".*bounded set of distinct.*", qt.Commentf("%v", bad))
	}
	_, err = e.seen(domain.ContextTarget{}, id)
	c.Assert(err, qt.ErrorMatches, ".*select one context.*")
	_, err = e.svc.MarkContextSeen(t.Context(), e.actor, application.MarkContextSeen{Workspace: e.ws, Target: target, ChangeIDs: []int64{id}})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("no key"))
	sorted, err := e.seen(target, changes[2].Change.Sequence, changes[1].Change.Sequence)
	c.Assert(err, qt.IsNil)
	c.Assert(sorted.ChangeIDs, qt.DeepEquals, []int64{changes[1].Change.Sequence, changes[2].Change.Sequence})
	c.Assert(sorted.Marked, qt.Equals, 2)
}

// TestContextCoverage: the changes of a context are complete only while
// each source it cites was read completely by its last run.
func TestContextCoverage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1), issue("2", 1))
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	incomplete := func() bool { return e.unseen(target, 1).CoverageIncomplete }
	c.Assert(incomplete(), qt.IsFalse, qt.Commentf("no fact cites a source"))
	item := e.mustRecord(target, fact("Due Thursday", k.ref("1"), k.ref("2")))
	e.mustRecord(target, fact("Also", k.ref("1")))
	c.Assert(incomplete(), qt.IsTrue, qt.Commentf("no run finished"))
	k.completed(application.CoverageComplete)
	e.clock.advance(time.Minute)
	e.process(2)
	e.process(2)
	c.Assert(incomplete(), qt.IsFalse)
	k.completed(application.CoveragePartial)
	c.Assert(incomplete(), qt.IsTrue)
	k.completed(application.CoverageComplete)
	gone := issue("2", 9)
	gone.Deleted = true
	k.add(gone)
	c.Assert(incomplete(), qt.IsTrue, qt.Commentf("the second source object is gone"))
	retracted := fact("Due Thursday", k.ref("1"))
	retracted.State, retracted.Reason = domain.ContextRetracted, "Wrong issue"
	_, err := e.record(application.RecordContextItem{ID: item.ID, Expected: 1, Target: target, Statement: retracted})
	c.Assert(err, qt.IsNil)
	c.Assert(incomplete(), qt.IsFalse, qt.Commentf("a retracted fact needs no source"))
	for range application.MaxContextItems - 1 {
		e.mustRecord(target, fact("Another"))
	}
	c.Assert(incomplete(), qt.IsFalse)
	k.completed(application.CoveragePartial)
	c.Assert(incomplete(), qt.IsTrue, qt.Commentf("a whole page of facts is still read"))
	k.completed(application.CoverageComplete)
	c.Assert(incomplete(), qt.IsFalse)
	e.mustRecord(target, fact("One too many"))
	c.Assert(incomplete(), qt.IsTrue, qt.Commentf("the check reads one page of facts"))

	for _, q := range []application.ContextChangeQuery{
		{Workspace: e.ws, Limit: 1},
		{Target: target, Limit: 1},
		{Workspace: e.ws, Target: target, Limit: -1},
		{Workspace: e.ws, Target: target, Limit: application.MaxContextChanges + 1},
		{Workspace: e.ws, Target: target, Limit: 1, After: -1},
	} {
		_, err = e.svc.ListContextChanges(t.Context(), e.actor, q)
		c.Check(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%+v", q))
	}
	stranger := application.Actor{Principal: e.principal()}
	_, err = e.svc.ListContextChanges(t.Context(), stranger, application.ContextChangeQuery{Workspace: e.ws, Target: target, Limit: 1})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListContextChanges(t.Context(), e.actor, application.ContextChangeQuery{
		Workspace: e.ws, Target: domain.TaskContext(e.taskID()), Limit: 1,
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

// TestContextCoverageReadsEveryCitation: one source object that is gone
// makes the changes incomplete, wherever the fact cites it.
func TestContextCoverageReadsEveryCitation(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"1", "2"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)
			k := e.collectIssues(issue("1", 1), issue("2", 1))
			target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
			e.mustRecord(target, fact("Due Thursday", k.ref("1"), k.ref("2")))
			k.completed(application.CoverageComplete)
			e.clock.advance(time.Minute)
			e.process(2)
			e.process(2)
			c.Assert(e.unseen(target, 1).CoverageIncomplete, qt.IsFalse)
			gone := issue(id, 9)
			gone.Deleted = true
			k.add(gone)
			c.Assert(e.unseen(target, 1).CoverageIncomplete, qt.IsTrue)
		})
	}
}

// corruptReceipt edits the members of the results that the receipts of
// the command stored.
func (e *env) corruptReceipt(command string, edit func(map[string]any)) {
	e.c.Helper()
	e.store.mu.Lock()
	defer e.store.mu.Unlock()
	for key := range e.store.state.receipts {
		r := e.store.state.receipts[key]
		if r.CommandType != command {
			continue
		}
		var members map[string]any
		e.c.Assert(json.Unmarshal(r.Result, &members), qt.IsNil)
		edit(members)
		b, err := json.Marshal(members)
		e.c.Assert(err, qt.IsNil)
		r.Result = b
		e.store.state.receipts[key] = r
	}
}

// TestReplayedContextResults: a replay reads its result back from the
// receipt, and a receipt that does not hold one is corrupt.
func TestReplayedContextResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1))
	group := domain.GroupContext(e.root("Papers").ID())
	record := application.RecordContextItem{Workspace: e.ws, Key: e.key(), Target: group, Statement: fact("Due Thursday", k.ref("1"))}
	first, err := e.svc.RecordContextItem(t.Context(), e.actor, record)
	c.Assert(err, qt.IsNil)
	id := e.unseen(group, 1).Changes[0].Change.Sequence
	mark := application.MarkContextSeen{Workspace: e.ws, Key: e.key(), Target: group, ChangeIDs: []int64{id}}
	marked, err := e.svc.MarkContextSeen(t.Context(), e.actor, mark)
	c.Assert(err, qt.IsNil)

	// A mark of a context without a revision of its own reads back too.
	unrevised, err := application.DecodeResult(application.CommandMarkContextSeen,
		[]byte(`{"kind":"group","target_id":"`+e.root("Letters").ID().String()+`","change_ids":[3],"marked":0,"revision":0}`))
	c.Assert(err, qt.IsNil)
	seen, ok := unrevised.(application.ContextSeenEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(seen.ChangeIDs, qt.DeepEquals, []int64{3})

	replayRecord := func() (application.MutationResult, error) {
		return e.svc.RecordContextItem(t.Context(), e.actor, record)
	}
	replayMark := func() (application.MutationResult, error) { return e.svc.MarkContextSeen(t.Context(), e.actor, mark) }
	nothing := application.MarkContextSeen{Workspace: e.ws, Key: e.key(), Target: group, ChangeIDs: []int64{id}}
	unmarked, err := e.svc.MarkContextSeen(t.Context(), e.actor, nothing)
	c.Assert(err, qt.IsNil)
	replayNothing := func() (application.MutationResult, error) {
		return e.svc.MarkContextSeen(t.Context(), e.actor, nothing)
	}
	for _, tc := range []struct {
		replay func() (application.MutationResult, error)
		want   application.Entity
	}{{replayRecord, first.Entity}, {replayMark, marked.Entity}, {replayNothing, unmarked.Entity}} {
		again, err := tc.replay()
		c.Assert(err, qt.IsNil)
		c.Assert(again.Replayed, qt.IsTrue)
		c.Assert(again.Entity, qt.CmpEquals(cmpDomain, cmpContext), tc.want)
	}
	for name, tc := range map[string]struct {
		command string
		edit    func(map[string]any)
		replay  func() (application.MutationResult, error)
	}{
		"an unknown member of an item": {application.CommandRecordContextItem, func(m map[string]any) { m["mood"] = 1 }, replayRecord},
		"two targets":                  {application.CommandRecordContextItem, func(m map[string]any) { m["task_id"] = m["id"] }, replayRecord},
		"no item ID":                   {application.CommandRecordContextItem, func(m map[string]any) { m["id"] = "none" }, replayRecord},
		"an unknown member of a mark":  {application.CommandMarkContextSeen, func(m map[string]any) { m["mood"] = 1 }, replayMark},
		"marked below none":            {application.CommandMarkContextSeen, func(m map[string]any) { m["marked"] = -1 }, replayMark},
		"marked more than asked":       {application.CommandMarkContextSeen, func(m map[string]any) { m["marked"] = 2 }, replayMark},
		"a mark without a revision":    {application.CommandMarkContextSeen, func(m map[string]any) { m["revision"] = -1 }, replayMark},
		"a mark of nothing":            {application.CommandMarkContextSeen, func(m map[string]any) { m["change_ids"] = []int64{} }, replayMark},
	} {
		saved := e.store.snapshot()
		e.corruptReceipt(tc.command, tc.edit)
		_, err := tc.replay()
		c.Check(err, qt.IsNotNil, qt.Commentf("%s", name))
		e.store.mu.Lock()
		e.store.state = saved
		e.store.mu.Unlock()
	}
}

func TestCoverageIncludesBoundedGroupAndLinkedProposalDependencies(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	group := e.root("Daily")
	target := domain.GroupContext(group.ID())
	for range application.MaxSnapshotObligations {
		e.addIn(group.ID(), domain.Patch[domain.TaskID]{}, "Follow up")
	}
	c.Assert(e.unseen(target, 1).Gaps, qt.HasLen, 0)
	e.addIn(group.ID(), domain.Patch[domain.TaskID]{}, "Overflow")
	c.Assert(e.unseen(target, 1).Gaps, qt.DeepEquals, []application.ContextGap{{Reason: "more"}})
	k := e.collectIssues(issue("a", 1), issue("b", 1))
	k.add(issue("c", 2), issue("d", 2))
	k.add(issue("e", 3))
	first, err := e.accept(k.pending("a"))
	c.Assert(err, qt.IsNil)
	task := first.Task()
	for _, id := range []string{"b", "c", "d", "e"} {
		before := e.unseen(domain.TaskContext(task.ID()), 1)
		c.Assert(before.Gaps[0].Reason, qt.Equals, "unchecked")
		for _, gap := range before.Gaps {
			c.Assert(gap.Reason, qt.Not(qt.Equals), "more")
		}
		res, err := e.attach(k.pending(id), task)
		c.Assert(err, qt.IsNil)
		task = res.Task()
	}
	c.Assert(e.unseen(domain.TaskContext(task.ID()), 1).Gaps[0].Reason, qt.Equals, "more")
}

func TestCoverageReportsScheduleStatesAndHidesRemovedSources(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("one", 1))
	target := domain.TaskContext(e.create("Prepare").Task().ID())
	e.mustRecord(target, fact("Statement", k.ref("one")))
	k.completed(application.CoverageComplete)
	e.clock.advance(time.Minute)
	e.process(1)
	e.process(1)
	key := progressKey{k.conn.ID(), sourceResource}
	sc := application.SourceSchedule{Workspace: e.ws, Connection: k.conn.ID(), Resource: sourceResource}
	e.store.state.collection.schedules = map[progressKey]application.SourceSchedule{key: sc}
	c.Assert(e.unseen(target, 1).Gaps[0].Reason, qt.Equals, "paused")
	sc.Enabled, sc.Dirty = true, true
	e.store.state.collection.schedules[key] = sc
	c.Assert(e.unseen(target, 1).Gaps[0].Reason, qt.Equals, "queued")
	sc.Dirty = false
	e.store.state.collection.schedules[key] = sc
	c.Assert(e.unseen(target, 1).Gaps, qt.HasLen, 0)
	record := k.conn.Record()
	record.Resources = []string{"elsewhere"}
	changed, err := domain.RestoreSourceConnection(record)
	c.Assert(err, qt.IsNil)
	e.store.state.routing.connections[k.conn.ID()] = changed
	c.Assert(e.unseen(target, 1).Gaps, qt.DeepEquals, []application.ContextGap{{Reason: "unavailable"}})
	delete(e.store.state.routing.connections, k.conn.ID())
	c.Assert(e.unseen(target, 1).Gaps, qt.DeepEquals, []application.ContextGap{{Reason: "unavailable"}})
}

func TestGroupCoverageTraversesEveryTaskAndSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	org := e.createOrg("Synthetic").ID()
	group := e.newGroup(application.CreateGroup{Name: "Briefing", Organization: org}).Group
	for _, id := range []string{"slack", "github"} {
		k := e.collect(e.addProvider(org, domain.EngineAPI, id), fake.Config{})
		k.put(id, "Request", 1)
		k.ok(run{})
		k.completed(application.CoverageComplete)
		accepted, err := e.accept(k.pending(id))
		c.Assert(err, qt.IsNil)
		task := accepted.Task()
		moved, err := e.move(e.actor, task, group.ID(), domain.Patch[domain.TaskID]{})
		c.Assert(err, qt.IsNil)
		mail := e.collect(e.addProvider(org, domain.EngineAPI, "gmail_"+id), fake.Config{})
		mail.put(id, "Message", 2)
		mail.ok(run{})
		mail.completed(application.CoverageComplete)
		_, err = e.attach(mail.pending(id), moved.Task())
		c.Assert(err, qt.IsNil)
	}
	gaps := e.unseen(domain.GroupContext(group.ID()), 1).Gaps
	providers := map[string]bool{}
	for _, g := range gaps {
		c.Assert(g.Reason, qt.Equals, "interpreting")
		providers[g.Provider] = true
	}
	c.Assert(providers, qt.DeepEquals, map[string]bool{"slack": true, "github": true, "gmail_slack": true, "gmail_github": true})
}
