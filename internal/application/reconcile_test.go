package application_test

import (
	"bytes"
	"cmp"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// shiftingZones is a tz database whose rules a test changes, as an update
// of the tz database between two starts of the core does. Each zone has a
// fixed offset.
type shiftingZones struct {
	mu   sync.Mutex
	locs map[string]*time.Location
}

func newShiftingZones() *shiftingZones { return &shiftingZones{locs: map[string]*time.Location{}} }

func (z *shiftingZones) Load(name string) (*time.Location, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if loc, ok := z.locs[name]; ok {
		return loc, nil
	}
	return nil, errors.New("unknown time zone " + name)
}

// set gives the zone the offset, in hours east of UTC.
func (z *shiftingZones) set(name string, hours int) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.locs[name] = time.FixedZone(name, hours*3600)
}

// drop removes the zone, as a tz database that no longer holds it.
func (z *shiftingZones) drop(name string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	delete(z.locs, name)
}

// reconcileEnv is an env whose service resolves zones from a
// shiftingZones and logs to a buffer.
type reconcileEnv struct {
	*env
	zones *shiftingZones
	log   *bytes.Buffer
}

func newReconcileEnv(c *qt.C) *reconcileEnv {
	c.Helper()
	e := &reconcileEnv{env: newEnv(c), zones: newShiftingZones(), log: &bytes.Buffer{}}
	e.zones.set("Test/Shift", 1)
	e.zones.set("Test/Gone", 3)
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("service"), Lineage: lineage, Version: version, BuildID: buildID,
		Zones: e.zones, Logger: slog.New(slog.NewJSONHandler(e.log, nil)), Publisher: e.hub,
	})
	e.c.Cleanup(e.svc.Close)
	return e
}

// derivedRef is a derived change of the task id at revision 1, as
// notesOf writes it.
func derivedRef(id string) string {
	return "task:" + id + "@+:" + string(application.ChangeDerived)
}

// createDue creates a task with the deadline in.
func (e *reconcileEnv) createDue(in domain.DeadlineInput) domain.Task {
	e.c.Helper()
	res, err := e.svc.CreateTask(e.c.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Due", Deadline: &in,
	})
	e.c.Assert(err, qt.IsNil)
	return res.Task()
}

func (e *reconcileEnv) reconcile() application.Reconciled {
	e.c.Helper()
	r, err := e.svc.ReconcileDeadlines(application.WithRequestID(e.c.Context(), "0123456789ab-0"), e.actor.Principal)
	e.c.Assert(err, qt.IsNil)
	return r
}

func dateIn(zone string) domain.DeadlineInput {
	return domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: zone}
}

