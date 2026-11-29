package cli_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestLifecycleTranscript runs the lifecycle commands through the protocol
// against the fake core and compares what a user sees, output and errors,
// with testdata/lifecycle.golden. Run it with -update after a deliberate
// change of the output.
func TestLifecycleTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	ids := seed(c, f, 3)
	a, b, d := ids[0], ids[1], ids[2]
	const retried = "7a1c0000-4444-4222-8333-444455556666"

	script := [][]string{
		{"task", "cancel", a},
		{"task", "cancel", a},
		{"task", "reopen", "--to", "in_progress", a},
		{"task", "status", "waiting", a},
		{"task", "status", "completed", a},
		{"task", "complete", "--idempotency-key", retried, b},
		{"task", "complete", "--idempotency-key", retried, "--revision", "1", b},
		{"task", "cancel", b},
		{"task", "archive", b},
		{"task", "list"},
		{"task", "list", "--archived"},
		{"task", "delete", d},
		{"task", "complete", d},
		{"task", "list", "--deleted"},
		{"task", "restore", "--json", d},
		{"task", "unarchive", "--revision", "4", b},
		{"task", "list", "--status", "completed", "--status", "waiting"},
		{"task", "list", "--status", "open,in_progress"},
		{"task", "list", "--archived", "--deleted"},
		{"task", "reopen", "--revision", "1", b},
		{"task", "reopen", "--to", "completed", b},
		{"task", "status", a},
	}
	// The fake core's IDs and times are fixed, so the transcript is too.
	matchGolden(c, "lifecycle.golden", h.transcript(script))
}

// TestLifecycleCommandsSendTheirRequests checks what each command sends:
// the method, the looked-up or given revision, the key and the status.
func TestLifecycleCommandsSendTheirRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]

	h.lookedUp(1, "task", "status", "in_progress", id)
	h.ok("task", "cancel", "--revision", "2", id)
	given := "7a1c0000-3333-4222-8333-444455556666"
	h.lookedUp(3, "task", "reopen", "--to", "waiting", "--idempotency-key", given, id)
	h.lookedUp(4, "task", "archive", id)
	h.lookedUp(5, "task", "delete", id)
	h.lookedUp(6, "task", "restore", id)
	h.lookedUp(7, "task", "unarchive", id)
	c.Assert(f.gets, qt.HasLen, 6, qt.Commentf("every command without --revision looks it up"))

	want := []struct {
		tr  domain.Transition
		rev domain.Revision
	}{
		{domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusInProgress}, 1},
		{domain.Transition{Action: domain.ActionCancel}, 2},
		{domain.Transition{Action: domain.ActionReopen, Status: domain.StatusWaiting}, 3},
		{domain.Transition{Action: domain.ActionArchive}, 4},
		{domain.Transition{Action: domain.ActionDelete}, 5},
		{domain.Transition{Action: domain.ActionRestore}, 6},
		{domain.Transition{Action: domain.ActionUnarchive}, 7},
	}
	c.Assert(f.changes, qt.HasLen, len(want))
	for i, w := range want {
		got := f.changes[i]
		c.Assert(got.Transition, qt.Equals, w.tr, qt.Commentf("command %d", i))
		c.Assert(got.ExpectedRevision, qt.Equals, w.rev, qt.Commentf("command %d", i))
		c.Assert(got.Workspace.String(), qt.Equals, wsID)
		c.Assert(got.ID.String(), qt.Equals, id)
	}
	c.Assert(f.changes[2].Key.String(), qt.Equals, given)
	c.Assert(f.changes[0].Key.String(), qt.Equals, key(c, 1))

	// A list sends its scope and statuses.
	h.ok("task", "list", "--deleted", "--status", "open,waiting", "--status", "completed")
	last := f.lists[len(f.lists)-1]
	c.Assert(last.Visibility, qt.Equals, domain.VisibilityDeleted)
	c.Assert(last.Statuses, qt.DeepEquals, []domain.Status{domain.StatusOpen, domain.StatusWaiting, domain.StatusCompleted})
	h.ok("task", "list", "--archived")
	c.Assert(f.lists[len(f.lists)-1].Visibility, qt.Equals, domain.VisibilityArchived)
	h.ok("task", "list")
	c.Assert(f.lists[len(f.lists)-1].Visibility, qt.Equals, domain.Visibility(""))

	help := h.ok("task", "--help")
	for _, sub := range []string{"cancel", "reopen", "status", "archive", "unarchive", "delete", "restore"} {
		c.Assert(help, qt.Contains, "  "+sub+" ")
	}
	reopenHelp := h.ok("task", "reopen", "--help")
	c.Assert(reopenHelp, qt.Contains, "Without --revision the command reopens the task in its current state, "+
		"whatever changed since you last saw it, and says on standard error which revision it looked up; "+
		"scripts and agents should pass --revision.")
	c.Assert(h.ok("task", "complete", "--help"), qt.Contains, "scripts and agents should pass --revision")
}

