package application_test

import (
	"errors"
	"testing"
	"time"
	"uuid"

	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
)

// sent is a request that succeeded, with the result it got.
type sent struct {
	create     *application.CreateTask
	complete   *application.CompleteTask
	transition *application.TransitionTask
	update     *application.UpdateTask
	result     application.MutationResult
	pruned     bool
}

type modelTask struct {
	revision   domain.Revision
	status     domain.Status
	archived   bool
	deleted    bool
	activation int64
	urgency    domain.Urgency
	pinned     bool
	deadline   modelDeadline
}

// modelDeadline is a deadline as the model sees it; the zero value is
// none. The instant of a datetime, at, is in microseconds since the
// epoch, so two inputs that name one instant with different offsets are
// equal.
type modelDeadline struct {
	kind domain.DeadlineKind
	date string
	at   int64
	zone string
}

// deadlineOf is the deadline that the input in names.
func deadlineOf(t *rapid.T, in domain.DeadlineInput) modelDeadline {
	switch in.Kind {
	case domain.DeadlineDate:
		return modelDeadline{kind: domain.DeadlineDate, date: in.Date, zone: in.TimeZone}
	case domain.DeadlineDatetime:
		at, err := time.Parse(time.RFC3339, in.At)
		if err != nil {
			t.Fatalf("the model cannot read %q: %v", in.At, err)
		}
		return modelDeadline{kind: domain.DeadlineDatetime, at: at.UnixMicro(), zone: in.TimeZone}
	case domain.DeadlineNone:
	}
	return modelDeadline{}
}

// matches reports whether d is the model's deadline, with the overdue
// time that follows from it: the next local midnight for a date, the
// instant for a datetime.
func (md modelDeadline) matches(d domain.Deadline) bool {
	switch md.kind {
	case domain.DeadlineDate:
		loc, err := tz.Database{}.Load(md.zone)
		if err != nil {
			return false
		}
		day, err := time.ParseInLocation(time.DateOnly, md.date, loc)
		if err != nil {
			return false
		}
		end := time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, loc)
		return d.Kind() == domain.DeadlineDate && d.Date().String() == md.date && d.Zone() == md.zone && d.OverdueAt().Equal(end)
	case domain.DeadlineDatetime:
		return d.Kind() == domain.DeadlineDatetime && d.At().UnixMicro() == md.at && d.Zone() == md.zone &&
			d.OverdueAt().Equal(d.At())
	case domain.DeadlineNone:
	}
	return d.IsZero()
}

func (mt modelTask) alertable() bool { return mt.status.Active() && !mt.archived && !mt.deleted }

// step is the lifecycle of docs/data-model.md §4 as the model sees it: the
// task after the transition, whether it changed, and the sentinel of the
// refusal if there is one.
func (mt modelTask) step(tr domain.Transition) (modelTask, bool, error) {
	if mt.deleted && tr.Action != domain.ActionDelete && tr.Action != domain.ActionRestore {
		return mt, false, domain.ErrDeleted
	}
	next := mt
	switch tr.Action {
	case domain.ActionComplete:
		next.status = domain.StatusCompleted
	case domain.ActionCancel:
		next.status = domain.StatusCanceled
	case domain.ActionReopen, domain.ActionSetStatus:
		next.status = tr.Status
		if next.status == "" {
			next.status = domain.StatusOpen
		}
	case domain.ActionArchive, domain.ActionUnarchive:
		next.archived = tr.Action == domain.ActionArchive
	case domain.ActionDelete, domain.ActionRestore:
		next.deleted = tr.Action == domain.ActionDelete
	}
	if next == mt {
		return mt, false, nil
	}
	// Reopen leaves a terminal status; every other status change starts
	// from an active one.
	if next.status != mt.status && mt.status.Active() == (tr.Action == domain.ActionReopen) {
		return mt, false, domain.ErrInvalidTransition
	}
	next.revision++
	if !mt.alertable() && next.alertable() {
		next.activation++
	}
	return next, true, nil
}

func (mt modelTask) matches(task domain.Task) bool {
	return task.Revision() == mt.revision && task.Status() == mt.status && task.Archived() == mt.archived &&
		task.Deleted() == mt.deleted && task.ActivationSeq() == mt.activation &&
		task.Record().Urgency == mt.urgency && task.Pinned() == mt.pinned && mt.deadline.matches(task.Deadline())
}

// edit is the patch rule as the model sees it, for patches of the
// urgency, the pin and the deadline with valid values: a deleted task
// refuses every edit, and an edit that sets the values the task has
// changes nothing. Clearing the deadline and setting kind none both
// remove it.
func (mt modelTask) edit(t *rapid.T, p domain.TaskPatch) (modelTask, bool, error) {
	if mt.deleted {
		return mt, false, domain.ErrDeleted
	}
	next := mt
	if u, ok := p.Urgency.Value(); ok {
		next.urgency = u
	}
	if v, ok := p.Pinned.Value(); ok {
		next.pinned = v
	}
	if in, ok := p.Deadline.Value(); ok {
		next.deadline = deadlineOf(t, in)
	} else if p.Deadline.Cleared() {
		next.deadline = modelDeadline{}
	}
	if next == mt {
		return mt, false, nil
	}
	next.revision++
	return next, true, nil
}

