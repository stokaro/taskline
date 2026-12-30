package mcp_test

import (
	"context"
	"encoding/json/v2"
	"maps"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

const (
	otherID  = "9d3e5f70-1a2b-4c3d-8e4f-5a6b7c8d9e0f"
	givenKey = "5b6c7d8e-9f0a-4b1c-8d2e-3f4a5b6c7d8e"
)

// forwarded is a tool whose arguments become the params of one method.
type forwarded struct{ tool, method, args string }

func readTools() []forwarded {
	return []forwarded{
		{mcp.ToolSourcesList, ipc.MethodSourcesList, `{}`},
		{mcp.ToolSourcesRuns, ipc.MethodSourcesRuns, `{"connection_id":"ID","resource":"repo:example/project","limit":2}`},
		{mcp.ToolProposalsList, ipc.MethodProposalsList, `{"attention":"review","related_to":"ID","after_id":"ID","limit":2}`},
		{mcp.ToolContextItemsGet, ipc.MethodContextItemsGet, `{"id":"ID","revision":2}`},
		{mcp.ToolContextItemsList, ipc.MethodContextItemsList, `{"task_id":"ID","after_id":"ID","limit":2}`},
		{mcp.ToolContextItemsList, ipc.MethodContextItemsList, `{"evidence_id":"ID"}`},
		{mcp.ToolAttentionGet, ipc.MethodAttentionGet, `{"scope":"source","subject_id":"ID","revision":2}`},
		{mcp.ToolContextChanges, ipc.MethodContextChanges, `{"group_id":"ID","after":3,"limit":2}`},
		{mcp.ToolReviewsList, ipc.MethodReviewsList, `{"task_id":"ID","after_id":"ID","limit":2}`},
		{mcp.ToolCredentialsList, ipc.MethodCredentialsList, `{}`},
	}
}

func changeTools() []forwarded {
	const change = `{"id":"ID","expected_revision":1`
	return []forwarded{
		{mcp.ToolSourcesRefresh, ipc.MethodSourcesRefresh, `{"connection_id":"ID","resource":"repo:example/project"}`},
		{mcp.ToolProposalsAccept, ipc.MethodProposalsAccept, change + `,"group_id":"ID"}`},
		{mcp.ToolProposalsAttach, ipc.MethodProposalsAttach, change + `,"task_id":"ID","expected_task_revision":1}`},
		{mcp.ToolProposalsDismiss, ipc.MethodProposalsDismiss, change + `}`},
		{mcp.ToolTasksMerge, ipc.MethodTasksMerge, change + `,"member_id":"ID","member_revision":1,"member_plan":"plan","keep_canonical":true}`},
		{mcp.ToolTasksSplit, ipc.MethodTasksSplit, change + `,"member_id":"ID","member_revision":3}`},
		{mcp.ToolProposalsAssociate, ipc.MethodProposalsAssociate, change + `,"anchor_id":"ID","anchor_revision":1}`},
		{mcp.ToolProposalsSeparate, ipc.MethodProposalsSeparate, change + `}`},
		{mcp.ToolContextItemsRecord, ipc.MethodContextItemsRecord, `{"id":"ID","group_id":"ID","expected_revision":1,
			"observed_at":"2026-12-01T09:00:00Z","statement":{"kind":"fact","state":"current","text":"Due Friday",
			"evidence":[{"evidence_id":"ID","revision":2}]}}`},
		{mcp.ToolAttentionSet, ipc.MethodAttentionSet, `{"scope":"task","subject_id":"ID","expected_revision":1,"treatment":"suppress"}`},
		{mcp.ToolContextFeedback, ipc.MethodContextFeedback, `{"task_id":"ID","change_ids":[4,5],"action":"suppress"}`},
		{mcp.ToolContextMarkSeen, ipc.MethodContextMarkSeen, `{"task_id":"ID","change_ids":[4,5]}`},
		{mcp.ToolReviewsSet, ipc.MethodReviewsSet, `{"task_id":"ID","expected_revision":1,"review_at":"2026-12-01T09:00:00Z",
			"time_zone":"UTC","alert":true,"predicate":{"kind":"object_closed","connection_id":"ID","resource":"list","external_id":"42"}}`},
		{mcp.ToolReviewsResolve, ipc.MethodReviewsResolve, `{"task_id":"ID","expected_revision":1,"state":"satisfied"}`},
		{mcp.ToolCredentialsPause, ipc.MethodCredentialsPause, change + `,"until":"2026-12-01T09:00:00Z"}`},
		{mcp.ToolCredentialsResume, ipc.MethodCredentialsResume, change + `}`},
		{mcp.ToolCredentialsResume, ipc.MethodCredentialsResume, change + `,"retry":true}`},
		{mcp.ToolCredentialsDisable, ipc.MethodCredentialsDisable, change + `}`},
		{mcp.ToolCredentialsEnable, ipc.MethodCredentialsEnable, change + `,"retry":true}`},
		{mcp.ToolCredentialsRetry, ipc.MethodCredentialsRetry, change + `}`},
		{mcp.ToolCredentialsDelete, ipc.MethodCredentialsDelete, change + `}`},
		{mcp.ToolCredentialsSetBudget, ipc.MethodCredentialsSetBudget, change + `,"window_seconds":60,"window_tokens":5000,"max_in_flight":3}`},
		{mcp.ToolChannelsPause, ipc.MethodChannelsPause, change + `}`},
	}
}

func arguments(c *qt.C, text, id string) map[string]any {
	c.Helper()
	var out map[string]any
	c.Assert(json.Unmarshal([]byte(strings.ReplaceAll(text, `"ID"`, `"`+id+`"`)), &out), qt.IsNil, qt.Commentf("%s", text))
	return out
}

func forwardingCore(c *qt.C) *fakeCore {
	core := newCore(c, []string{ipc.MethodHello})
	for _, tool := range append(readTools(), changeTools()...) {
		core.methods = append(core.methods, tool.method)
	}
	item := map[string]any{
		"id": otherID, "revision": 2, "statement": map[string]any{"kind": "fact", "state": "current", "text": "Due Friday"},
		"observed_at": "2026-12-01T09:00:00Z", "recorded_at": "2026-12-01T09:00:00Z", "recorded_by": otherID,
	}
	answers := map[string]map[string]any{
		ipc.MethodAttentionGet:     {"configured": false},
		ipc.MethodSourcesList:      {"schedules": []any{}, "connections": []any{}},
		ipc.MethodSourcesRuns:      {"runs": []any{}},
		ipc.MethodProposalsList:    {"proposals": []any{}, "more": true},
		ipc.MethodContextItemsGet:  {"item": item, "verification": "due"},
		ipc.MethodContextItemsList: {"items": []any{map[string]any{"item": item, "verification": "current"}}, "more": true},
		ipc.MethodContextChanges:   {"changes": []any{}, "more": true, "coverage_incomplete": true},
		ipc.MethodReviewsList:      {"reviews": []any{}, "more": true},
		ipc.MethodCredentialsList:  {"credentials": []any{}},
	}
	core.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
		if answer, reads := answers[method]; reads {
			return answer, nil
		}
		return map[string]any{"outcome": "applied", "command": method, "commit_seq": 7, "affected": []any{}}, nil
	}
	return core
}

