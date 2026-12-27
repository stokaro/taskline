package main_test

import (
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestLocalReviewJourney starts a real core and an MCP bridge, then
// restores the workspace and follows the original task and change IDs.
func TestLocalReviewJourney(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	core := w.core()
	group := decode[ipc.MutationResult](c, w.ok("group", "add", "Planning", "--json")).Group
	contact := decode[ipc.MutationResult](c, w.ok("contact", "add", "Casey", "--email", "casey@example.test", "--json")).Contact
	task := decode[ipc.MutationResult](c, w.ok("task", "add", "Review the plan", "--group", group.ID, "--collection-guide", "--json")).Task
	id := task.ID
	w.ok("task", "contact", "add", id, contact.ID, "--role", "collaborator")
	w.ok("task", "link", "add", id, "https://example.test/plan", "--kind", "external_url")
	w.ok("review", "set", id, "--at", "2031-02-01T10:00:00Z", "--alert")
	w.ok("task", "snooze", id, "--for", "30m")
	w.ok("context", "park", "--task", id, "Next step is to confirm shipping.")
	w.ok("context", "resume", "--task", id)
	w.ok("mcp", "register", "reviewer")
	br := w.bridge("reviewer", "2025-11-25")
	sequence := w.holdDecision(br, id)
	metrics := decode[ipc.ListSourcesResult](c, w.ok("source", "list", "--metrics")).Metrics
	c.Assert(metrics, qt.IsNotNil)
	c.Assert(metrics.Suppressed, qt.Equals, int64(1))
	c.Assert(metrics.ChangesSeen, qt.Equals, int64(0))
	w.ok("mcp", "register", "usage", "--admin")
	admin := w.bridge("usage", "2025-11-25")
	var totals ipc.SourceMetricsResult
	admin.ok(c, mcp.ToolSourcesMetrics, map[string]any{}, &totals)
	c.Assert(totals, qt.DeepEquals, *metrics)
	c.Assert(admin.close(c), qt.Equals, 0)
	backup := filepath.Join(t.TempDir(), "before.sqlite")
	w.ok("store", "backup", backup)
	var got ipc.Task
	br.ok(c, mcp.ToolTasksGet, map[string]any{"id": id}, &got)
	var done ipc.MutationResult
	br.ok(c, mcp.ToolTasksComplete, map[string]any{"id": id, "expected_revision": got.Revision}, &done)
	c.Assert(done.Task.Status, qt.Equals, ipc.Status("completed"))
	c.Assert(br.close(c), qt.Equals, 0)
	c.Assert(core.p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(core.wait(), qt.IsNil)
	w.ok("store", "restore", backup, "--json")
	w.core()
	restored := decode[ipc.TaskDetail](c, w.ok("task", "show", id, "--json"))
	c.Assert(restored.ID, qt.Equals, id)
	c.Assert(restored.Status, qt.Equals, ipc.Status("open"))
	c.Assert(restored.GroupID, qt.Equals, group.ID)
	c.Assert(restored.Links, qt.HasLen, 1)
	c.Assert(restored.Contacts, qt.HasLen, 1)
	c.Assert(restored.ResumeNote, qt.Equals, "Next step is to confirm shipping.")
	c.Assert(restored.CollectionGuide, qt.IsTrue)
	w.ok("context", "feedback", "--task", id, sequence, "--action", "restore")
	pending := decode[ipc.ContextChangesResult](c, w.ok("context", "changes", "--task", id))
	c.Assert(pending.Changes, qt.HasLen, 1)
	c.Assert(pending.Changes[0].Feedback, qt.Equals, "restore")
	w.ok("context", "mark-seen", "--task", id, sequence)
	c.Assert(decode[ipc.ContextChangesResult](c, w.ok("context", "changes", "--task", id)).Changes, qt.HasLen, 0)
}

func (w *world) holdDecision(br *bridgeProc, id string) string {
	c := w.c
	c.Helper()
	var result ipc.MutationResult
	br.ok(c, mcp.ToolContextItemsRecord, map[string]any{
		"task_id": id, "statement": map[string]string{"kind": "decision", "state": "current", "text": "Use rail freight."},
	}, &result)
	page := decode[ipc.ContextChangesResult](c, w.ok("context", "changes", "--task", id))
	c.Assert(page.Changes, qt.HasLen, 1)
	change := page.Changes[0].ID
	br.ok(c, mcp.ToolContextFeedback, map[string]any{
		"task_id": id, "change_ids": []int64{change}, "action": "suppress", "reason": "Already discussed",
	}, &result)
	var held ipc.ContextChangesResult
	br.ok(c, mcp.ToolContextChanges, map[string]any{"task_id": id, "held": true}, &held)
	c.Assert(held.Changes, qt.HasLen, 1)
	c.Assert(held.Changes[0].FeedbackReason, qt.Equals, "Already discussed")
	return strconv.FormatInt(change, 10)
}
