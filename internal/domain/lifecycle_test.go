package domain_test

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// lifecycleState is the part of a task the lifecycle changes.
type lifecycleState struct {
	status            domain.Status
	archived, deleted bool
}

// lifecycleOutcome is what the model expects of one transition.
type lifecycleOutcome int

const (
	changes lifecycleOutcome = iota + 1
	keeps
	refusedDeleted
	refusedTransition
)

// expectTransition is the lifecycle of docs/data-model.md §4 written out
// case by case, independently of the table the domain uses.
func expectTransition(s lifecycleState, tr domain.Transition) (lifecycleState, lifecycleOutcome) {
	if s.deleted && tr.Action != domain.ActionDelete && tr.Action != domain.ActionRestore {
		return s, refusedDeleted
	}
	next := s
	switch tr.Action {
	case domain.ActionArchive, domain.ActionUnarchive:
		next.archived = tr.Action == domain.ActionArchive
	case domain.ActionDelete, domain.ActionRestore:
		next.deleted = tr.Action == domain.ActionDelete
	case domain.ActionComplete, domain.ActionCancel, domain.ActionReopen, domain.ActionSetStatus:
		return expectStatus(s, tr)
	}
	if next == s {
		return s, keeps
	}
	return next, changes
}

// expectStatus is the status part of expectTransition: reopen leaves a
// terminal status, and the other status changes leave an active one.
func expectStatus(s lifecycleState, tr domain.Transition) (lifecycleState, lifecycleOutcome) {
	terminal := s.status == domain.StatusCompleted || s.status == domain.StatusCanceled
	fromTerminal := false
	var want domain.Status
	switch tr.Action {
	case domain.ActionComplete:
		want = domain.StatusCompleted
	case domain.ActionCancel:
		want = domain.StatusCanceled
	case domain.ActionReopen:
		want, fromTerminal = cmp.Or(tr.Status, domain.StatusOpen), true
	case domain.ActionSetStatus:
		want = tr.Status
	case domain.ActionArchive, domain.ActionUnarchive, domain.ActionDelete, domain.ActionRestore:
		// Not status changes; expectTransition handles them.
	}
	if s.status == want {
		return s, keeps
	}
	if terminal != fromTerminal {
		return s, refusedTransition
	}
	next := s
	next.status = want
	return next, changes
}

func alertable(s lifecycleState) bool { return s.status.Active() && !s.archived && !s.deleted }

// transitions returns every valid transition: each action, and reopen and
// set_status with each status they take.
func transitions() []domain.Transition {
	var out []domain.Transition
	for _, a := range domain.Actions() {
		switch a {
		case domain.ActionReopen:
			out = append(out, domain.Transition{Action: a})
			fallthrough
		case domain.ActionSetStatus:
			for _, s := range domain.ActiveStatuses() {
				out = append(out, domain.Transition{Action: a, Status: s})
			}
		case domain.ActionComplete, domain.ActionCancel, domain.ActionArchive, domain.ActionUnarchive,
			domain.ActionDelete, domain.ActionRestore:
			out = append(out, domain.Transition{Action: a})
		}
	}
	return out
}

// inState returns a valid task in the state, at revision 4 and activation
// sequence 3, with its terminal, archive and delete times an hour after
// creation.
func inState(c *qt.C, s lifecycleState) domain.Task {
	c.Helper()
	r := restored(c, s.status).Record()
	r.ActivationSeq = 3
	if s.archived {
		r.ArchivedAt = created.Add(time.Hour)
	}
	if s.deleted {
		r.DeletedAt = created.Add(time.Hour)
	}
	task, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	return task
}

func states() []lifecycleState {
	var out []lifecycleState
	for _, st := range domain.Statuses() {
		for _, archived := range []bool{false, true} {
			for _, deleted := range []bool{false, true} {
				out = append(out, lifecycleState{status: st, archived: archived, deleted: deleted})
			}
		}
	}
	return out
}

// TestEveryTransition applies every valid transition to a task in every
// state and compares the result with the model, field by field.
func TestEveryTransition(t *testing.T) {
	t.Parallel()
	for _, s := range states() {
		for _, tr := range transitions() {
			name := string(s.status) + "/archived=" + strconv.FormatBool(s.archived) + "/deleted=" + strconv.FormatBool(s.deleted) +
				"/" + string(tr.Action) + "/" + string(tr.Status)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				checkTransition(c, s, tr)
			})
		}
	}
}

