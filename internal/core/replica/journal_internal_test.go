package replica

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

func offlineCommand(key, phase string) proposal {
	return proposal{
		Key: key, Phase: phase, Command: remote.Command{
			Method: ipc.MethodTasksUpdate,
			Params: jsontext.Value(`{"id":"task","idempotency_key":"` + key + `","workspace_id":"home","title":"draft"}`),
		},
		Base: jsontext.Value(`{"id":"task","revision":2,"title":"base","details":"x"}`),
	}
}

func TestJournalBoundAndValidation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	state := journal{
		Workspace: "home", Store: "store", Origin: "https://tasks.example.org",
		Server: "server", Epoch: 1, Cursor: "feed", Snapshot: "snapshot-1",
	}
	for i := range maxQueue {
		state.Queue = append(state.Queue, offlineCommand(fmt.Sprintf("cmd-%d", i), pending))
	}
	c.Assert(validQueue(state), qt.IsTrue)
	state.Queue = append(state.Queue, offlineCommand("extra", pending))
	c.Assert(validQueue(state), qt.IsFalse)
	state.Queue = []proposal{offlineCommand("same", pending), offlineCommand("same", accepted)}
	c.Assert(validQueue(state), qt.IsFalse)
	state.Queue = state.Queue[:1]
	q := &state.Queue[0]
	for _, phase := range []string{pending, accepted, sent, conflict} {
		q.Phase = phase
		c.Assert(validQueue(state), qt.IsTrue)
		c.Assert(needsSnapshot(state.Queue), qt.Equals, phase == sent || phase == accepted)
	}
	q.Phase = "other"
	c.Assert(validQueue(state), qt.IsFalse)
	q.Phase = pending
	state.Workspace = "other"
	c.Assert(validQueue(state), qt.IsFalse)
	state.Workspace = "home"
	q.Key = "different"
	c.Assert(validQueue(state), qt.IsFalse)
	q.Key = "same"
	q.Command.Method = ipc.MethodStoreBackup
	c.Assert(validQueue(state), qt.IsFalse)
	q.Command.Method = ipc.MethodTasksCreate
	q.Command.Params = jsontext.Value("{")
	c.Assert(validQueue(state), qt.IsFalse)
}

func TestJournalBindingAndRevocation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	good := journal{
		Workspace: "home", Store: "store", Origin: "https://tasks.example.org",
		Server: "server", Epoch: 1, Cursor: "feed", Snapshot: "snapshot-1",
	}
	e := &Engine{cfg: Config{Dir: privateDeviceDir(c)}}
	origin, err := Origin(e.cfg.Dir)
	c.Assert(err, qt.IsNil)
	c.Assert(origin, qt.Equals, "")
	c.Assert(e.save(good), qt.IsNil)
	origin, err = Origin(e.cfg.Dir)
	c.Assert(err, qt.IsNil)
	c.Assert(origin, qt.Equals, good.Origin)
	for _, change := range []func(*journal){
		func(j *journal) { j.Server = "" }, func(j *journal) { j.Origin = "" }, func(j *journal) { j.Store = "" },
		func(j *journal) { j.Workspace = "" }, func(j *journal) { j.Cursor = "" }, func(j *journal) { j.Epoch = 0 },
		func(j *journal) { j.Seq = -1 }, func(j *journal) { j.Snapshot = "snapshot-x/file" }, func(j *journal) { j.Snapshot = "file" },
		func(j *journal) { j.Queue = []proposal{offlineCommand("queued", "")} },
	} {
		next := good
		change(&next)
		c.Assert(e.save(next), qt.IsNil)
		_, err = Origin(e.cfg.Dir)
		c.Assert(err, qt.IsNotNil)
	}
	good.Stop = denied
	good.Snapshot = ""
	c.Assert(e.save(good), qt.IsNil)
	c.Assert(e.status().State, qt.Equals, denied)
	_, err = read(e.cfg.Dir)
	c.Assert(err, qt.IsNil)
	e.failed = true
	c.Assert(e.save(good), qt.IsNotNil)
}