// TestToolsForwardTheirArguments: each tool sends its arguments to its
// method, with the workspace, and a change with its idempotency key. An
// ID in capitals reaches the core in its canonical form.
func TestToolsForwardTheirArguments(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := forwardingCore(c)
	b := start(c, core)
	for _, tool := range readTools() {
		args := arguments(c, tool.args, strings.ToUpper(otherID))
		answer := ok[map[string]any](c, b, tool.tool, args)
		c.Check(answer, qt.Not(qt.HasLen), 0)
		want := arguments(c, tool.args, otherID)
		want["workspace_id"] = wsID
		c.Check(lastCall(c, core), qt.DeepEquals, call{tool.method, want}, qt.Commentf("%s %s", tool.tool, tool.args))
	}
	for _, tool := range changeTools() {
		for _, key := range []string{"", givenKey} {
			args := arguments(c, tool.args, strings.ToUpper(otherID))
			if key != "" {
				args["idempotency_key"] = key
			}
			out := ok[mutation](c, b, tool.tool, args)
			c.Check(out.CommitSeq, qt.Equals, int64(7))
			c.Check(out.IdempotencyKey, qt.Not(qt.Equals), "")
			c.Check(key == "" || out.IdempotencyKey == key, qt.IsTrue)
			want := arguments(c, tool.args, otherID)
			want["workspace_id"], want["idempotency_key"] = wsID, out.IdempotencyKey
			c.Check(lastCall(c, core), qt.DeepEquals, call{tool.method, want}, qt.Commentf("%s %s", tool.tool, tool.args))
		}
	}
}

// TestToolsRefuseArgumentsOfAnotherTool: a revision below 1, a
// missing required argument and one that belongs to another tool are
// refused before the core sees a request.
func TestToolsRefuseArgumentsOfAnotherTool(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := forwardingCore(c)
	b := start(c, core)
	refused := func(tool string, args map[string]any, field string) {
		c.Helper()
		e := failed(c, b, tool, args)
		c.Check(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s %v", tool, args))
		c.Check(e.Fields, qt.Not(qt.HasLen), 0, qt.Commentf("%s %v: %s", tool, args, e.Message))
		c.Check(e.Message+e.Fields[0].Field, qt.Contains, field, qt.Commentf("%s %v", tool, args))
	}
	for _, tool := range changeTools() {
		args := arguments(c, tool.args, otherID)
		for _, revision := range []string{"expected_revision", "expected_task_revision", "anchor_revision", "member_revision"} {
			if _, has := args[revision]; !has || args["id"] == nil || args["statement"] != nil {
				continue
			}
			lower := maps.Clone(args)
			lower[revision] = 0
			refused(tool.tool, lower, revision)
		}
	}
	change := func(extra string) map[string]any {
		return arguments(c, `{"id":"ID","expected_revision":1`+extra+`}`, otherID)
	}
	refused(mcp.ToolCredentialsPause, change(``), "until")
	refused(mcp.ToolCredentialsPause, change(`,"until":"0001-01-01T00:00:00Z"`), "until")
	refused(mcp.ToolCredentialsSetBudget, change(`,"window_tokens":1,"max_in_flight":1`), "window_seconds")
	refused(mcp.ToolCredentialsSetBudget, change(`,"window_seconds":60,"max_in_flight":1`), "window_tokens")
	refused(mcp.ToolCredentialsSetBudget, change(`,"window_seconds":60,"window_tokens":1`), "max_in_flight")
	for _, extra := range []string{
		`"until":"2026-12-01T09:00:00Z"`, `"retry":true`, `"window_seconds":60`, `"window_tokens":1`, `"max_in_flight":1`,
	} {
		refused(mcp.ToolCredentialsDisable, change(`,`+extra), "credentials_")
	}
	refused(mcp.ToolCredentialsPause, change(`,"until":"2026-12-01T09:00:00Z","retry":true`), "retry")
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0)
}
