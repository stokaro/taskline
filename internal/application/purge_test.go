package application_test

import (
	"cmp"
	"errors"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// day is the retention window of these tests.
const day = 24 * time.Hour

// deleteTask deletes the task at its revision and returns it deleted.
func (e *env) deleteTask(t domain.Task) domain.Task {
	e.c.Helper()
	res, err := e.transition(t.ID(), t.Revision(), domain.Transition{Action: domain.ActionDelete})
	e.c.Assert(err, qt.IsNil)
	return res.Task()
}

func (e *env) purge() application.Purged {
	e.c.Helper()
	r, err := e.svc.PurgeDeleted(application.WithRequestID(e.c.Context(), "0123456789ab-0"), e.actor.Principal, day)
	e.c.Assert(err, qt.IsNil)
	return r
}

// TestPurgeDeletedAfterTheRetentionWindow: a task deleted a full window
// ago is purged with a change record at the revision after its purge and
// one audit record of the system, and its ID goes to the ledger. A task
// deleted later, a task restored before its window passed and a task that
// was never deleted stay. Once purged, a read or an edit of the ID finds
// nothing, a create of it with a new key is refused, and a replay of its
// create still answers already_applied without the task.
func TestPurgeDeletedAfterTheRetentionWindow(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	createCmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Old"}
	res, err := e.svc.CreateTask(t.Context(), e.actor, createCmd)
	c.Assert(err, qt.IsNil)
	old := e.deleteTask(res.Task())
	restored := e.deleteTask(e.create("Restored").Task())
	live := e.create("Live").Task()

	e.clock.advance(day - time.Second)
	_, err = e.transition(restored.ID(), restored.Revision(), domain.Transition{Action: domain.ActionRestore})
	c.Assert(err, qt.IsNil)
	recent := e.deleteTask(e.create("Recent").Task())
	before := e.store.snapshot()
	sub := e.subscribe("", 0)
	c.Assert(e.purge(), qt.Equals, application.Purged{}, qt.Commentf("the window has not passed"))
	c.Assert(sub.Take(), qt.HasLen, 0)
	c.Assert(e.store.snapshot().seq[e.ws], qt.Equals, before.seq[e.ws], qt.Commentf("a pass that purges nothing writes nothing"))

	e.clock.advance(time.Second)
	c.Assert(e.purge(), qt.Equals, application.Purged{Tasks: 1, Commits: 1})
	after := e.store.snapshot()
	seq := before.seq[e.ws] + 1
	c.Assert(after.seq[e.ws], qt.Equals, seq)
	_, kept := after.tasks[old.ID()]
	c.Assert(kept, qt.IsFalse)
	c.Assert(after.purged, qt.DeepEquals, map[domain.TaskID]domain.Revision{old.ID(): old.Revision() + 1})
	for _, task := range []domain.Task{restored, live, recent} {
		_, kept := after.tasks[task.ID()]
		c.Assert(kept, qt.IsTrue, qt.Commentf("%s", task.Record().Title))
	}
	change := after.changes[len(after.changes)-1]
	c.Assert(change.CommittedAt.IsZero(), qt.IsFalse)
	change.CommittedAt = time.Time{}
	c.Assert(change, qt.CmpEquals(cmpDomain), application.ChangeRecord{
		Workspace: e.ws, Seq: seq, Kind: application.KindTask, ID: old.ID().String(), Revision: old.Revision() + 1,
		Op: application.ChangeChanged,
	})
	c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: seq, refs: []string{ref(old.ID(), 3)}}},
		qt.Commentf("subscribers read the task again and find it gone"))

	c.Assert(after.audits, qt.HasLen, len(before.audits)+1)
	rec := after.audits[len(after.audits)-1]
	rec.ID, rec.CreatedAt, rec.LastSeenAt = domain.AuditID{}, time.Time{}, time.Time{}
	c.Assert(rec, qt.CmpEquals(cmpDomain), application.AuditRecord{
		Workspace: e.ws, CommitSeq: seq, CommandType: application.CommandPurgeDeleted, Outcome: application.OutcomeApplied,
		Reason: application.ReasonRetentionExpired, Actor: e.actor.Principal, ClientKind: application.ClientSystem,
		Affected:  []application.AuditEntry{{Kind: application.KindTask, ID: old.ID().String(), Before: 2, After: 3}},
		RequestID: "0123456789ab-0", Version: version, BuildID: buildID, RepeatCount: 1,
	})
	c.Assert(application.CheckAuditRecord(rec), qt.IsNil)
	receipt := after.receipts[application.ReceiptKey{Lineage: lineage, Actor: e.actor.Principal, Key: createCmd.Key}]
	c.Assert(receipt.Result, qt.IsNil, qt.Commentf("no stored result keeps the purged task"))

	_, err = e.svc.GetTask(t.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: old.ID()})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.transition(old.ID(), old.Revision(), domain.Transition{Action: domain.ActionRestore})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a stale restore finds nothing"))
	_, err = e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), ID: old.ID(), Title: "Again"})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, "id: the task ID belonged to a task that was deleted and purged, and is never used again")
	replay, err := e.svc.CreateTask(t.Context(), e.actor, createCmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Outcome, qt.Equals, application.OutcomeAlreadyApplied)
	c.Assert(replay.Task(), qt.Equals, domain.Task{})
	c.Assert(replay.Refetch, qt.DeepEquals, []application.Ref{{Kind: "task", ID: old.ID().String()}})
	c.Assert(e.store.snapshot().purged, qt.HasLen, 1, qt.Commentf("nothing brought the task back"))

	e.clock.advance(day)
	c.Assert(e.purge(), qt.Equals, application.Purged{Tasks: 1, Commits: 1}, qt.Commentf("the next pass purges the later deletion"))
}

