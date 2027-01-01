package mcp_test

import (
	"context"
	"encoding/json/v2"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func TestAgentAdminBridge(t *testing.T) {
	t.Parallel()
	eachRevision(t, func(c *qt.C, rev string) {
		var registry agents.Registry
		c.Assert(registry.Bind(filepath.Join(c.TempDir(), "state"), "server", 1, clock.Real{}), qt.IsNil)
		defer registry.Close()
		core := newCore(c, []string{ipc.MethodHello, ipc.MethodAgentsManage})
		core.answer = func(ctx context.Context, method string, params map[string]any) (any, error) {
			data, err := json.Marshal(params)
			if err != nil {
				return nil, err
			}
			var in ipc.AgentParams
			if parseErr := json.Unmarshal(data, &in, json.RejectUnknownMembers(true)); parseErr != nil {
				return nil, parseErr
			}
			if method != ipc.MethodAgentsManage || in.WorkspaceID != wsID {
				return nil, agents.ErrDenied
			}
			result, err := registry.Manage(ctx, "owner", in.Command)
			return ipc.AgentResult(result), err
		}
		b := startAt(c, core, rev)
		b.list(c)
		list := resolve(c, b.tools["agents_list"].InputSchema)
		statusSchema := resolve(c, b.tools["agents_status"].InputSchema)
		c.Assert(list.Validate(map[string]any{}), qt.IsNil)
		c.Assert(list.Validate(map[string]any{"id": chanID}), qt.IsNotNil)
		c.Assert(statusSchema.Validate(map[string]any{}), qt.IsNotNil)
		c.Assert(statusSchema.Validate(map[string]any{"id": chanID}), qt.IsNil)
		for _, action := range []string{"list", "status", "create", "reset", "disable", "enable", "delete"} {
			tool := b.tools["agents_"+action]
			var advertised struct {
				Properties map[string]any `json:"properties"`
			}
			c.Assert(json.Unmarshal(mustJSON(c, tool.OutputSchema), &advertised), qt.IsNil)
			_, issues := advertised.Properties["token"]
			c.Assert(issues, qt.Equals, action == "create" || action == "reset", qt.Commentf("output of %s", action))
			c.Assert(tool.Annotations.ReadOnlyHint, qt.Equals, action == "list" || action == "status")
		}
		created := ok[ipc.AgentResult](c, b, "agents_create", map[string]any{"name": "Travel", "grants": []agents.Grant{{
			Profile: chanID, Connection: chanOrgID, Capability: "delta", Resource: "project",
		}}})
		c.Assert(len(created.Issued), qt.Equals, 47)
		c.Assert(created.Agents, qt.HasLen, 1)
		row := created.Agents[0]
		c.Assert(row.State, qt.Equals, "awaiting_connection")
		c.Assert(row.Grants, qt.HasLen, 1)
		listed := ok[ipc.AgentResult](c, b, "agents_list", map[string]any{})
		c.Assert(listed.Issued, qt.Equals, agents.Token(""))
		c.Assert(listed.Agents, qt.DeepEquals, created.Agents)
		args := map[string]any{"id": row.ID}
		status := ok[ipc.AgentResult](c, b, "agents_status", args)
		c.Assert(status, qt.DeepEquals, listed)
		for i, action := range []string{"reset", "disable", "enable", "delete"} {
			args["expected_revision"] = i + 1
			changed := ok[ipc.AgentResult](c, b, "agents_"+action, args)
			c.Assert(changed.Agents[0].Revision, qt.Equals, int64(i+2))
			c.Assert(changed.Issued != created.Issued, qt.IsTrue)
			c.Assert(changed.Issued != "", qt.Equals, action == "reset")
		}
	})
}
