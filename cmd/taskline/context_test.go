package main_test

import (
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// seenCard is what a context card says, as every surface shows it.
type seenCard struct {
	Kind      ipc.ContextKind
	ID        string
	Revision  int64
	Note      string
	NoteAt    time.Time
	Current   bool
	ResumedAt time.Time
	Next      []string
	Recent    []string
}

func seen(r ipc.GetContextResult) *seenCard {
	if r.Card == nil {
		return nil
	}
	c := r.Card
	out := &seenCard{
		Kind: c.Kind, ID: c.ID, Revision: c.Revision, Note: c.ResumeNote, NoteAt: c.ResumeUpdatedAt, Current: c.Current,
		ResumedAt: c.ResumedAt, Next: []string{}, Recent: []string{},
	}
	for i := range c.NextTasks {
		out.Next = append(out.Next, c.NextTasks[i].ID)
	}
	for i := range c.Recent {
		a := &c.Recent[i]
		out.Recent = append(out.Recent, a.Command+" "+string(a.ClientKind)+" "+a.ClientName+" "+a.Target.ID)
	}
	return out
}

// seenBy is the card an MCP client registered as client sees: the owner's
// card r without the client names of the commands it did not run.
func seenBy(r ipc.GetContextResult, client string) *seenCard {
	if r.Card != nil {
		card := *r.Card
		card.Recent = slices.Clone(card.Recent)
		for i := range card.Recent {
			if a := &card.Recent[i]; a.ClientKind != "mcp_client" || a.ClientName != client {
				a.ClientName = ""
			}
		}
		r.Card = &card
	}
	return seen(r)
}

// TestContextThroughEverySurface parks, resumes and reads context cards
// through the protocol, the command line and the MCP bridge against the
// real core: each surface sees the changes of the others, all three show
// the same card, except that the bridge's client sees the name only of
// its own commands, and deleting the current task clears the context for
// all of them.
func TestContextThroughEverySurface(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	w.core()
	w.ok("mcp", "register", "codex-work")

	add := func(title string) string {
		return decode[ipc.MutationResult](c, w.ok("task", "add", "--json", title)).Task.ID
	}
	report := add("Draft the report")
	bank := add("Call the bank")
	offsite := decode[ipc.MutationResult](c, w.ok("group", "add", "--json", "Offsite")).Group.ID

	cl := w.connectCore()
	ws := cl.Hello().Workspaces[0].ID
	br := w.bridge("codex-work", "2026-07-28")
	// read returns the card that all three surfaces show for the target,
	// or for the current context when both IDs are empty.
	read := func(task, group string) *seenCard {
		c.Helper()
		var viaIPC ipc.GetContextResult
		c.Assert(cl.Call(c.Context(), ipc.MethodContextGet, ipc.GetContextParams{WorkspaceID: ws, TaskID: task, GroupID: group},
			&viaIPC), qt.IsNil)
		args, mcpArgs := []string{"context", "get", "--json"}, map[string]any{}
		if task != "" {
			args, mcpArgs["task_id"] = append(args, "--task", task), task
		}
		if group != "" {
			args, mcpArgs["group_id"] = append(args, "--group", group), group
		}
		viaCLI := decode[ipc.GetContextResult](c, w.ok(args...))
		var viaMCP ipc.GetContextResult
		br.ok(c, mcp.ToolContextGet, mcpArgs, &viaMCP)
		got := seen(viaIPC)
		c.Assert(seen(viaCLI), qt.DeepEquals, got, qt.Commentf("the command line differs from the protocol"))
		c.Assert(seen(viaMCP), qt.DeepEquals, seenBy(viaIPC, "codex-work"), qt.Commentf("the bridge differs from the protocol"))
		return got
	}

	c.Assert(read("", ""), qt.IsNil, qt.Commentf("no current context yet"))

	parked := decode[ipc.MutationResult](c, w.ok("context", "park", "--json", "--task", report, "--revision", "1",
		"Stopped at the totals"))
	c.Assert([]any{parked.Task.Revision, parked.Task.ResumeNote}, qt.DeepEquals, []any{int64(2), "Stopped at the totals"})
	card := read(report, "")
	c.Assert([]any{card.Kind, card.Revision, card.Note, card.Current, card.Next}, qt.DeepEquals,
		[]any{ipc.ContextKind("task"), int64(2), "Stopped at the totals", false, []string{bank}})
	c.Assert(card.Recent[0], qt.Equals, "context.park local taskline-cli "+report)

	var byAgent ipc.MutationResult
	br.ok(c, mcp.ToolContextPark, map[string]any{
		"task_id": report, "expected_revision": 2, "resume_note": "Totals done.\nNext: the March column",
	}, &byAgent)
	c.Assert(byAgent.Task.Revision, qt.Equals, int64(3))
	card = read(report, "")
	c.Assert(card.Note, qt.Equals, "Totals done.\nNext: the March column")
	c.Assert(card.Recent[0], qt.Equals, "context.park mcp_client codex-work "+report)

	// A stale revision is refused on every surface, and the note stays.
	var stale toolError
	c.Assert(br.call(c, mcp.ToolContextPark, map[string]any{"task_id": report, "expected_revision": 2, "resume_note": "Old"}, &stale),
		qt.IsFalse)
	c.Assert(stale.Error.Code, qt.Equals, ipc.CodeRevisionConflict)
	_, errOut, code := w.run("context", "park", "--task", report, "--revision", "2", "Old")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "(revision_conflict)")
	c.Assert(read(report, "").Note, qt.Equals, "Totals done.\nNext: the March column")

	var resumed ipc.MutationResult
	br.ok(c, mcp.ToolContextResume, map[string]any{"task_id": report}, &resumed)
	c.Assert(resumed.Affected[1].Kind, qt.Equals, "current_context")
	current := read("", "")
	c.Assert([]any{current.ID, current.Current, current.Revision}, qt.DeepEquals, []any{report, true, int64(3)},
		qt.Commentf("resuming changes nothing in the task"))

	w.ok("context", "park", "--group", offsite, "--revision", "1", "Pick the venue")
	w.ok("context", "resume", "--group", offsite)
	current = read("", "")
	c.Assert([]any{current.Kind, current.ID, current.Note, current.Current}, qt.DeepEquals,
		[]any{ipc.ContextKind("group"), offsite, "Pick the venue", true})
	c.Assert(read(report, "").Current, qt.IsFalse)

	var back ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodContextResume, ipc.ResumeContextParams{
		WorkspaceID: ws, IdempotencyKey: "dddddddd-0000-4000-8000-000000000001", TaskID: report,
	}, &back), qt.IsNil)
	w.ok("task", "delete", "--revision", "3", report)
	c.Assert(read("", ""), qt.IsNil, qt.Commentf("deleting the current task clears the context"))
	c.Assert(read(report, "").Revision, qt.Equals, int64(4), qt.Commentf("a deleted task still has a card"))
	c.Assert(br.close(c), qt.Equals, 0, qt.Commentf("%s", br.stderr.String()))
}