// TestPurgeDeletedInBatches: a pass purges PurgeBatch tasks per
// transaction, the earliest deletion first, so 257 deleted tasks take two
// commits, each with its own sequence, change records and audit record.
// TestDefaultRetentionIsThirtyDays: the default window is 30 days.
func TestDefaultRetentionIsThirtyDays(t *testing.T) {
	t.Parallel()
	qt.Assert(t, application.DefaultRetention(), qt.Equals, 30*24*time.Hour)
}

func TestPurgeDeletedInBatches(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	n := application.PurgeBatch + 1
	var order []string
	for range n {
		order = append(order, e.deleteTask(e.create("Bulk").Task()).ID().String())
	}
	e.clock.advance(day)
	before := e.store.snapshot()
	c.Assert(e.purge(), qt.Equals, application.Purged{Tasks: n, Commits: 2})

	after := e.store.snapshot()
	c.Assert(after.tasks, qt.HasLen, 0)
	c.Assert(after.purged, qt.HasLen, n)
	c.Assert(after.seq[e.ws], qt.Equals, before.seq[e.ws]+2)
	var purged []string
	for _, r := range after.changes[len(before.changes):] {
		purged = append(purged, r.ID)
	}
	c.Assert(purged, qt.DeepEquals, order, qt.Commentf("by deletion time"))
	audits := after.audits[len(before.audits):]
	c.Assert(audits, qt.HasLen, 2)
	c.Assert([]int{len(audits[0].Affected), len(audits[1].Affected)}, qt.DeepEquals, []int{application.PurgeBatch, 1})
}

// TestPurgeDeletedTiesByID: tasks deleted at the same instant are purged
// in ID order.
func TestPurgeDeletedTiesByID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	first, second := e.create("A").Task(), e.create("B").Task()
	e.clock.hold(true)
	ids := []string{e.deleteTask(first).ID().String(), e.deleteTask(second).ID().String()}
	e.clock.hold(false)
	slices.SortFunc(ids, cmp.Compare)
	e.clock.advance(day)
	before := e.store.snapshot()
	c.Assert(e.purge(), qt.Equals, application.Purged{Tasks: 2, Commits: 1})
	var got []string
	for _, r := range e.store.snapshot().changes[len(before.changes):] {
		got = append(got, r.ID)
	}
	c.Assert(got, qt.DeepEquals, ids)
}

// TestPurgeDeletedCoversEveryWorkspace: the pass runs over each workspace
// of the owner, and only those.
func TestPurgeDeletedCoversEveryWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.deleteTask(e.create("Home").Task())
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	e.ws = other
	e.deleteTask(e.create("Other").Task())
	stranger := e.workspace()
	e.store.addMember(stranger, e.principal())
	e.clock.advance(day)
	c.Assert(e.purge(), qt.Equals, application.Purged{Tasks: 2, Commits: 2})
}

// TestPurgeDeletedRefuses: a window that is not positive is refused
// before anything is read, and a failure of the store ends the pass with
// nothing written.
func TestPurgeDeletedRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.deleteTask(e.create("Gone").Task())
	e.clock.advance(day)
	for _, keep := range []time.Duration{0, -day} {
		_, err := e.svc.PurgeDeleted(t.Context(), e.actor.Principal, keep)
		c.Assert(err, qt.ErrorMatches, "the retention window of deleted tasks is "+keep.String()+"; it must be positive")
	}
	before := e.store.snapshot()
	broken := errors.New("disk I/O error")
	e.store.fail = broken
	r, err := e.svc.PurgeDeleted(t.Context(), e.actor.Principal, day)
	c.Assert(err, qt.ErrorIs, broken)
	c.Assert(r, qt.Equals, application.Purged{})
	c.Assert(e.store.snapshot().tasks, qt.HasLen, len(before.tasks))
}
