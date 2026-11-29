package mcp_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestSearchTool: tasks_search passes the query and its filters to
// tasks.search, with the UUIDs in lowercase and the bridge's page size by
// default, and answers with the hits without their sort keys. A limit
// above the bridge's largest page is refused before the core is asked.
func TestSearchTool(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	core.set(func(f *fakeCore) {
		f.tasks = []ipc.Task{{
			ID: "bbbbbbbb-0000-4000-8000-000000000001", WorkspaceID: wsID, Revision: 2, Title: "Renew the passport",
			Status: "open", Urgency: "normal", Deadline: ipc.Deadline{Kind: "none"}, CreatedAt: at, CreatedBy: userID, UpdatedAt: at,
			UpdatedBy: userID, ActivationSeq: 1, SortKey: "V", OrganizationAssignment: "inherited",
		}}
	})
	b := start(c, core)
	const group, org = "cccccccc-0000-4000-8000-000000000001", "dddddddd-0000-4000-8000-000000000001"

	got := ok[ipc.SearchTasksResult](c, b, mcp.ToolTasksSearch, map[string]any{"query": "passport"})
	c.Assert(got.Tasks, qt.HasLen, 1)
	c.Assert([]any{got.Tasks[0].ID, got.Tasks[0].MatchedField, got.Tasks[0].SortKey}, qt.DeepEquals,
		[]any{"bbbbbbbb-0000-4000-8000-000000000001", ipc.SearchField("title"), ""})
	none := ok[ipc.SearchTasksResult](c, b, mcp.ToolTasksSearch, map[string]any{
		"query": "lease", "statuses": []any{"open", "waiting"}, "group_id": strings.ToUpper(group), "include_subgroups": true,
		"organization_id": strings.ToUpper(org), "include_archived": true, "limit": 50, "workspace_id": wsID,
	})
	c.Assert(none.Tasks, qt.HasLen, 0)
	e := failed(c, b, mcp.ToolTasksSearch, map[string]any{"query": "x", "limit": 51})
	c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed)

	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.DeepEquals, []call{
		{ipc.MethodTasksSearch, map[string]any{"workspace_id": wsID, "query": "passport", "limit": float64(20)}},
		{ipc.MethodTasksSearch, map[string]any{
			"workspace_id": wsID, "query": "lease", "statuses": []any{"open", "waiting"}, "group_id": group,
			"include_subgroups": true, "organization_id": org, "include_archived": true, "limit": float64(50),
		}},
	})
}
