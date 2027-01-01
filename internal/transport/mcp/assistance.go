package mcp

import (
	"context"
	"encoding/json/jsontext"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// External clients can trigger an eligible existing schedule. They cannot
// edit the owner's exclusions, spend their API keys or launch a local process.
const (
	ToolCollectItemsList = "collect_items_list"
	ToolTasksAssist      = "tasks_assist"
)

func assistResultSchema() schema {
	item := object(schema{"field": str(), "collected": typed("boolean")}, "field", "collected")
	guide := object(schema{
		"items": array(item), "revision": integer(1), "group_id": uuidString(),
		"run_id": uuidString(),
	}, "items", "revision")
	scope := object(schema{memberConnection: uuidString(), memberResource: str(), memberCapability: str(), "scheduled": typed("boolean")},
		memberConnection, memberResource, memberCapability, "scheduled")
	return object(schema{"guide": guide, "scopes": array(scope), "requested": integer(0), "incomplete": typed("boolean")},
		"guide", "scopes", "requested", "incomplete")
}

func collectItemsTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolCollectItemsList, Title: "List information to collect",
		Description: "Read a saved note's current checklist and eligible scopes. No collection or model call.",
		InputSchema: inputOf("task", schema{"task_id": uuidString()}, "task_id"), OutputSchema: assistResultSchema(),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func tasksAssistTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolTasksAssist, Title: "Request note assistance",
		Description: "Remind returns the current checklist. Gather also requests bounded refreshes of eligible schedules. " +
			"Check proposals_list separately. No task field is changed and no owner model key is used by a delegated client.",
		InputSchema:  inputOf("task", schema{"task_id": uuidString(), "mode": enum([]string{"remind", "gather"})}, "task_id", "mode"),
		OutputSchema: assistResultSchema(), Annotations: collectionAnnotations(),
	}
}

func runCollectItems(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in ipc.CollectItemsParams
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	in.WorkspaceID = b.workspaceOr(in.WorkspaceID)
	in.TaskID = uuidArg(in.TaskID)
	var out ipc.AssistResult
	err := b.call(ctx, ipc.MethodCollectItems, in, &out)
	return out, err
}

func runTasksAssist(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in ipc.AssistParams
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	in.WorkspaceID = b.workspaceOr(in.WorkspaceID)
	in.TaskID = uuidArg(in.TaskID)
	var out ipc.AssistResult
	err := b.call(ctx, ipc.MethodTasksAssist, in, &out)
	return out, err
}
