package application_test

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) conflicts(target domain.ContextTarget) application.ContextSnapshot {
	e.c.Helper()
	card, found := e.card(target)
	e.c.Assert(found, qt.IsTrue)
	e.c.Assert(card.Snapshot, qt.IsNotNil)
	return *card.Snapshot
}

func conflictFields(s application.ContextSnapshot) []string {
	var out []string
	for i := range s.Conflicts {
		out = append(out, s.Conflicts[i].Field)
	}
	return out
}

// acceptedIssue collects the item and accepts its proposal.
func (k *collection) acceptedIssue(item contract.Item) domain.Task {
	k.e.c.Helper()
	k.add(item)
	res, err := k.e.accept(k.pending(item.ExternalID))
	k.e.c.Assert(err, qt.IsNil)
	return res.Task()
}

func due(date string) domain.TaskPatch {
	return domain.TaskPatch{Deadline: domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: date, TimeZone: "UTC"})}
}

func (e *env) mustUpdate(t domain.Task, p domain.TaskPatch) domain.Task {
	e.c.Helper()
	res, err := e.update(e.key(), t.ID(), t.Revision(), p)
	e.c.Assert(err, qt.IsNil)
	return res.Task()
}

func (e *env) addAssignee(t domain.Task, name string, role domain.ContactRole) domain.Task {
	e.c.Helper()
	res, err := e.svc.AddTaskContact(e.c.Context(), e.actor, application.AddTaskContact{
		Workspace: e.ws, Key: e.key(), Task: t.ID(), ID: e.relationID(), Contact: e.createContact(name).ID(), Role: role,
	})
	e.c.Assert(err, qt.IsNil)
	return res.Task()
}

// TestSourceConflictsKeepTheTask: what the source changed since the
// proposal was accepted shows next to the task, which stays as it is.
func TestSourceConflictsKeepTheTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	task := k.acceptedIssue(issue("1", 1))
	accepted := k.ref("1")
	target := domain.TaskContext(task.ID())
	task = e.mustUpdate(task, due("2026-12-11"))
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 0)
	body := issue("1", 3)
	body.Body = "More notes"
	k.add(body)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 0, qt.Commentf("the text is no conflict"))

	task = e.addAssignee(task, "Ada Synthetic", domain.RoleAssignee)
	task = e.addAssignee(task, "Bob Synthetic", domain.RoleRequester)
	changed := issue("1", 9)
	changed.Status, changed.DueDate = contract.StatusDone, "2026-12-12"
	changed.Attributes = contract.AssigneeAttributes(contract.Party{Handle: "kim"})
	k.add(changed)
	got := e.conflicts(target)
	c.Assert(conflictFields(got), qt.DeepEquals, []string{
		application.ContextConflictStatus, application.ContextConflictAssignee, application.ContextConflictDeadline,
	})
	c.Assert(got.MoreConflicts, qt.IsFalse)
	for i := range got.Conflicts {
		row := &got.Conflicts[i]
		c.Check(row.Task == task.ID(), qt.IsTrue)
		c.Check(row.TaskRevision, qt.Equals, task.Revision())
		c.Check(row.Accepted == accepted, qt.IsTrue)
		c.Check(row.Observed == k.ref("1"), qt.IsTrue)
		c.Check(row.SourceURL, qt.Equals, issueURL("1"))
	}
	owner := got.Conflicts[1]
	c.Assert(owner.SourceAssignee, qt.Equals, "kim", qt.Commentf("the source gave no name"))
	c.Assert(owner.TaskAssignees, qt.DeepEquals, []string{"Ada Synthetic"})
	c.Assert(owner.MoreAssignees, qt.IsFalse)
	deadline := got.Conflicts[2]
	c.Assert(deadline.TaskDueDate, qt.Equals, "2026-12-11")
	c.Assert(deadline.SourceDueDate, qt.Equals, "2026-12-12")
	c.Assert(deadline.TaskAssignees, qt.HasLen, 0)

	named := changed
	named.Version, named.UpdatedAt = "v10", minute(10)
	named.Attributes = contract.AssigneeAttributes(contract.Party{Handle: "kim", Name: "Kim Lee"})
	named.DueDate = "2026-12-11"
	k.add(named)
	got = e.conflicts(target)
	c.Assert(conflictFields(got), qt.DeepEquals, []string{application.ContextConflictStatus, application.ContextConflictAssignee})
	c.Assert(got.Conflicts[1].SourceAssignee, qt.Equals, "Kim Lee")
	c.Assert(e.read(task.ID()).Task.Revision(), qt.Equals, task.Revision())

	k.completed(application.CoverageBlocked)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 0, qt.Commentf("the source cannot be read now"))
	k.completed(application.CoverageComplete)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 2)
	gone := named
	gone.Version, gone.UpdatedAt, gone.Deleted = "v12", minute(12), true
	k.add(gone)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 0, qt.Commentf("the object is gone"))
}