func checkTransition(c *qt.C, s lifecycleState, tr domain.Transition) {
	c.Helper()
	before := inState(c, s)
	at := created.Add(5 * time.Hour)
	by := fixed(c).other
	after, changed, err := before.Apply(tr, at, by)
	want, outcome := expectTransition(s, tr)

	switch outcome {
	case refusedDeleted:
		c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
		c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrInvalidTransition)
		assertFieldError(c, err, "id", domain.ReasonDeleted)
		c.Assert(err, qt.ErrorMatches, "id: the task is deleted; only the owner can restore it")
		c.Assert(after == domain.Task{} && !changed, qt.IsTrue)
		return
	case refusedTransition:
		c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
		c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrDeleted)
		assertFieldError(c, err, "status", domain.ReasonInvalidTransition)
		c.Assert(after == domain.Task{} && !changed, qt.IsTrue)
		return
	case keeps:
		c.Assert(err, qt.IsNil)
		c.Assert(changed, qt.IsFalse)
		c.Assert(after, qt.Equals, before, qt.Commentf("a no-op keeps the revision and every field"))
		return
	case changes:
	}
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	r := before.Record()
	r.Status = want.status
	r.Revision = 5
	r.UpdatedAt, r.UpdatedBy = domain.Instant(at), by
	r.CompletedAt, r.CanceledAt = keepOrStamp(r.CompletedAt, s.status, want.status, domain.StatusCompleted, at),
		keepOrStamp(r.CanceledAt, s.status, want.status, domain.StatusCanceled, at)
	r.ArchivedAt = flagTime(r.ArchivedAt, s.archived, want.archived, at)
	r.DeletedAt = flagTime(r.DeletedAt, s.deleted, want.deleted, at)
	if !alertable(s) && alertable(want) {
		r.ActivationSeq = 4
	}
	c.Assert(after.Record(), qt.Equals, r)
	c.Assert(after.Alertable(), qt.Equals, alertable(want))
	c.Assert(before.Record().Revision, qt.Equals, domain.Revision(4), qt.Commentf("Apply must not change the receiver"))
	back, err := domain.RestoreTask(after.Record())
	c.Assert(err, qt.IsNil, qt.Commentf("every reachable task is a valid record"))
	c.Assert(back, qt.Equals, after)
}

// keepOrStamp is the expected terminal time of one terminal status: kept
// while the status stays, set when the task moves to it, cleared when it
// leaves it.
func keepOrStamp(old time.Time, from, to, terminal domain.Status, at time.Time) time.Time {
	switch {
	case to != terminal:
		return time.Time{}
	case from == terminal:
		return old
	default:
		return domain.Instant(at)
	}
}

func flagTime(old time.Time, was, is bool, at time.Time) time.Time {
	switch {
	case !is:
		return time.Time{}
	case was:
		return old
	default:
		return domain.Instant(at)
	}
}

// TestActivationSequence walks one task through the reactivations of
// docs/data-model.md §4: only a step that makes the task alertable again
// counts, so reopening an archived task does not, and unarchiving it then
// does.
func TestActivationSequence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	task, err := domain.CreateTask(newTask(c))
	c.Assert(err, qt.IsNil)
	c.Assert(task.ActivationSeq(), qt.Equals, int64(1))
	by := fixed(c).owner
	steps := []struct {
		tr   domain.Transition
		want int64
	}{
		{domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting}, 1},
		{domain.Transition{Action: domain.ActionComplete}, 1},
		{domain.Transition{Action: domain.ActionReopen, Status: domain.StatusInProgress}, 2},
		{domain.Transition{Action: domain.ActionArchive}, 2},
		{domain.Transition{Action: domain.ActionCancel}, 2},
		{domain.Transition{Action: domain.ActionReopen}, 2},
		{domain.Transition{Action: domain.ActionUnarchive}, 3},
		{domain.Transition{Action: domain.ActionDelete}, 3},
		{domain.Transition{Action: domain.ActionRestore}, 4},
		{domain.Transition{Action: domain.ActionRestore}, 4},
	}
	for i, step := range steps {
		task, _, err = task.Apply(step.tr, created.Add(time.Duration(i+1)*time.Minute), by)
		c.Assert(err, qt.IsNil, qt.Commentf("step %d", i))
		c.Assert(task.ActivationSeq(), qt.Equals, step.want, qt.Commentf("step %d: %+v", i, step.tr))
	}
	c.Assert(task.Revision(), qt.Equals, domain.Revision(10), qt.Commentf("nine changes and one no-op"))
	c.Assert(task.Status(), qt.Equals, domain.StatusOpen)
}

