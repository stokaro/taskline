package ipc

import "github.com/stokaro/taskline/internal/agents"

// MethodAgentsManage is private to the server's owner and admin bridge.
const MethodAgentsManage = "agents.manage"

// AgentParams scopes a host administration action to the served workspace.
type AgentParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	agents.Command
}

// AgentResult is the enrollment receipt or the requested redacted statuses.
type AgentResult agents.Result