// TestSourceDeadlineConflicts: a deadline of the source conflicts with
// one of the task of any kind.
func TestSourceDeadlineConflicts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	instant := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	at := domain.TaskPatch{Deadline: domain.Set(domain.DeadlineInput{
		Kind: domain.DeadlineDatetime, At: instant.Format(time.RFC3339), TimeZone: "UTC",
	})}
	cleared := domain.TaskPatch{Deadline: domain.Clear[domain.DeadlineInput]()}
	for i, tc := range []struct {
		task domain.TaskPatch
		date string
		at   time.Time
		want bool
	}{
		{due("2026-12-15"), "2026-12-14", time.Time{}, true},
		{due("2026-12-14"), "2026-12-14", time.Time{}, false},
		{at, "", instant.Add(time.Hour), true},
		{at, "", instant, false},
		{cleared, "2026-12-14", time.Time{}, true},
		{cleared, "", instant, true},
		{cleared, "", time.Time{}, false},
	} {
		id := fmt.Sprint("due-", i)
		task := e.mustUpdate(k.acceptedIssue(issue(id, 1)), tc.task)
		moved := issue(id, 2)
		moved.DueDate, moved.DueAt = tc.date, tc.at
		k.add(moved)
		got := e.conflicts(domain.TaskContext(task.ID()))
		c.Check(len(got.Conflicts), qt.Equals, map[bool]int{true: 1}[tc.want], qt.Commentf("%d: %+v", i, got.Conflicts))
		if len(got.Conflicts) == 1 {
			c.Check(got.Conflicts[0].SourceDueDate, qt.Equals, tc.date)
			c.Check(got.Conflicts[0].SourceDueAt, qt.Equals, tc.at)
			c.Check(got.Conflicts[0].TaskDueDate == "", qt.Equals, i > 0, qt.Commentf("%d", i))
		}
	}
}

// TestSourceStatusConflicts: only a source that was open when accepted
// and is done now conflicts with a task that is not.
func TestSourceStatusConflicts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	unknown := issue("1", 1)
	unknown.Status, unknown.Attributes = "", nil
	task := k.acceptedIssue(unknown)
	finished := issue("1", 2)
	finished.Status = contract.StatusDone
	k.add(finished)
	c.Assert(e.conflicts(domain.TaskContext(task.ID())).Conflicts, qt.HasLen, 0,
		qt.Commentf("neither the status nor the assignee was known before"))
	open := k.acceptedIssue(issue("2", 1))
	edited := issue("2", 2)
	edited.Attributes = nil
	k.add(edited)
	c.Assert(e.conflicts(domain.TaskContext(open.ID())).Conflicts, qt.HasLen, 0, qt.Commentf("an unassigned issue is no conflict"))
}

