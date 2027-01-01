package ipc

import "github.com/stokaro/taskline/internal/connectors/mcpaccess"

// MethodSourcesMCP manages private MCP connections. Remote clients
// never receive this capability, including clients with admin scope.
const MethodSourcesMCP = "sources.mcp"

// MCPParams selects a single operation. Profile is a base64-encoded
// private configuration. It is never echoed back.
type MCPParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	ConnectionID   string `json:"connection_id" jsonschema:"format=uuid"`
	Action         string `json:"action"`
	Profile        Token  `json:"profile,omitzero"`
	Tool           string `json:"tool,omitzero"`
	Classification string `json:"classification,omitzero"`
	CallID         string `json:"call_id,omitzero"`
}

// MCPResult exposes the authorization URL only on explicit login and
// exact arguments only on an explicit read of the owner's private history.
type MCPResult struct {
	Status           mcpaccess.Status `json:"status"`
	AuthorizationURL Token            `json:"authorization_url,omitzero"`
	History          []mcpaccess.Call `json:"history,omitzero"`
}