// drawEdit draws a patch of the urgency, the pin and the deadline; each
// may be left out. A deadline is absent, cleared, none, a date or an
// instant, in a few zones; two of the instants are one instant written
// with different offsets.
func drawEdit(t *rapid.T) domain.TaskPatch {
	var p domain.TaskPatch
	if rapid.Bool().Draw(t, "set urgency") {
		p.Urgency = domain.Set(rapid.SampledFrom(domain.Urgencies()).Draw(t, "urgency"))
	}
	if rapid.Bool().Draw(t, "set pin") {
		p.Pinned = domain.Set(rapid.Bool().Draw(t, "pinned"))
	}
	zone := rapid.SampledFrom([]string{"Europe/Prague", "America/New_York", "UTC"}).Draw(t, "zone")
	switch rapid.SampledFrom([]string{"absent", "null", "none", "date", "at"}).Draw(t, "deadline") {
	case "null":
		p.Deadline = domain.Clear[domain.DeadlineInput]()
	case "none":
		p.Deadline = domain.Set(domain.DeadlineInput{Kind: domain.DeadlineNone})
	case "date":
		p.Deadline = domain.Set(domain.DeadlineInput{
			Kind: domain.DeadlineDate, Date: rapid.SampledFrom([]string{"2026-12-04", "2027-03-28"}).Draw(t, "date"), TimeZone: zone,
		})
	case "at":
		p.Deadline = domain.Set(domain.DeadlineInput{
			Kind: domain.DeadlineDatetime, TimeZone: zone,
			At: rapid.SampledFrom([]string{"2026-12-04T10:00:00Z", "2026-12-04T11:00:00+01:00", "2027-03-28T01:30:00Z"}).Draw(t, "at"),
		})
	}
	return p
}

// drawTransition draws any valid lifecycle transition.
func drawTransition(t *rapid.T) domain.Transition {
	tr := domain.Transition{Action: rapid.SampledFrom(domain.Actions()).Draw(t, "action")}
	switch tr.Action {
	case domain.ActionSetStatus:
		tr.Status = rapid.SampledFrom(domain.ActiveStatuses()).Draw(t, "status")
	case domain.ActionReopen:
		tr.Status = rapid.SampledFrom(append([]domain.Status{""}, domain.ActiveStatuses()...)).Draw(t, "status")
	case domain.ActionComplete, domain.ActionCancel, domain.ActionArchive, domain.ActionUnarchive,
		domain.ActionDelete, domain.ActionRestore:
	}
	return tr
}

// machine drives the service with random commands and checks every result
// against a model of the idempotency, revision and lifecycle rules.
type machine struct {
	store *memStore
	svc   *application.Service
	ws    domain.WorkspaceID
	actor application.Actor
	seq   *ids.Sequence
	tasks map[domain.TaskID]modelTask
	order []domain.TaskID
	sent  []sent
}

func newMachine(t *rapid.T) *machine {
	m := &machine{store: newMemStore(), seq: ids.NewSequence("machine"), tasks: map[domain.TaskID]modelTask{}}
	ws, err := domain.WorkspaceIDFrom(m.uuid(t))
	if err != nil {
		t.Fatal(err)
	}
	p, err := domain.PrincipalIDFrom(m.uuid(t))
	if err != nil {
		t.Fatal(err)
	}
	m.ws, m.actor = ws, application.Actor{Principal: p}
	m.store.addMember(ws, p)
	clock := &stepClock{now: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)}
	m.svc = application.New(application.Config{
		Store: m.store, Clock: clock, IDs: ids.NewSequence("ids"), Lineage: lineage, Zones: tz.Database{},
	})
	return m
}

