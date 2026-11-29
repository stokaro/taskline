package ipc

import "github.com/stokaro/taskline/internal/application"

// MethodTasksSearch finds the tasks that hold the words of a query.
const MethodTasksSearch = "tasks.search"

// SearchTasksParams searches the tasks of a workspace by their title,
// excerpt and details.
type SearchTasksParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	// Query is plain words separated by spaces, at most 200 characters. A
	// task matches when it holds every word, the last one as the start of
	// a word. Case and diacritics do not count, and Russian ё matches е.
	// Quotes, operators and other punctuation are plain text, never search
	// syntax; a query without a letter or a digit finds nothing.
	Query string `json:"query" jsonschema:"minLength=1,maxLength=200"`
	// Statuses keeps the tasks in one of these statuses; absent or empty
	// keeps them all.
	Statuses []Status `json:"statuses,omitzero" jsonschema:"maxItems=5,uniqueItems=true"`
	// GroupID keeps the tasks of one group, and IncludeSubgroups those of
	// its subgroups too; absent searches every group and Inbox.
	GroupID          string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	IncludeSubgroups bool   `json:"include_subgroups,omitzero"`
	// OrganizationID keeps the tasks whose effective organization it is.
	OrganizationID string `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	// IncludeArchived searches the archived tasks too. Deleted tasks are
	// never found.
	IncludeArchived bool `json:"include_archived,omitzero"`
	// Limit is the most tasks to return; zero means 50.
	Limit int `json:"limit,omitzero" jsonschema:"minimum=1,maximum=100"`
}

// SearchField is a field of a task that search reads.
type SearchField string

// Enum lists the fields search reads.
func (SearchField) Enum() []string { return names(application.SearchFields()) }

// SearchHit is a task a search found, without its details, and the first
// field, in title, excerpt, details order, that holds a word of the query.
// The embedded summary's members are inlined.
type SearchHit struct {
	TaskSummary

	MatchedField SearchField `json:"matched_field"`
}

// SearchTasksResult holds the tasks a search found, best match first: a
// word in the title counts more than one in the excerpt, which counts more
// than one in the details, and equal matches keep creation order. A
// search has no further pages.
type SearchTasksResult struct {
	Tasks []SearchHit `json:"tasks"`
}

// SearchResultOf renders the hits of a search. At most
// [application.MaxSearchLimit] of them fit the page budget whatever their
// size, so the result needs no budget of its own.
func SearchResultOf(hits []application.SearchHit) SearchTasksResult {
	out := SearchTasksResult{Tasks: make([]SearchHit, len(hits))}
	for i := range hits {
		out.Tasks[i] = SearchHit{TaskSummary: SummaryOf(hits[i].Entity), MatchedField: SearchField(hits[i].Field)}
	}
	return out
}