// TestSourceConflictsAreBounded: a card shows six conflicts and five
// assignees, and says that there are more.
func TestSourceConflictsAreBounded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	group := e.root("Papers")
	changed := func(id string) contract.Item {
		item := issue(id, 5)
		item.Status, item.DueDate = contract.StatusDone, "2026-12-20"
		item.Attributes = contract.AssigneeAttributes(contract.Party{Handle: "kim"})
		return item
	}
	place := func(id string) domain.Task {
		c.Helper()
		task := k.acceptedIssue(issue(id, 1))
		res, err := e.svc.MoveTask(t.Context(), e.actor, application.MoveTask{
			Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: task.Revision(), Group: group.ID(),
		})
		c.Assert(err, qt.IsNil)
		return res.Task()
	}
	target := domain.GroupContext(group.ID())
	first := place("1")
	for i := range application.MaxConflictAssignees {
		first = e.addAssignee(first, fmt.Sprint("Person ", i), domain.RoleAssignee)
	}
	k.add(changed("1"))
	one := e.conflicts(target)
	c.Assert(one.Conflicts, qt.HasLen, 3)
	c.Assert(one.Conflicts[1].TaskAssignees, qt.HasLen, application.MaxConflictAssignees)
	c.Assert(one.Conflicts[1].MoreAssignees, qt.IsFalse)
	e.addAssignee(first, "One more", domain.RoleAssignee)
	c.Assert(e.conflicts(target).Conflicts[1].TaskAssignees, qt.HasLen, application.MaxConflictAssignees)
	c.Assert(e.conflicts(target).Conflicts[1].MoreAssignees, qt.IsTrue)

	place("2")
	k.add(changed("2"))
	two := e.conflicts(target)
	c.Assert(two.Conflicts, qt.HasLen, application.MaxSnapshotConflicts)
	c.Assert(two.MoreConflicts, qt.IsFalse)
	place("3")
	c.Assert(e.conflicts(target).MoreConflicts, qt.IsTrue, qt.Commentf("the third task was not compared"))
	// Seven differences across three obligations (3 + 2 + 2) force
	// a partial final group, regardless of iteration order.
	for _, id := range []string{"2", "3"} {
		update := issue(id, 9)
		update.Status, update.DueDate = contract.StatusDone, "2026-12-20"
		k.add(update)
	}
	partial := e.conflicts(target)
	c.Assert(partial.Conflicts, qt.HasLen, application.MaxSnapshotConflicts)
	c.Assert(partial.MoreConflicts, qt.IsTrue)
}

// TestPartOfTheConflictsOfATask: the room left for conflicts cuts those of
// one task.
func TestPartOfTheConflictsOfATask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	task := k.acceptedIssue(issue("0", 1))
	for i := 1; i <= 4; i++ {
		id := strconv.Itoa(i)
		k.add(issue(id, 1))
		res, err := e.attach(k.pending(id), task)
		c.Assert(err, qt.IsNil)
		task = res.Task()
		c.Check(e.conflicts(domain.TaskContext(task.ID())).MoreConflicts, qt.Equals, i == 4,
			qt.Commentf("%d sources, of which four are compared", i+1))
	}
	target := domain.TaskContext(task.ID())
	for i := range 5 {
		item := issue(strconv.Itoa(i), 5)
		item.Status, item.DueDate = contract.StatusDone, "2026-12-20"
		item.Attributes = contract.AssigneeAttributes(contract.Party{Handle: "kim"})
		k.add(item)
	}
	got := e.conflicts(target)
	c.Assert(got.Conflicts, qt.HasLen, application.MaxSnapshotConflicts)
	c.Assert(got.MoreConflicts, qt.IsTrue)
}

// TestDeadlineFromASourceConflict: a new deadline can cite the source
// conflict that it resolves, and nothing else.
func TestDeadlineFromASourceConflict(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	task := e.mustUpdate(k.acceptedIssue(issue("1", 1)), due("2026-12-11"))
	other := e.create("Another").Task()
	moved := issue("1", 9)
	moved.DueDate = "2026-12-12"
	k.add(moved)
	old := k.ref("1")
	again := moved
	again.Version, again.UpdatedAt, again.Body = "v10", minute(10), "Confirmed"
	k.add(again)
	unaccepted := issue("2", 1)
	unaccepted.DueDate = "2026-12-12"
	k.add(unaccepted)
	unknown, err := domain.EvidenceIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	resolve := func(task domain.Task, date string, ref domain.EvidenceRef) (application.MutationResult, error) {
		return e.svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
			Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: task.Revision(), Patch: due(date), DeadlineEvidence: &ref,
		})
	}
	for name, tc := range map[string]struct {
		task domain.Task
		date string
		ref  domain.EvidenceRef
	}{
		"an older revision":     {task, "2026-12-12", old},
		"another date":          {task, "2026-12-13", k.ref("1")},
		"another task":          {other, "2026-12-12", k.ref("1")},
		"unknown evidence":      {task, "2026-12-12", domain.EvidenceRef{Evidence: unknown, Revision: 1}},
		"an undecided proposal": {task, "2026-12-12", k.ref("2")},
	} {
		_, err = resolve(tc.task, tc.date, tc.ref)
		c.Check(err, qt.ErrorMatches, ".*read the current linked source conflict again.*", qt.Commentf("%s", name))
	}
	res, err := resolve(task, "2026-12-12", k.ref("1"))
	c.Assert(err, qt.IsNil)
	c.Assert(res.Affected, qt.HasLen, 2)
	c.Assert(res.Affected[1].ID, qt.Equals, old.Evidence.String())
	c.Assert(e.conflicts(domain.TaskContext(task.ID())).Conflicts, qt.HasLen, 0)
	_, err = resolve(res.Task(), "2026-12-12", k.ref("1"))
	c.Assert(err, qt.ErrorMatches, ".*read the current linked source conflict again.*", qt.Commentf("there is no conflict any more"))
}

