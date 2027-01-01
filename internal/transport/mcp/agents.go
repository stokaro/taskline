package mcp

import (
	"context"
	"encoding/json/jsontext"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const (
	listAgents  = "list"
	createAgent = "create"
)

func grantFields() schema {
	return schema{"profile_id": uuidString(), "connection_id": uuidString(), "capability": str(), "resource": str()}
}

func agentTools() []tool {
	var tools []tool
	for _, action := range []string{listAgents, memberStatus, createAgent, "reset", "disable", "enable", "delete"} {
		tools = append(tools, tool{
			agentTool(action),
			[]string{ipc.MethodAgentsManage},
			func(ctx context.Context, b *bridge, raw jsontext.Value) (any, error) {
				var input struct {
					Workspace string         `json:"workspace_id,omitzero"`
					Name      string         `json:"name,omitzero"`
					ID        string         `json:"id,omitzero"`
					Expected  *wholeNumber   `json:"expected_revision,omitzero"`
					Grants    []agents.Grant `json:"grants,omitzero"`
				}
				if err := decode(raw, &input); err != nil {
					return nil, err
				}
				cmd := agents.Command{Action: action, Name: input.Name, ID: input.ID, Grants: input.Grants}
				if action == createAgent {
					id, err := b.keyOr(input.ID)
					if err != nil {
						return nil, err
					}
					cmd.ID = id
				}
				if input.Expected != nil {
					cmd.Expected = int64(*input.Expected)
				}
				var result ipc.AgentResult
				params := ipc.AgentParams{WorkspaceID: b.workspaceOr(input.Workspace), Command: cmd}
				err := b.call(ctx, ipc.MethodAgentsManage, params, &result)
				return result, err
			},
		})
	}
	return tools
}

func agentTool(action string) *mcpsdk.Tool {
	grant := array(closed(grantFields(), "profile_id", "connection_id", "capability", "resource")).with("maxItems", 32)
	row := object(schema{
		"id": uuidString(), memberName: str(), memberRevision: integer(1), "token_version": integer(1), "connection_epoch": integer(0),
		"enabled": typed("boolean"), "deleted": typed("boolean"), memberState: str(), "grants": grant, "last_connected": timestamp(),
	}, "id", memberName, memberRevision, "token_version", "connection_epoch", "enabled", "deleted", memberState, "grants")
	fields := schema{"id": uuidString(), memberRevisionX: integerArg(1)}
	required := []string{"id", memberRevisionX}
	hints := &mcpsdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)}
	result := schema{"agents": array(row)}
	description := "Use agents_list to check status. Supply the observed revision for a change. Deletion permanently retires the ID."
	switch action {
	case listAgents, memberStatus:
		hints.ReadOnlyHint = true
		hints.DestructiveHint = new(false)
		delete(fields, memberRevisionX)
		required = []string{"id"}
		if action == listAgents {
			delete(fields, "id")
			required = nil
		}
	case createAgent:
		fields = schema{"id": uuidString(), memberName: nonEmpty(str()), "grants": grant}
		required = []string{memberName}
		hints.DestructiveHint = new(false)
	}
	if action == createAgent || action == "reset" {
		result[memberToken] = str()
		description += " The host token is returned once to this admin client. Only use with explicit permission for credential issuance."
	}
	return &mcpsdk.Tool{
		Name: "agents_" + action, Title: "Agent administration (" + action + ")", Description: description,
		InputSchema: inputOf("agent", fields, required...), OutputSchema: object(result, "agents"), Annotations: hints,
	}
}