// TestReconcileDeadlinesFollowsTheZoneRules: when the offset of a zone
// changes, the overdue time of each date deadline in it moves to the new
// end of its day, under one sequence with a derived change record per task
// at its unchanged revision and one audit record of the system. A datetime
// deadline keeps its instant. A pass that moves nothing writes nothing.
func TestReconcileDeadlinesFollowsTheZoneRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReconcileEnv(c)
	first := e.createDue(dateIn("Test/Shift"))
	second := e.createDue(dateIn("Test/Shift"))
	instant := e.createDue(domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T10:00:00Z", TimeZone: "Test/Shift"})
	c.Assert(first.Deadline().OverdueAt(), qt.Equals, time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC))
	before := e.store.snapshot()
	sub := e.subscribe("", 0)

	c.Assert(e.reconcile(), qt.Equals, application.Reconciled{Checked: 2})
	c.Assert(sub.Take(), qt.HasLen, 0, qt.Commentf("a pass that moves nothing publishes nothing"))
	after := e.store.snapshot()
	c.Assert(after.seq[e.ws], qt.Equals, before.seq[e.ws], qt.Commentf("no change, no sequence"))
	c.Assert(after.changes, qt.HasLen, len(before.changes))
	c.Assert(after.audits, qt.HasLen, len(before.audits))

	e.zones.set("Test/Shift", 2)
	c.Assert(e.reconcile(), qt.Equals, application.Reconciled{Checked: 2, Moved: 2, Commits: 1})
	moved := e.store.snapshot()
	seq := before.seq[e.ws] + 1
	c.Assert(moved.seq[e.ws], qt.Equals, seq)
	for _, task := range []domain.Task{first, second} {
		stored := moved.tasks[task.ID()]
		c.Assert(stored.Deadline().OverdueAt(), qt.Equals, time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC))
		c.Assert(stored.Revision(), qt.Equals, task.Revision())
		c.Assert(stored.Record().UpdatedAt, qt.Equals, task.Record().UpdatedAt)
	}
	c.Assert(moved.tasks[instant.ID()], qt.Equals, instant)
	c.Assert(moved.receipts, qt.HasLen, len(before.receipts), qt.Commentf("no request, no receipt"))

	taskIDs := []string{first.ID().String(), second.ID().String()}
	slices.Sort(taskIDs)
	var records []application.ChangeRecord
	for _, r := range moved.changes[len(before.changes):] {
		r.CommittedAt = time.Time{}
		records = append(records, r)
	}
	c.Assert(records, qt.CmpEquals(cmpDomain), []application.ChangeRecord{
		{Workspace: e.ws, Seq: seq, Ordinal: 0, Kind: application.KindTask, ID: taskIDs[0], Revision: 1, Op: application.ChangeDerived},
		{Workspace: e.ws, Seq: seq, Ordinal: 1, Kind: application.KindTask, ID: taskIDs[1], Revision: 1, Op: application.ChangeDerived},
	})
	c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: seq, refs: []string{derivedRef(taskIDs[0]), derivedRef(taskIDs[1])}}},
		qt.Commentf("subscribers learn of the moved tasks"))

	c.Assert(moved.audits, qt.HasLen, len(before.audits)+1)
	rec := moved.audits[len(moved.audits)-1]
	c.Assert(rec.ID.IsZero(), qt.IsFalse)
	c.Assert(rec.CreatedAt.IsZero(), qt.IsFalse)
	rec.ID, rec.CreatedAt, rec.LastSeenAt = domain.AuditID{}, time.Time{}, time.Time{}
	c.Assert(rec, qt.CmpEquals(cmpDomain), application.AuditRecord{
		Workspace: e.ws, CommitSeq: seq, CommandType: application.CommandReconcileDeadlines, Outcome: application.OutcomeApplied,
		Reason: application.ReasonTZRulesChanged, Actor: e.actor.Principal, ClientKind: application.ClientSystem,
		Affected: []application.AuditEntry{
			{Kind: application.KindTask, ID: taskIDs[0], Before: 1, After: 1, Fields: []string{application.FieldOverdueAt}},
			{Kind: application.KindTask, ID: taskIDs[1], Before: 1, After: 1, Fields: []string{application.FieldOverdueAt}},
		},
		RequestID: "0123456789ab-0", Version: version, BuildID: buildID, RepeatCount: 1,
	})
	c.Assert(application.CheckAuditRecord(rec), qt.IsNil)

	c.Assert(e.reconcile(), qt.Equals, application.Reconciled{Checked: 2}, qt.Commentf("the next start finds nothing to move"))
	c.Assert(sub.Take(), qt.HasLen, 0)
	again := e.store.snapshot()
	c.Assert(again.seq[e.ws], qt.Equals, seq)
	c.Assert(again.changes, qt.HasLen, len(moved.changes))
	c.Assert(again.audits, qt.HasLen, len(moved.audits))
	c.Assert(e.log.String(), qt.Equals, "")

	// A client reads the moved time; an edit at the revision it holds
	// does not conflict.
	got, err := e.svc.GetTask(c.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: first.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(got.Task.Deadline().OverdueAt(), qt.Equals, time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC))
	_, err = e.svc.UpdateTask(c.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: first.ID(), ExpectedRevision: first.Revision(),
		Patch: domain.TaskPatch{Title: domain.Set("Due soon")},
	})
	c.Assert(err, qt.IsNil)
}

// TestReconcileDeadlinesInBatches: a pass reads ReconcileBatch tasks per
// transaction, so 257 moved deadlines take two commits, of 256 tasks and
// of 1, each with its own sequence, change records and audit record.
func TestReconcileDeadlinesInBatches(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReconcileEnv(c)
	n := application.ReconcileBatch + 1
	for range n {
		e.createDue(dateIn("Test/Shift"))
	}
	before := e.store.snapshot()
	sub := e.subscribe("", 0)
	e.zones.set("Test/Shift", -5)
	c.Assert(e.reconcile(), qt.Equals, application.Reconciled{Checked: n, Moved: n, Commits: 2})

	moved := e.store.snapshot()
	c.Assert(moved.seq[e.ws], qt.Equals, before.seq[e.ws]+2)
	bySeq := map[int64][]string{}
	for _, r := range moved.changes[len(before.changes):] {
		c.Assert(r.Op, qt.Equals, application.ChangeDerived)
		bySeq[r.Seq] = append(bySeq[r.Seq], r.ID)
	}
	firstBatch, secondBatch := bySeq[before.seq[e.ws]+1], bySeq[before.seq[e.ws]+2]
	c.Assert(firstBatch, qt.HasLen, application.ReconcileBatch)
	c.Assert(secondBatch, qt.HasLen, 1)
	c.Assert(slices.IsSorted(firstBatch), qt.IsTrue, qt.Commentf("a batch goes in ID order"))
	c.Assert(secondBatch[0] > firstBatch[len(firstBatch)-1], qt.IsTrue, qt.Commentf("the next batch starts after the last"))
	var want []note
	for i, batch := range [][]string{firstBatch, secondBatch} {
		nt := note{seq: before.seq[e.ws] + int64(i) + 1}
		for _, id := range batch {
			nt.refs = append(nt.refs, derivedRef(id))
		}
		want = append(want, nt)
	}
	c.Assert(notesOf(sub.Take()), noteCmp, want, qt.Commentf("each commit of the pass is published"))

	audits := moved.audits[len(before.audits):]
	c.Assert(audits, qt.HasLen, 2)
	c.Assert([]int{len(audits[0].Affected), len(audits[1].Affected)}, qt.DeepEquals, []int{application.ReconcileBatch, 1})
	c.Assert([]int64{audits[0].CommitSeq, audits[1].CommitSeq}, qt.DeepEquals, []int64{before.seq[e.ws] + 1, before.seq[e.ws] + 2})
	for _, task := range moved.tasks {
		c.Assert(task.Deadline().OverdueAt(), qt.Equals, time.Date(2026, 12, 5, 5, 0, 0, 0, time.UTC))
	}
}