// TestSnapshotSortsTasks: a card of a group lists up to ten tasks, those
// that wait or are under review apart from those to act on.
func TestSnapshotSortsTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	group := e.root("Papers")
	add := func(title string) domain.Task {
		c.Helper()
		id := e.taskID()
		res, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
			Workspace: e.ws, Key: e.key(), ID: id, Title: title, Group: group.ID(),
		})
		c.Assert(err, qt.IsNil)
		return res.Task()
	}
	waiting := add("Wait for Sam")
	_, err := e.transition(waiting.ID(), waiting.Revision(), domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting})
	c.Assert(err, qt.IsNil)
	reviewed := add("Look again")
	e.mustSetReview(application.SetReview{Task: reviewed.ID(), At: e.now().Add(time.Hour)})
	for i := range application.MaxSnapshotObligations - 2 {
		add(fmt.Sprint("Do ", i))
	}
	got := e.conflicts(domain.GroupContext(group.ID()))
	c.Assert(got.MoreTasks, qt.IsFalse)
	c.Assert(got.Actions, qt.HasLen, application.MaxSnapshotObligations-2)
	titles := map[string]bool{}
	for i := range got.Waiting {
		titles[got.Waiting[i].Title] = true
	}
	c.Assert(titles, qt.DeepEquals, map[string]bool{"Wait for Sam": true, "Look again": true})
	add("One more")
	got = e.conflicts(domain.GroupContext(group.ID()))
	c.Assert(got.MoreTasks, qt.IsTrue)
	c.Assert(len(got.Actions)+len(got.Waiting), qt.Equals, application.MaxSnapshotObligations)
}

// TestSnapshotSortsFacts: a card shows a current fact that is verified as
// known and every other open statement as uncertain.
func TestSnapshotSortsFacts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1))
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	known := e.mustRecord(target, fact("Ask Sam"))
	cited := e.mustRecord(target, fact("Due Thursday", k.ref("1")))
	proposed := fact("Maybe Friday")
	proposed.State = domain.ContextProposed
	maybe := e.mustRecord(target, proposed)
	retracted := fact("Never mind")
	retracted.State, retracted.Reason = domain.ContextRetracted, "Wrong issue"
	e.mustRecord(target, retracted)
	got := e.conflicts(target)
	c.Assert(got.Knowledge, qt.HasLen, 2)
	c.Assert(got.Uncertain, qt.HasLen, 1)
	c.Assert(got.Uncertain[0].Item.ID == maybe.ID, qt.IsTrue)
	moved := issue("1", 9)
	moved.DueDate = "2026-12-12"
	k.add(moved)
	got = e.conflicts(target)
	c.Assert(got.Knowledge, qt.HasLen, 1)
	c.Assert(got.Knowledge[0].Item.ID == known.ID, qt.IsTrue)
	c.Assert(got.Uncertain, qt.HasLen, 2)
	c.Assert(got.Uncertain[0].Item.ID == cited.ID || got.Uncertain[1].Item.ID == cited.ID, qt.IsTrue)
}