func TestTransitionMessages(t *testing.T) {
	t.Parallel()
	tests := []struct {
		from domain.Status
		tr   domain.Transition
		msg  string
	}{
		{
			domain.StatusCanceled,
			domain.Transition{Action: domain.ActionComplete},
			"a " + string(domain.StatusCanceled) + " task cannot be completed; reopen it first",
		},
		{domain.StatusCompleted, domain.Transition{Action: domain.ActionCancel}, "a completed task cannot be canceled; reopen it first"},
		{
			domain.StatusInProgress,
			domain.Transition{Action: domain.ActionReopen},
			"the task is in_progress, not completed or canceled; set its status instead",
		},
		{
			domain.StatusCompleted,
			domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting},
			"a completed task has no active status to change; reopen it instead",
		},
	}
	for _, tc := range tests {
		t.Run(string(tc.tr.Action), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			_, _, err := restored(c, tc.from).Apply(tc.tr, created, fixed(c).owner)
			c.Assert(err, qt.ErrorMatches, "status: "+tc.msg)
		})
	}
}

func TestTransitionValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		tr     domain.Transition
		field  string
		reason string
		msg    string
	}{
		{"unknown action", domain.Transition{Action: "snooze"}, "action", domain.ReasonInvalidValue, `unknown lifecycle action "snooze"`},
		{"no action", domain.Transition{}, "action", domain.ReasonInvalidValue, `unknown lifecycle action ""`},
		{
			"set_status without a status",
			domain.Transition{Action: domain.ActionSetStatus},
			"status", domain.ReasonRequired, "set_status needs the status to set",
		},
		{
			"set_status to a terminal status",
			domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusCompleted},
			"status", domain.ReasonInvalidValue, "the status must be open, in_progress or waiting",
		},
		{
			"reopen to a terminal status",
			domain.Transition{Action: domain.ActionReopen, Status: domain.StatusCanceled},
			"status", domain.ReasonInvalidValue, "the status must be open, in_progress or waiting",
		},
		{
			"reopen to an unknown status",
			domain.Transition{Action: domain.ActionReopen, Status: "snoozed"},
			"status", domain.ReasonInvalidValue, "the status must be open, in_progress or waiting",
		},
		{
			"cancel with a status",
			domain.Transition{Action: domain.ActionCancel, Status: domain.StatusOpen},
			"status", domain.ReasonInvalidValue, "cancel takes no status",
		},
		{
			"archive with a status",
			domain.Transition{Action: domain.ActionArchive, Status: domain.StatusWaiting},
			"status", domain.ReasonInvalidValue, "archive takes no status",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			err := tc.tr.Validate()
			assertFieldError(c, err, tc.field, tc.reason)
			c.Assert(err, qt.ErrorMatches, tc.field+": "+tc.msg)
			// Apply checks the transition before the task, so even a
			// deleted task reports the bad input.
			task := inState(c, lifecycleState{status: domain.StatusOpen, deleted: true})
			_, _, applied := task.Apply(tc.tr, created, fixed(c).owner)
			c.Assert(applied, qt.ErrorMatches, tc.field+": "+tc.msg)
		})
	}
	for _, tr := range transitions() {
		c := qt.New(t)
		c.Assert(tr.Validate(), qt.IsNil, qt.Commentf("%+v", tr))
	}
}

func TestApplyNeedsAnActor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	// The actor is checked first, before the transition and the task.
	_, changed, err := restored(c, domain.StatusOpen).Apply(domain.Transition{Action: "bogus"}, created, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
	c.Assert(changed, qt.IsFalse)
}

func TestVisibilityAndAlertable(t *testing.T) {
	t.Parallel()
	for _, s := range states() {
		c := qt.New(t)
		task := inState(c, s)
		want := domain.VisibilityWorking
		switch {
		case s.deleted:
			want = domain.VisibilityDeleted
		case s.archived:
			want = domain.VisibilityArchived
		}
		c.Assert(task.Visibility(), qt.Equals, want, qt.Commentf("%+v", s))
		c.Assert(task.Alertable(), qt.Equals, alertable(s), qt.Commentf("%+v", s))
		c.Assert(task.Archived(), qt.Equals, s.archived)
		c.Assert(task.Deleted(), qt.Equals, s.deleted)
		c.Assert(task.Visibility().Valid(), qt.IsTrue)
	}
}

func TestLifecycleSets(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(domain.Actions(), qt.DeepEquals, []domain.Action{
		"complete", "cancel", "reopen", "set_status", "archive", "unarchive", "delete", "restore",
	})
	c.Assert(domain.ActiveStatuses(), qt.DeepEquals, slices.DeleteFunc(domain.Statuses(), func(s domain.Status) bool { return !s.Active() }))
	c.Assert(domain.Visibilities(), qt.DeepEquals, []domain.Visibility{"working", "archived", "deleted"})
	for _, v := range []domain.Visibility{"", "Working", "trash"} {
		c.Assert(v.Valid(), qt.IsFalse, qt.Commentf("%q", v))
	}
	_, ok := errors.AsType[*domain.FieldError](domain.Transition{}.Validate())
	c.Assert(ok, qt.IsTrue)
}
