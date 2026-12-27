package github

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// Only variables come from the selected resource and the stored position.
// The document and endpoint are fixed by the adapter.
const discussionsQuery = `query Discussions($owner: String!, $name: String!, $first: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    discussions(first: $first, after: $after, orderBy: {field: UPDATED_AT, direction: DESC}) {
      nodes { id number title body closed author { login } url createdAt updatedAt }
      pageInfo { hasNextPage endCursor }
    }
  }
}`

const commentsQuery = `query DiscussionComments($owner: String!, $name: String!, $number: Int!, $first: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    discussion(number: $number) {
      comments(first: $first, after: $after) {
        nodes { id databaseId body author { login } url createdAt updatedAt discussion { id number title } }
        pageInfo { hasNextPage endCursor }
      }
    }
  }
}`

type discussionNode struct {
	ID         string    `json:"id"`
	Number     int       `json:"number"`
	Title      string    `json:"title"`
	Closed     *bool     `json:"closed"`
	Body       *string   `json:"body"`
	Author     user      `json:"author"`
	URL        string    `json:"url"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	DatabaseID int       `json:"databaseId"`
	Discussion struct {
		ID     string `json:"id"`
		Number int    `json:"number"`
		Title  string `json:"title"`
	} `json:"discussion"`
}

type discussionList struct {
	Nodes    []discussionNode `json:"nodes"`
	PageInfo struct {
		HasNextPage *bool  `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
}

type discussionResponse struct {
	Data struct {
		Repository struct {
			Discussions discussionList `json:"discussions"`
			Discussion  struct {
				Comments discussionList `json:"comments"`
			} `json:"discussion"`
		} `json:"repository"`
	} `json:"data"`
	Errors []struct {
		Type string `json:"type"`
	} `json:"errors"`
}

func discussionPosition(req contract.Request) (position, error) {
	prefix := "gh-discussion:" + validatorScope(req, "/graphql", nil) + ":"
	if req.Cursor == "" {
		return position{prefix: prefix}, nil
	}
	after, ok := strings.CutPrefix(string(req.Cursor), prefix)
	if !ok || after == "" {
		return position{}, contract.Fail(contract.ClassCursorExpired, errors.New("invalid GitHub discussion cursor"))
	}
	return position{prefix: prefix, after: after}, nil
}

func (a *Adapter) discussions(
	ctx context.Context, token contract.Secret, req contract.Request, scope repositoryScope, pos position,
) (contract.Page, error) {
	owner, name, _ := strings.Cut(scope.repo, "/")
	variables := map[string]any{"owner": owner, "name": name, "first": req.Limit}
	if pos.after != "" {
		variables["after"] = pos.after
	}
	query := discussionsQuery
	if scope.event == commentKind {
		query = commentsQuery
		variables["number"] = scope.number
	}
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("invalid GitHub query variables"))
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+apiHost+"/graphql", bytes.NewReader(body))
	if err != nil {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("could not build the GitHub query"))
	}
	r.Header.Set("Content-Type", "application/json")
	var result discussionResponse
	if _, _, err := a.send(r, token, "", &result); err != nil {
		return contract.Page{}, err
	}
	// A 200 response may contain partial data alongside GraphQL errors.
	// Do not commit any of that page or advance its position.
	if len(result.Errors) != 0 {
		return contract.Page{}, discussionError(result.Errors[0].Type)
	}
	list := &result.Data.Repository.Discussions
	if scope.event == commentKind {
		list = &result.Data.Repository.Discussion.Comments
	}
	return list.page(req, scope, pos)
}

func discussionError(kind string) error {
	cause := errors.New("GitHub could not read the selected discussions")
	switch kind {
	case "FORBIDDEN", "NOT_FOUND":
		return contract.Fail(contract.ClassAccessDenied, cause)
	case "RATE_LIMITED":
		return contract.RateLimited(0, cause)
	case "INVALID_CURSOR_ARGUMENTS":
		return contract.Fail(contract.ClassCursorExpired, cause)
	default:
		return contract.Fail(contract.ClassTransient, cause)
	}
}

func (list *discussionList) page(req contract.Request, scope repositoryScope, pos position) (contract.Page, error) {
	if list.Nodes == nil || len(list.Nodes) > req.Limit || list.PageInfo.HasNextPage == nil {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("invalid GitHub discussion page"))
	}
	out := contract.Page{Usage: usage(), More: *list.PageInfo.HasNextPage}
	if out.More {
		if list.PageInfo.EndCursor == "" {
			return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("missing GitHub discussion cursor"))
		}
		out.Next = contract.Cursor(pos.prefix + list.PageInfo.EndCursor)
	}
	for i := range list.Nodes {
		node := &list.Nodes[i]
		item, ok := node.item(scope)
		if !ok {
			out.Skipped = append(out.Skipped, contract.Skipped{ExternalID: node.ID})
			continue
		}
		if scope.actor != "" && !strings.EqualFold(scope.actor, item.Author.Handle) {
			continue
		}
		if !item.UpdatedAt.Before(req.Since) && !item.UpdatedAt.After(req.Until) {
			out.Items = append(out.Items, item)
		}
	}
	return out, nil
}

func (n *discussionNode) item(scope repositoryScope) (contract.Item, bool) {
	if n.ID == "" || n.Body == nil || n.UpdatedAt.IsZero() {
		return contract.Item{}, false
	}
	item := contract.Item{
		ExternalID: n.ID, Kind: scope.event, Title: n.Title, Body: *n.Body,
		Author: contract.Party{Handle: n.Author.Login}, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt,
	}
	base := webBase + scope.repo + "/discussions/"
	switch scope.event {
	case commentKind:
		if n.Discussion.ID == "" || n.Discussion.Number != scope.number || n.DatabaseID < 1 {
			return contract.Item{}, false
		}
		item.Thread, item.Title = n.Discussion.ID, n.Discussion.Title
		item.URL = base + strconv.Itoa(scope.number) + "#discussioncomment-" + strconv.Itoa(n.DatabaseID)
	default:
		if n.Number < 1 || n.Closed == nil {
			return contract.Item{}, false
		}
		item.URL = base + strconv.Itoa(n.Number)
		item.Status = contract.StatusOpen
		if *n.Closed {
			item.Status = contract.StatusDone
		}
	}
	if !strings.EqualFold(n.URL, item.URL) {
		return contract.Item{}, false
	}
	var ok bool
	item.Version, ok = recordVersion(n)
	return item, ok
}