// TestReconcileDeadlinesSkipsAZoneThatDoesNotLoad: a deadline whose zone
// the tz database no longer holds keeps its stored time and is logged,
// the pass does not fail, and the other deadlines still move.
func TestReconcileDeadlinesSkipsAZoneThatDoesNotLoad(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReconcileEnv(c)
	gone := e.createDue(dateIn("Test/Gone"))
	shifted := e.createDue(dateIn("Test/Shift"))
	e.zones.drop("Test/Gone")
	e.zones.set("Test/Shift", 0)

	c.Assert(e.reconcile(), qt.Equals, application.Reconciled{Checked: 2, Moved: 1, Skipped: 1, Commits: 1})
	state := e.store.snapshot()
	c.Assert(state.tasks[gone.ID()], qt.Equals, gone)
	c.Assert(state.tasks[shifted.ID()].Deadline().OverdueAt(), qt.Equals, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	rec := state.audits[len(state.audits)-1]
	c.Assert(rec.Affected, qt.HasLen, 1)
	c.Assert(rec.Affected[0].ID, qt.Equals, shifted.ID().String())

	var line struct {
		Level     string `json:"level"`
		Msg       string `json:"msg"`
		RequestID string `json:"request_id"`
		Workspace string `json:"workspace"`
		Task      string `json:"task"`
		Zone      string `json:"zone"`
		Error     string `json:"error"`
	}
	c.Assert(json.Unmarshal(bytes.TrimSpace(e.log.Bytes()), &line), qt.IsNil, qt.Commentf("one line: %s", e.log.String()))
	c.Assert(line.Level, qt.Equals, "WARN")
	c.Assert(line.Msg, qt.Equals, "kept the overdue time of a date deadline whose zone did not resolve")
	c.Assert([]string{line.RequestID, line.Workspace, line.Task, line.Zone}, qt.DeepEquals,
		[]string{"0123456789ab-0", e.ws.String(), gone.ID().String(), "Test/Gone"})
	c.Assert(line.Error, qt.Equals, "deadline.time_zone: the time zone Test/Gone is not in the tz database")
}

// TestReconcileDeadlinesStopsOnAStoreFailure: a store failure ends the
// pass with the error, and nothing is written.
func TestReconcileDeadlinesStopsOnAStoreFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReconcileEnv(c)
	e.createDue(dateIn("Test/Shift"))
	e.zones.set("Test/Shift", 4)
	broken := errors.New("disk I/O error")
	e.store.fail = broken
	before := e.store.snapshot()
	_, err := e.svc.ReconcileDeadlines(c.Context(), e.actor.Principal)
	c.Assert(err, qt.ErrorIs, broken)
	c.Assert(e.store.snapshot().audits, qt.HasLen, len(before.audits), qt.Commentf("the failed batch rolled back"))
}

// TestReconcileDeadlinesCoversEveryWorkspace: the pass runs over each
// workspace of the owner, and only those.
func TestReconcileDeadlinesCoversEveryWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReconcileEnv(c)
	e.createDue(dateIn("Test/Shift"))
	home := e.ws
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	e.ws = other
	e.createDue(dateIn("Test/Shift"))
	stranger := e.workspace()
	e.store.addMember(stranger, e.principal())
	e.zones.set("Test/Shift", 2)

	c.Assert(e.reconcile(), qt.Equals, application.Reconciled{Checked: 2, Moved: 2, Commits: 2})
	var workspaces []domain.WorkspaceID
	for _, r := range e.store.snapshot().audits {
		if r.ClientKind == application.ClientSystem {
			workspaces = append(workspaces, r.Workspace)
		}
	}
	slices.SortFunc(workspaces, func(a, b domain.WorkspaceID) int { return cmp.Compare(a.String(), b.String()) })
	want := []domain.WorkspaceID{home, other}
	slices.SortFunc(want, func(a, b domain.WorkspaceID) int { return cmp.Compare(a.String(), b.String()) })
	c.Assert(workspaces, qt.CmpEquals(cmpDomain), want)
}
