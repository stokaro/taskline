package mcp

import (
	"context"
	"encoding/json/jsontext"
	"strconv"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ToolTasksSearch finds tasks by the words of their text.
const ToolTasksSearch = "tasks_search"

func searchTool() *mcpsdk.Tool {
	hit := summaryProps()
	hit["matched_field"] = described(enum(ipc.SearchField("").Enum()),
		"The first field, in title, excerpt, details order, that holds a word of the query. "+
			"Read the details of a details match with tasks_get.")
	return &mcpsdk.Tool{
		Name:  ToolTasksSearch,
		Title: "Search tasks",
		Description: "Finds the tasks whose title, excerpt or details hold every word of the query, best match first: " +
			"a word in the title counts more than one in the excerpt, which counts more than one in the details. " +
			"The last word also matches as the start of a word. Case and diacritics do not count, and Russian ё matches е. " +
			"Archived tasks are left out unless include_archived is true; deleted tasks are never found. " +
			"Returns at most limit tasks, " + strconv.Itoa(defaultLimit) + " by default, without further pages.",
		InputSchema: input(schema{
			"query": described(text(200).with("minLength", 1),
				"Plain words separated by spaces. Quotes, operators and other punctuation are plain text, not search syntax."),
			"statuses": described(array(enum(ipc.Status("").Enum())).with("maxItems", len(ipc.Status("").Enum())).with("uniqueItems", true),
				"Finds only the tasks in one of these statuses; absent finds them all."),
			memberGroup:         described(uuidString(), "Finds only the tasks of this group from groups_list."),
			"include_subgroups": described(typed("boolean"), "With group_id, finds the tasks of its subgroups too."),
			memberOrg:           described(uuidString(), "Finds only the tasks of this organization from groups_list."),
			"include_archived":  described(typed("boolean"), "Finds archived tasks too."),
			memberLimit: described(integer(1).with("maximum", maxLimit).with("default", defaultLimit),
				"The most tasks to return."),
		}, "query"),
		OutputSchema: object(schema{
			"tasks": array(object(hit, append(summaryRequired(), "matched_field")...)),
		}, "tasks"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

type searchInput struct {
	WorkspaceID string `json:"workspace_id,omitzero"`
	Query       string `json:"query,omitzero"`
	// Statuses go to the core as they are; it refuses an unknown or
	// repeated status with validation_failed on statuses.
	Statuses         []ipc.Status `json:"statuses,omitzero"`
	GroupID          string       `json:"group_id,omitzero"`
	IncludeSubgroups bool         `json:"include_subgroups,omitzero"`
	OrganizationID   string       `json:"organization_id,omitzero"`
	IncludeArchived  bool         `json:"include_archived,omitzero"`
	Limit            *wholeNumber `json:"limit,omitzero"`
}

func runSearch(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in searchInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	limit, err := pageLimit(in.Limit, defaultLimit)
	if err != nil {
		return nil, err
	}
	var out ipc.SearchTasksResult
	err = b.call(ctx, ipc.MethodTasksSearch, ipc.SearchTasksParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), Query: in.Query, Statuses: in.Statuses, GroupID: uuidArg(in.GroupID),
		IncludeSubgroups: in.IncludeSubgroups, OrganizationID: uuidArg(in.OrganizationID),
		IncludeArchived: in.IncludeArchived, Limit: limit,
	}, &out)
	for i := range out.Tasks {
		withoutSortKey(&out.Tasks[i].TaskSummary)
	}
	return out, err
}
