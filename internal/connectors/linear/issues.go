package linear

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

type entity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (e entity) party() contract.Party {
	return contract.Party{Handle: e.ID, Name: e.Name}
}

type issue struct {
	ID          string `json:"id"`
	Key         string `json:"identifier"`
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url"`
	Due         string `json:"dueDate"`
	Created     string `json:"createdAt"`
	Updated     string `json:"updatedAt"`
	Archived    string `json:"archivedAt"`
	Trashed     bool   `json:"trashed"`
	State       struct {
		Type string `json:"type"`
	} `json:"state"`
	Team     entity `json:"team"`
	Project  entity `json:"project"`
	Creator  entity `json:"creator"`
	Assignee entity `json:"assignee"`
}

func (i *issue) matches(s scope) bool {
	switch s.kind {
	case "team":
		return i.Team.ID == s.id
	case "project":
		return i.Project.ID == s.id
	case "assignee":
		return i.Assignee.ID == s.id
	default:
		return false
	}
}

func (i *issue) item(w workspace) (contract.Item, bool) {
	updated, err := time.Parse(time.RFC3339Nano, i.Updated)
	key := strings.TrimPrefix(i.URL, w.issuePrefix())
	if err != nil || !canonicalUUID(i.ID) || i.Key == "" || key == i.URL ||
		key != i.Key && !strings.HasPrefix(key, i.Key+"/") || strings.ContainsAny(key, "?#") {
		return contract.Item{}, false
	}
	// A scoped trash observation can have the same timestamp as the
	// last live revision. Never infer a deletion from archiving or absence.
	if i.Trashed {
		return contract.Item{
			ExternalID: i.ID, Version: updated.UTC().Format(time.RFC3339Nano) + "-trashed",
			UpdatedAt: updated, Deleted: true,
		}, true
	}
	created, err := time.Parse(time.RFC3339Nano, i.Created)
	if err != nil {
		return contract.Item{}, false
	}
	out := contract.Item{
		ExternalID: i.ID, Version: updated.UTC().Format(time.RFC3339Nano), Kind: "issue", Title: i.Title,
		Body: i.Description, URL: i.URL, CreatedAt: created, UpdatedAt: updated, DueDate: i.Due,
		Author: i.Creator.party(), Attributes: []contract.Attribute{{Name: "issue_key", Value: i.Key}},
	}
	switch i.State.Type {
	case "completed", "canceled", "duplicate":
		out.Status = contract.StatusDone
	case "triage", "backlog", "unstarted", "started":
		out.Status = contract.StatusOpen
	}
	if i.Archived != "" {
		out.Attributes = append(out.Attributes, contract.Attribute{Name: "archived_at", Value: i.Archived})
	}
	if i.Assignee.ID != "" {
		assignee := i.Assignee.party()
		out.Participants = []contract.Party{assignee}
		out.Attributes = append(out.Attributes, contract.AssigneeAttributes(assignee)...)
	}
	return out, true
}

type issuesResponse struct {
	Issues *struct {
		Nodes    []issue `json:"nodes"`
		PageInfo *struct {
			More *bool  `json:"hasNextPage"`
			Next string `json:"endCursor"`
		} `json:"pageInfo"`
	} `json:"issues"`
}

func (a *Adapter) issues(
	ctx context.Context, token contract.Secret, req contract.Request, w workspace, selected scope,
) (contract.Page, error) {
	var result issuesResponse
	if err := a.query(ctx, token, issuesQuery, issueVariables(req, selected), &result); err != nil {
		return contract.Page{}, err
	}
	page, err := result.page(req)
	if err != nil {
		return contract.Page{}, err
	}
	for j := range result.Issues.Nodes {
		record := &result.Issues.Nodes[j]
		if !record.matches(selected) {
			return contract.Page{}, contract.Fail(contract.ClassAccessDenied, errors.New("a Linear issue did not belong to the selected scope"))
		}
		item, ok := record.item(w)
		if !ok {
			page.Skipped = append(page.Skipped, contract.Skipped{})
			continue
		}
		if !item.UpdatedAt.Before(req.Since) && !item.UpdatedAt.After(req.Until) {
			page.Items = append(page.Items, item)
		}
	}
	return page, nil
}

func issueVariables(req contract.Request, selected scope) map[string]any {
	window := map[string]string{"lte": req.Until.UTC().Format(time.RFC3339Nano)}
	if !req.Since.IsZero() {
		window["gte"] = req.Since.UTC().Format(time.RFC3339Nano)
	}
	vars := map[string]any{
		"first": req.Limit,
		"filter": map[string]any{
			"updatedAt": window, selected.kind: map[string]map[string]string{"id": {"eq": selected.id}},
		},
	}
	if req.Cursor != "" {
		vars["after"] = string(req.Cursor)
	}
	return vars
}

func (r *issuesResponse) page(req contract.Request) (contract.Page, error) {
	if r.Issues == nil || r.Issues.Nodes == nil || r.Issues.PageInfo == nil || r.Issues.PageInfo.More == nil ||
		len(r.Issues.Nodes) > req.Limit {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Linear issue page"))
	}
	p := r.Issues.PageInfo
	page := contract.Page{More: *p.More, Usage: contract.Usage{
		Requests: 2, InputTokens: contract.Exactly(0), OutputTokens: contract.Exactly(0),
	}}
	if !page.More {
		return page, nil
	}
	if p.Next == "" || p.Next == string(req.Cursor) {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("missing or repeated Linear cursor"))
	}
	page.Next = contract.Cursor(p.Next)
	return page, nil
}