func (m *machine) uuid(t *rapid.T) uuid.UUID {
	u, err := m.seq.NewUUID()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (m *machine) key(t *rapid.T) domain.IdempotencyKey {
	k, err := domain.IdempotencyKeyFrom(m.uuid(t))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (m *machine) create(t *rapid.T) {
	cmd := application.CreateTask{
		Workspace: m.ws,
		Key:       m.key(t),
		Title:     rapid.SampledFrom([]string{"Call", "Write", "Review", " Plan "}).Draw(t, "title"),
	}
	if rapid.Bool().Draw(t, "client ID") {
		id, err := domain.TaskIDFrom(m.uuid(t))
		if err != nil {
			t.Fatal(err)
		}
		cmd.ID = id
	}
	res, err := m.svc.CreateTask(t.Context(), m.actor, cmd)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if res.Outcome != application.OutcomeApplied || res.Replayed || res.Task().Revision() != 1 {
		t.Fatalf("create returned %+v", res)
	}
	if !cmd.ID.IsZero() && res.Task().ID() != cmd.ID {
		t.Fatalf("create ignored the client ID")
	}
	m.tasks[res.Task().ID()] = modelTask{revision: 1, status: domain.StatusOpen, activation: 1, urgency: domain.UrgencyNormal}
	m.order = append(m.order, res.Task().ID())
	m.sent = append(m.sent, sent{create: &cmd, result: res})
}

func (m *machine) pick(t *rapid.T) domain.TaskID {
	if len(m.order) == 0 {
		t.Skip("no task")
	}
	return rapid.SampledFrom(m.order).Draw(t, "task")
}

func (m *machine) completeCurrent(t *rapid.T) {
	id := m.pick(t)
	cmd := application.CompleteTask{Workspace: m.ws, Key: m.key(t), ID: id, ExpectedRevision: m.tasks[id].revision}
	res, err := m.svc.CompleteTask(t.Context(), m.actor, cmd)
	if m.expect(t, id, domain.Transition{Action: domain.ActionComplete}, res, err) {
		m.sent = append(m.sent, sent{complete: &cmd, result: res})
	}
}

func (m *machine) transitionCurrent(t *rapid.T) {
	id := m.pick(t)
	cmd := application.TransitionTask{
		Workspace: m.ws, Key: m.key(t), ID: id, ExpectedRevision: m.tasks[id].revision, Transition: drawTransition(t),
	}
	res, err := m.svc.TransitionTask(t.Context(), m.actor, cmd)
	if m.expect(t, id, cmd.Transition, res, err) {
		m.sent = append(m.sent, sent{transition: &cmd, result: res})
	}
}

func (m *machine) updateCurrent(t *rapid.T) {
	id := m.pick(t)
	cmd := application.UpdateTask{Workspace: m.ws, Key: m.key(t), ID: id, ExpectedRevision: m.tasks[id].revision, Patch: drawEdit(t)}
	res, err := m.svc.UpdateTask(t.Context(), m.actor, cmd)
	next, changed, refusal := m.tasks[id].edit(t, cmd.Patch)
	if m.expectStep(t, id, cmd.Patch, modelStep{next, changed, refusal}, res, err) {
		m.sent = append(m.sent, sent{update: &cmd, result: res})
	}
}

// expect checks the answer to a transition at the current revision against
// the model, moves the model on, and reports whether the request was
// accepted. A refused request stores nothing, which Check verifies.
func (m *machine) expect(t *rapid.T, id domain.TaskID, tr domain.Transition, res application.MutationResult, err error) bool {
	next, changed, refusal := m.tasks[id].step(tr)
	return m.expectStep(t, id, tr, modelStep{next, changed, refusal}, res, err)
}

// modelStep is what the model makes of a command: the next task, whether
// the command changes it, and the error that refuses it.
type modelStep struct {
	next    modelTask
	changed bool
	refusal error
}

// expectStep checks the answer to the command cmd against the step the
// model made, and moves the model on when the command was accepted.
func (m *machine) expectStep(t *rapid.T, id domain.TaskID, cmd any, step modelStep, res application.MutationResult, err error) bool {
	want, next, refusal := m.tasks[id], step.next, step.refusal
	if refusal != nil {
		if !errors.Is(err, refusal) {
			t.Fatalf("%+v on %+v returned %v, want %v", cmd, want, err, refusal)
		}
		return false
	}
	if err != nil {
		t.Fatalf("%+v on %+v at the current revision: %v", cmd, want, err)
	}
	outcome := application.OutcomeUnchanged
	if step.changed {
		outcome = application.OutcomeApplied
	}
	if res.Outcome != outcome || res.Replayed || !next.matches(res.Task()) {
		t.Fatalf("%+v on %+v returned %s %+v, want %s %+v", cmd, want, res.Outcome, res.Task().Record(), outcome, next)
	}
	m.tasks[id] = next
	return true
}

// stale sends a completion, another transition or an edit at a revision
// other than the current one: the revision is checked first, so it
// conflicts whatever the command, the patch and the state of the task.
func (m *machine) stale(t *rapid.T) {
	id := m.pick(t)
	want := m.tasks[id]
	stale := want.revision + domain.Revision(rapid.SampledFrom([]int64{-1, 1, 2}).Draw(t, "offset"))
	if stale < 1 {
		t.Skip("no stale revision below 1")
	}
	var err error
	switch rapid.SampledFrom([]string{"complete", "transition", "update"}).Draw(t, "command") {
	case "complete":
		_, err = m.svc.CompleteTask(t.Context(), m.actor, application.CompleteTask{
			Workspace: m.ws, Key: m.key(t), ID: id, ExpectedRevision: stale,
		})
	case "transition":
		_, err = m.svc.TransitionTask(t.Context(), m.actor, application.TransitionTask{
			Workspace: m.ws, Key: m.key(t), ID: id, ExpectedRevision: stale, Transition: drawTransition(t),
		})
	default:
		_, err = m.svc.UpdateTask(t.Context(), m.actor, application.UpdateTask{
			Workspace: m.ws, Key: m.key(t), ID: id, ExpectedRevision: stale, Patch: drawEdit(t),
		})
	}
	rc, isConflict := errors.AsType[*application.RevisionConflictError](err)
	if !isConflict {
		t.Fatalf("a stale command returned %v", err)
	}
	if current, isTask := rc.Current.(application.TaskEntity); !isTask || !want.matches(current.Task) || rc.Expected != stale {
		t.Fatalf("a stale command returned %v", err)
	}
}

func (m *machine) replay(t *rapid.T) {
	if len(m.sent) == 0 {
		t.Skip("nothing sent")
	}
	prior := m.sent[rapid.IntRange(0, len(m.sent)-1).Draw(t, "request")]
	var (
		res application.MutationResult
		err error
	)
	switch {
	case prior.create != nil:
		res, err = m.svc.CreateTask(t.Context(), m.actor, *prior.create)
	case prior.complete != nil:
		res, err = m.svc.CompleteTask(t.Context(), m.actor, *prior.complete)
	case prior.update != nil:
		res, err = m.svc.UpdateTask(t.Context(), m.actor, *prior.update)
	default:
		res, err = m.svc.TransitionTask(t.Context(), m.actor, *prior.transition)
	}
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !res.Replayed || res.CommitSeq != prior.result.CommitSeq || res.CommandType != prior.result.CommandType {
		t.Fatalf("replay returned %+v, want the receipt of %+v", res, prior.result)
	}
	if prior.pruned {
		if res.Outcome != application.OutcomeAlreadyApplied || len(res.Refetch) != 1 || res.Refetch[0].ID != prior.result.Task().ID().String() {
			t.Fatalf("a pruned replay returned %+v", res)
		}
		return
	}
	if res.Outcome != prior.result.Outcome || res.Task() != prior.result.Task() {
		t.Fatalf("replay returned %s %v, want %s %v", res.Outcome, res.Task().Record(), prior.result.Outcome, prior.result.Task().Record())
	}
}

func (m *machine) conflict(t *rapid.T) {
	if len(m.sent) == 0 {
		t.Skip("nothing sent")
	}
	prior := m.sent[rapid.IntRange(0, len(m.sent)-1).Draw(t, "request")]
	var err error
	switch {
	case prior.create != nil:
		cmd := *prior.create
		cmd.Title += " changed"
		_, err = m.svc.CreateTask(t.Context(), m.actor, cmd)
	case prior.complete != nil:
		cmd := *prior.complete
		cmd.ExpectedRevision++
		_, err = m.svc.CompleteTask(t.Context(), m.actor, cmd)
	case prior.update != nil:
		cmd := *prior.update
		cmd.Patch.Title = domain.Set("Changed")
		_, err = m.svc.UpdateTask(t.Context(), m.actor, cmd)
	default:
		cmd := *prior.transition
		cmd.ExpectedRevision++
		_, err = m.svc.TransitionTask(t.Context(), m.actor, cmd)
	}
	if !errors.Is(err, application.ErrIdempotencyConflict) {
		t.Fatalf("reusing a key with another payload returned %v", err)
	}
}

func (m *machine) prune(*rapid.T) {
	m.store.prune()
	for i := range m.sent {
		m.sent[i].pruned = true
	}
}

// Check compares the store with the model after every action.
func (m *machine) Check(t *rapid.T) {
	state := m.store.snapshot()
	if len(state.tasks) != len(m.tasks) {
		t.Fatalf("the store has %d tasks, the model %d", len(state.tasks), len(m.tasks))
	}
	for id, want := range m.tasks {
		if got := state.tasks[id]; !want.matches(got) {
			t.Fatalf("task %s is %+v, want %+v", id, got.Record(), want)
		}
	}
	if len(state.receipts) != len(m.sent) {
		t.Fatalf("the store has %d receipts for %d accepted requests", len(state.receipts), len(m.sent))
	}
}

func TestIdempotencyAndRevisionProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		m := newMachine(t)
		t.Repeat(map[string]func(*rapid.T){
			"create":             m.create,
			"complete current":   m.completeCurrent,
			"transition current": m.transitionCurrent,
			"update current":     m.updateCurrent,
			"stale":              m.stale,
			"replay":             m.replay,
			"conflict":           m.conflict,
			"prune":              m.prune,
			"":                   m.Check,
		})
	})
}