func TestConflictFencesAndGuards(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	q := offlineCommand("op", conflict)
	current := jsontext.Value(`{"id":"task","revision":3,"title":"base","details":"new"}`)
	_, rev, clean := rebase(q, current)
	c.Assert(rev, qt.Equals, int64(3))
	c.Assert(clean, qt.IsTrue)
	_, err := replacement(q, current, 2)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	next, err := replacement(q, current, 3)
	c.Assert(err, qt.IsNil)
	c.Assert(next.Supersedes, qt.Equals, q.Key)
	c.Assert(next.Key, qt.Not(qt.Equals), q.Key)
	c.Assert(next.Phase, qt.Equals, pending)
	c.Assert(string(decode(next.Command.Params)["expected_revision"]), qt.Equals, "3")
	_, _, clean = rebase(q, jsontext.Value(`{"id":"task","revision":3,"title":"changed"}`))
	c.Assert(clean, qt.IsFalse)
	for _, now := range []string{
		`{}`, `{"id":"task","revision":0}`, `{"id":"task","revision":3,"group_id":"moved"}`,
		`{"id":"task","revision":3,"deleted_at":"2026-01-03T00:00:00Z"}`, `{"id":"other","revision":3}`,
	} {
		c.Assert(conflictOf(proposal{Base: q.Base, Command: q.Command, Current: jsontext.Value(now)}).Reapply, qt.IsFalse)
	}
	c.Assert(dependsOnConflict([]proposal{q}, next), qt.IsTrue)
	next.Command.Params = jsontext.Value(`{"workspace_id":"home","id":"independent"}`)
	c.Assert(dependsOnConflict([]proposal{q}, next), qt.IsFalse)
	q.Dependent = true
	q.Current = current
	c.Assert(conflictOf(q).Reapply, qt.IsFalse)
}

func TestReplayRemembersOnlyAcknowledgedGuard(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	q := offlineCommand("id", accepted)
	q.Command.Method = ipc.MethodTasksAddLink
	original := q.Command
	c.Assert(q.guard(), qt.IsNil)
	c.Assert(q.Inferred, qt.Equals, int64(2))
	c.Assert(q.repeated(original), qt.IsTrue)
	c.Assert(q.guard(), qt.IsNil)
	original.Method = ipc.MethodTasksRemoveLink
	c.Assert(q.repeated(original), qt.IsFalse)
	state := journal{Queue: []proposal{q, {Key: "other", Phase: accepted}, {Key: "waiting", Phase: sent, Inferred: 5}}}
	state.rememberGuards()
	c.Assert(state.Inferred, qt.DeepEquals, map[string]int64{"id": 2})
	q.Command.Method = ipc.MethodTasksSnooze
	q.Command.Params = jsontext.Value("{}")
	q.Base = nil
	c.Assert(q.guard(), qt.ErrorIs, application.ErrNotFound)
	q.Base = jsontext.Value(`{"id":"task","revision":3,"reminders":[{"id":"first","revision":1}]}`)
	c.Assert(q.guard(), qt.IsNil)
	plan := decode(q.Command.Params)["expected_plan"]
	c.Assert(len(plan) > 0, qt.IsTrue)
	q.Base = nil
	c.Assert(q.guard(), qt.IsNil)
	c.Assert(decode(q.Command.Params)["expected_plan"], qt.DeepEquals, plan)
}

func TestUnknownReceiptAndRetryableFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	first, second := offlineCommand("a", sent), offlineCommand("b", pending)
	e := &Engine{cfg: Config{Dir: privateDeviceDir(c)}, view: &projection{}, state: journal{Queue: []proposal{first, second}}}
	c.Assert(e.status().Pending, qt.Equals, 2)
	c.Assert(e.record(first, io.EOF), qt.ErrorIs, io.EOF)
	call := &local.CallError{Err: ipc.Error{Data: &ipc.ErrorData{Retryable: true, Code: ipc.CodeRevisionConflict}}}
	c.Assert(e.record(first, call), qt.ErrorIs, call)
	c.Assert(e.state.Queue[0].Phase, qt.Equals, sent)
	c.Assert(e.record(first, nil), qt.IsNil)
	c.Assert(e.status().Pending, qt.Equals, 1)
	q, err := e.next()
	c.Assert(err, qt.IsNil)
	c.Assert(q.Key, qt.Equals, second.Key)
	call.Err.Data.Retryable = false
	c.Assert(e.record(second, call), qt.IsNil)
	c.Assert(e.status().Conflicts, qt.Equals, 1)
	c.Assert(e.status().First, qt.IsNil)
	e.state.Refresh = false
	c.Assert(e.status().First.Key, qt.Equals, second.Key)
	c.Assert(e.status().State, qt.Equals, "conflict")
	c.Assert(e.replace(offlineCommand("missing", accepted)), qt.IsNotNil)
	q, err = e.next()
	c.Assert(err, qt.IsNil)
	c.Assert(q.Key, qt.Equals, "")
	_, handled, err := e.retry(t.Context(), &second)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(handled, qt.IsTrue)
}

func TestCreateKeysAreStableAfterNormalization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const key = "00000000-0000-4000-8000-000000000022"
	for method, field := range map[string]string{
		ipc.MethodTasksCreate: "id", ipc.MethodProposalsAccept: "task_id",
		ipc.MethodRemindersCreate: "reminder_id", ipc.MethodTasksAddContact: "id",
	} {
		cmd := remote.Command{Method: method, Params: jsontext.Value(`{"idempotency_key":"` + key + `"}`)}
		stable, id, err := normalize(cmd)
		c.Assert(err, qt.IsNil)
		c.Assert(id, qt.Equals, key)
		var value string
		c.Assert(json.Unmarshal(decode(stable.Params)[field], &value), qt.IsNil)
		c.Assert(value, qt.Equals, key)
		retry, _, err := normalize(stable)
		c.Assert(err, qt.IsNil)
		c.Assert(retry, qt.DeepEquals, stable)
	}
	for _, payload := range []string{"{", "{}", `{"idempotency_key":""}`} {
		_, _, err := normalize(remote.Command{Params: jsontext.Value(payload)})
		c.Assert(err, qt.IsNotNil)
	}
}

func TestFullJournalReservesRoomToRecordResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(fitsJournal(60<<20, 3, 4), qt.IsTrue)
	c.Assert(fitsJournal((60<<20)+1, 3, 4), qt.IsFalse)
	for _, n := range []int{2, 3} {
		c.Assert(fitsJournal(64<<20, 3, n), qt.IsTrue)
		c.Assert(fitsJournal((64<<20)+1, 3, n), qt.IsFalse)
	}
}

func TestAmbiguousReplyKeepsTheOriginalRequest(t *testing.T) {
	c := qt.New(t)
	q := offlineCommand("op", pending)
	e := &Engine{cfg: Config{Dir: privateDeviceDir(c)}, state: journal{Queue: []proposal{q}}}
	c.Assert(e.preflight(t.Context(), remote.Hello{}, &q), qt.IsNil)
	c.Assert(q.Phase, qt.Equals, sent)
	c.Assert(e.state.Refresh, qt.IsFalse)
	c.Assert(e.state.Queue[0].Phase, qt.Equals, sent)
	reply := new(local.CallError)
	c.Assert(e.record(q, reply), qt.ErrorIs, reply)
	c.Assert(e.state.Queue[0], qt.DeepEquals, q)
	c.Assert(e.state.Refresh, qt.IsFalse)
	// The next send must not rebind the request to newer context.
	e.failed = true
	c.Assert(e.preflight(t.Context(), remote.Hello{}, &q), qt.IsNil)
	c.Assert(e.state.Queue[0], qt.DeepEquals, q)
}
