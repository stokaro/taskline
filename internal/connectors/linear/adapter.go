// Package linear reads explicitly scoped issues from Linear's GraphQL API.
package linear

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"uuid"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	provider = "linear"
	endpoint = "https://api.linear.app/graphql"
	maxPage  = 25
)

const verifyQuery = `query WorkspaceIdentity {
  viewer { id }
  organization { id urlKey }
}`

const issuesQuery = `query SelectedIssues($filter: IssueFilter!, $first: Int!, $after: String) {
  issues(filter: $filter, first: $first, after: $after, orderBy: updatedAt, includeArchived: true) {
    nodes {
      id identifier title description url createdAt updatedAt archivedAt trashed dueDate
      team { id }
      project { id }
      creator { id name }
      assignee { id name }
      state { type }
    }
    pageInfo { hasNextPage endCursor }
  }
}`

// Adapter reads Linear issues using a read-only OAuth access token.
type Adapter struct {
	secrets contract.SecretStore
	client  *http.Client
}

// New creates a Linear adapter with an optional hermetic transport.
func New(secrets contract.SecretStore, transport http.RoundTripper) *Adapter {
	return &Adapter{secrets: secrets, client: newClient(transport)}
}

// Manifest describes an eventually consistent, cursor-paginated search.
func (*Adapter) Manifest() contract.Manifest {
	return contract.Manifest{
		Engine: domain.EngineAPI, Providers: []string{provider},
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch}, MaxPage: maxPage, Tombstones: true,
	}
}

type workspace struct {
	id, actor, slug string
}

func parseWorkspace(value string) (workspace, bool) {
	id, tail, _ := strings.Cut(value, "/")
	actor, slug, _ := strings.Cut(tail, "/")
	if !canonicalUUID(id) || !canonicalUUID(actor) || !validSlug(slug) {
		return workspace{}, false
	}
	return workspace{id: id, actor: actor, slug: slug}, true
}

func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil() && value == id.String()
}

func validSlug(value string) bool {
	return value != "" && len(value) <= 63 && value[0] != '-' && value[len(value)-1] != '-' &&
		!strings.ContainsFunc(value, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
		})
}

func (w workspace) issuePrefix() string {
	return "https://linear.app/" + w.slug + "/issue/"
}

// URLPrefixes restricts links to the configured workspace's issue paths.
func (*Adapter) URLPrefixes(src contract.Source) []string {
	w, ok := parseWorkspace(src.Account)
	if !ok {
		return nil
	}
	return []string{w.issuePrefix()}
}

// Acquire reads one bounded page from an explicitly selected resource.
func (a *Adapter) Acquire(ctx context.Context, req contract.Request) (contract.Page, error) {
	return a.read(ctx, req)
}

func (a *Adapter) read(ctx context.Context, req contract.Request) (contract.Page, error) {
	w, selected, err := check(req)
	if err != nil {
		return contract.Page{}, err
	}
	ref, err := contract.SecretRef(req.Source.Connection, "")
	if err != nil {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, err)
	}
	token, err := contract.LoadSecret(ctx, a.secrets, ref)
	if err != nil {
		return contract.Page{}, err
	}
	if err := a.verify(ctx, token, w); err != nil {
		return contract.Page{}, err
	}
	return a.issues(ctx, token, req, w, selected)
}

type scope struct {
	kind, id string
}

func check(req contract.Request) (workspace, scope, error) {
	if err := req.Check(); err != nil {
		return workspace{}, scope{}, contract.Fail(contract.ClassMalformed, err)
	}
	w, ok := parseWorkspace(req.Source.Account)
	kind, id, _ := strings.Cut(req.Source.Resource, "/")
	if !ok || !canonicalUUID(id) || kind != "team" && kind != "project" && kind != "assignee" ||
		req.Limit > maxPage || req.Source.Provider != provider || req.Access.Host != "local" ||
		req.Access.Engine != domain.EngineAPI || req.Access.Capability != domain.CapabilitySearch {
		return workspace{}, scope{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Linear workspace, issue scope or page size"))
	}
	if req.Source.Account != req.Access.Identity {
		return workspace{}, scope{}, contract.Fail(contract.ClassAccessDenied, errors.New("the Linear profile serves another account"))
	}
	return w, scope{kind: kind, id: id}, nil
}

func (a *Adapter) verify(ctx context.Context, token contract.Secret, w workspace) error {
	var identity struct {
		Viewer       entity `json:"viewer"`
		Organization struct {
			ID  string `json:"id"`
			Key string `json:"urlKey"`
		} `json:"organization"`
	}
	if err := a.query(ctx, token, verifyQuery, nil, &identity); err != nil {
		return err
	}
	if identity.Viewer.ID != w.actor || identity.Organization.ID != w.id || identity.Organization.Key != w.slug {
		return contract.Fail(contract.ClassAccessDenied, errors.New("the Linear token belongs to another workspace or user"))
	}
	return nil
}
