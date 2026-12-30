package mcp_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

const exampleSourceResource = "repo:example/project"

func TestSourceScheduleToolRequiresAdminScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	args := map[string]any{
		"connection_id": wsID, "resource": exampleSourceResource, "expected_revision": 0,
		"schedule":   map[string]any{"kind": "interval", "every_seconds": 3600, "adaptive_min_seconds": 600, "adaptive_max_seconds": 7200},
		"capability": "delta", "enabled": true,
	}

	writer := start(c, newCore(c, readWrite))
	tools, err := writer.cs.ListTools(bounded(c), nil)
	c.Assert(err, qt.IsNil)
	for _, tool := range tools.Tools {
		c.Assert(tool.Name, qt.Not(qt.Equals), mcp.ToolSourcesSetSchedule)
	}

	core := newCore(c, []string{ipc.MethodHello, ipc.MethodSourcesSetSchedule})
	core.set(func(f *fakeCore) { f.answer = appliedSourceMutation })
	admin := start(c, core)
	out := ok[mutation](c, admin, mcp.ToolSourcesSetSchedule, args)
	c.Assert(out.IdempotencyKey, qt.Not(qt.Equals), "")
	c.Assert(lastCall(c, core), qt.DeepEquals, call{
		Method: ipc.MethodSourcesSetSchedule,
		Params: map[string]any{
			"workspace_id": wsID, "idempotency_key": out.IdempotencyKey,
			"connection_id": wsID, "resource": exampleSourceResource, "expected_revision": float64(0),
			"schedule": map[string]any{
				"kind": "interval", "every_seconds": float64(3600), "adaptive_min_seconds": float64(600), "adaptive_max_seconds": float64(7200),
			},
			"capability": "delta", "enabled": true,
		},
	})
}

func TestProposalToolKeepsTheReviewedRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	core.set(func(f *fakeCore) { f.answer = appliedSourceMutation })
	b := start(c, core)
	out := ok[mutation](c, b, mcp.ToolProposalsAccept, map[string]any{"id": wsID, "expected_revision": 3})
	c.Assert(lastCall(c, core), qt.DeepEquals, call{
		Method: ipc.MethodProposalsAccept,
		Params: map[string]any{"workspace_id": wsID, "idempotency_key": out.IdempotencyKey, "id": wsID, "expected_revision": float64(3)},
	})
}

func TestAttachProposalToolChecksBothReviewedRevisions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	core.set(func(f *fakeCore) { f.answer = appliedSourceMutation })
	b := start(c, core)
	out := ok[mutation](c, b, mcp.ToolProposalsAttach, map[string]any{
		"id": wsID, "expected_revision": 3, "task_id": wsID, "expected_task_revision": 7,
	})
	c.Assert(lastCall(c, core), qt.DeepEquals, call{
		Method: ipc.MethodProposalsAttach,
		Params: map[string]any{
			"workspace_id": wsID, "idempotency_key": out.IdempotencyKey, "id": wsID, "expected_revision": float64(3),
			"task_id": wsID, "expected_task_revision": float64(7),
		},
	})
}

func appliedSourceMutation(_ context.Context, method string, _ map[string]any) (any, error) {
	return ipc.MutationResult{Outcome: "applied", Command: method, CommitSeq: 1, Affected: []ipc.Affected{}}, nil
}

func TestAdminRechecksSavedEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, []string{ipc.MethodHello, ipc.MethodSourcesRefresh, ipc.MethodSourcesSetSchedule})
	core.set(func(f *fakeCore) { f.answer = appliedSourceMutation })
	admin := start(c, core)
	args := map[string]any{"connection_id": wsID, "resource": exampleSourceResource, "reevaluate": "rule_changed"}
	out := ok[mutation](c, admin, mcp.ToolSourcesRefresh, args)
	c.Assert(lastCall(c, core), qt.DeepEquals, call{
		Method: ipc.MethodSourcesRefresh,
		Params: map[string]any{
			"workspace_id": wsID, "idempotency_key": out.IdempotencyKey,
			"connection_id": wsID, "resource": exampleSourceResource, "reevaluate": "rule_changed",
		},
	})
}

func TestSourceRecheckAndGatherHaveSeparatePermissions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, []string{ipc.MethodHello, ipc.MethodSourcesRefresh, ipc.MethodSourcesSetSchedule})
	core.set(func(f *fakeCore) { f.answer = appliedSourceMutation })
	admin := start(c, core)
	writer := start(c, newCore(c, readWrite))
	args := map[string]any{"connection_id": wsID, "resource": exampleSourceResource}
	failed(c, admin, mcp.ToolSourcesRefresh, args)
	args["reevaluate"] = "review"
	failed(c, writer, mcp.ToolSourcesRefresh, args)
	ok[mutation](c, admin, mcp.ToolSourcesRefresh, args)
	args["gather_task_id"] = wsID
	failed(c, admin, mcp.ToolSourcesRefresh, args)
}