// TestChangesWithoutARevisionActOnTheCurrentState replays a stale view:
// the user saw a task completed at revision 2, then an agent reopened it.
// A change typed without --revision acts on the current state, and its
// output says it looked the revision up; with the revision the user saw
// it conflicts. A --revision below 1 is refused before anything is sent.
func TestChangesWithoutARevisionActOnTheCurrentState(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]

	c.Assert(h.lookedUp(1, "task", "complete", id), qt.Equals, id+" completed, revision 1 (looked up) -> 2 (applied)\n")
	c.Assert(h.ok("task", "reopen", "--to", "in_progress", "--revision", "2", id), qt.Equals,
		id+" in_progress, revision 2 -> 3 (applied)\n", qt.Commentf("a given revision is not marked"))
	c.Assert(h.fails("task", "cancel", "--revision", "2", id), qt.Equals,
		"taskline: tasks.cancel: expected revision 2, but the task is at revision 3 (revision_conflict)\n")
	c.Assert(h.lookedUp(3, "task", "cancel", id), qt.Equals, id+" canceled, revision 3 (looked up) -> 4 (applied)\n")
	c.Assert(f.changes[len(f.changes)-1].ExpectedRevision, qt.Equals, domain.Revision(3))

	// With --json standard output stays the protocol's result; only
	// standard error says that the revision was looked up.
	res := decode[ipc.MutationResult](c, h.lookedUp(4, "task", "reopen", "--json", id))
	c.Assert(res.Task.Revision, qt.Equals, int64(5))

	sent, looked := len(f.changes), len(f.gets)
	for _, rev := range []string{"0", "-1"} {
		c.Assert(h.fails("task", "restore", "--revision", rev, id), qt.Equals, "taskline: --revision: the revision must be 1 or more\n")
		c.Assert(h.fails("task", "complete", "--revision", rev, id), qt.Equals, "taskline: --revision: the revision must be 1 or more\n")
	}
	c.Assert(f.changes, qt.HasLen, sent, qt.Commentf("a refused revision sends nothing"))
	c.Assert(f.completes, qt.HasLen, 1)
	c.Assert(f.gets, qt.HasLen, looked, qt.Commentf("and looks nothing up"))

	// A looked-up revision that cannot be reported is not sent.
	h.env.Stderr = brokenWriter{}
	_, _, code := h.run("task", "complete", id)
	c.Assert(code, qt.Equals, 1)
	c.Assert(f.completes, qt.HasLen, 1)
}

// TestReplayWithoutTheTaskNamesIt replays a change whose stored result was
// pruned: the output names the task and the revisions from the receipt.
func TestReplayWithoutTheTaskNamesIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]

	k := must(c, "7a1c0000-5555-4222-8333-444455556666", domain.ParseIdempotencyKey)
	cancel := domain.Transition{Action: domain.ActionCancel}
	f.results[k] = receipt{
		request: request{method: ipc.MethodTasksCancel, id: must(c, id, domain.ParseTaskID), rev: 1, tr: cancel},
		result: application.MutationResult{
			Outcome: application.OutcomeAlreadyApplied, CommandType: ipc.MethodTasksCancel,
			Affected: []application.Affected{{Kind: application.KindTask, ID: id, Revision: 2}},
		},
	}
	c.Assert(h.ok("task", "cancel", "--idempotency-key", k.String(), "--revision", "1", id), qt.Equals,
		id+", revision 1 -> 2 (already_applied)\n")
}

// TestARepeatedKeyNeedsTheRevisionOfItsAttempt repeats a cancel under its
// key. Without --revision the repeat looks up the revision the first
// attempt left, so it is another request: the core refuses the key, and
// the error says to pass the revision of the earlier attempt. With that
// revision the repeat replays.
func TestARepeatedKeyNeedsTheRevisionOfItsAttempt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]
	const k = "7a1c0000-6666-4222-8333-444455556666"
	const conflict = "tasks.cancel: the idempotency key was already used for a different request (idempotency_conflict)\n"

	c.Assert(h.lookedUp(1, "task", "cancel", "--idempotency-key", k, id), qt.Equals, id+" canceled, revision 1 (looked up) -> 2 (applied)\n")
	c.Assert(h.fails("task", "cancel", "--idempotency-key", k, id), qt.Equals, "taskline: revision 2 looked up\n"+
		"taskline: to repeat an earlier attempt with this key, pass the --revision and the flags it used: "+conflict)
	c.Assert(h.fails("task", "cancel", "--idempotency-key", k, "--revision", "2", id), qt.Equals, "taskline: "+conflict,
		qt.Commentf("a given revision needs no advice"))
	c.Assert(h.ok("task", "cancel", "--idempotency-key", k, "--revision", "1", id), qt.Equals,
		id+" canceled, revision 1 -> 2 (applied, replayed)\n")
	c.Assert(h.fails("task", "reopen", "--idempotency-key", k, "--revision", "1", id), qt.Equals,
		"taskline: tasks.reopen: the idempotency key was already used for a different request (idempotency_conflict)\n",
		qt.Commentf("the key names one command"))
}
