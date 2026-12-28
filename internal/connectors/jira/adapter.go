// Package jira reads selected Jira Cloud issues through enhanced JQL search.
package jira

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	provider = "jira"
	apiHost  = "api.atlassian.com"
	maxPage  = 25
)

// Adapter reads issues from a selected Jira Cloud site and OAuth account.
type Adapter struct {
	secrets contract.SecretStore
	client  *http.Client
}

// New configures a read-only Jira Cloud adapter and optional hermetic transport.
func New(secrets contract.SecretStore, transport http.RoundTripper) *Adapter {
	return &Adapter{secrets: secrets, client: &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Manifest describes paginated, eventually consistent JQL search.
func (*Adapter) Manifest() contract.Manifest {
	return contract.Manifest{
		Engine: domain.EngineAPI, Providers: []string{provider},
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch}, MaxPage: maxPage,
	}
}

type site struct {
	cloud, account, slug string
}

func (s site) webURL() string { return "https://" + s.slug + ".atlassian.net" }
func (s site) rest() string   { return "/ex/jira/" + s.cloud + "/rest/api/3" }

func parseSite(account string) (s site, ok bool) {
	cloud, tail, _ := strings.Cut(account, "/")
	user, slug, _ := strings.Cut(tail, "/")
	if len(cloud) != 36 || !safePart(cloud, "-") || !safePart(user, ":-_") || !validSlug(slug) {
		return s, false
	}
	return site{cloud: cloud, account: user, slug: slug}, true
}

func safePart(value, extra string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune(extra, r)
	})
}

func validSlug(value string) bool {
	return value != "" && len(value) <= 63 && value[0] != '-' && value[len(value)-1] != '-' &&
		!strings.ContainsFunc(value, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
		})
}

// URLPrefixes admits issue links only on the configured Jira Cloud site.
func (*Adapter) URLPrefixes(src contract.Source) []string {
	s, ok := parseSite(src.Account)
	if !ok {
		return nil
	}
	return []string{s.webURL() + "/browse/"}
}

// Acquire reads one page of the configured issue query.
func (a *Adapter) Acquire(ctx context.Context, req contract.Request) (contract.Page, error) {
	return a.read(ctx, req)
}

func (a *Adapter) read(ctx context.Context, req contract.Request) (contract.Page, error) {
	s, err := check(req)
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
	if err := a.verify(ctx, token, s); err != nil {
		return contract.Page{}, err
	}
	return a.issues(ctx, token, req, s)
}

func check(req contract.Request) (site, error) {
	if err := req.Check(); err != nil {
		return site{}, contract.Fail(contract.ClassMalformed, err)
	}
	parsed, ok := parseSite(req.Source.Account)
	if !ok || req.Limit > maxPage || req.Source.Provider != provider || req.Access.Host != "local" ||
		req.Access.Engine != domain.EngineAPI || req.Access.Capability != domain.CapabilitySearch ||
		strings.TrimSpace(req.Source.Resource) == "" {
		return site{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Jira site, JQL query or page size"))
	}
	if req.Source.Account != req.Access.Identity {
		return site{}, contract.Fail(contract.ClassAccessDenied, errors.New("the Jira profile serves another account"))
	}
	return parsed, nil
}

func (a *Adapter) verify(ctx context.Context, token contract.Secret, selected site) error {
	var accessible []struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := a.get(ctx, token, "/oauth/token/accessible-resources", nil, &accessible); err != nil {
		return err
	}
	for i := range accessible {
		if accessible[i].ID == selected.cloud && strings.TrimSuffix(accessible[i].URL, "/") == selected.webURL() {
			return a.verifyUser(ctx, token, selected)
		}
	}
	return contract.Fail(contract.ClassAccessDenied, errors.New("the OAuth token cannot read the configured Jira site"))
}

func (a *Adapter) verifyUser(ctx context.Context, token contract.Secret, selected site) error {
	var user person
	if err := a.get(ctx, token, selected.rest()+"/myself", nil, &user); err != nil {
		return err
	}
	if user.ID != selected.account {
		return contract.Fail(contract.ClassAccessDenied, errors.New("the OAuth token belongs to another Atlassian account"))
	}
	return nil
}

func (a *Adapter) issues(ctx context.Context, token contract.Secret, req contract.Request, selected site) (contract.Page, error) {
	params := url.Values{
		"jql": {req.Source.Resource}, "maxResults": {strconv.Itoa(req.Limit)}, "expand": {"changelog"},
		"fields": {"summary,description,status,assignee,reporter,duedate,updated,created,comment"},
	}
	if req.Cursor != "" {
		params.Set("nextPageToken", string(req.Cursor))
	}
	var out struct {
		Issues []issue `json:"issues"`
		Next   string  `json:"nextPageToken"`
		IsLast *bool   `json:"isLast"`
	}
	if err := a.get(ctx, token, selected.rest()+"/search/jql", params, &out); err != nil {
		if req.Cursor != "" && errors.Is(err, errBadRequest) {
			return contract.Page{}, contract.Fail(contract.ClassCursorExpired, errors.New("the Jira page token was rejected"))
		}
		return contract.Page{}, err
	}
	if out.Issues == nil || len(out.Issues) > req.Limit || out.Next != "" && out.Next == string(req.Cursor) {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Jira issue page"))
	}
	page := contract.Page{
		Next: contract.Cursor(out.Next), More: out.Next != "", Truncated: out.IsLast != nil && !*out.IsLast && out.Next == "",
		Usage: contract.Usage{Requests: 3, InputTokens: contract.Exactly(0), OutputTokens: contract.Exactly(0)},
	}
	if err := a.collectIssueEvidence(ctx, token, req, selected, out.Issues, &page); err != nil {
		return contract.Page{}, err
	}
	return page, nil
}

func (a *Adapter) collectIssueEvidence(
	ctx context.Context, token contract.Secret, req contract.Request, selected site, issues []issue, page *contract.Page,
) error {
	commentBudget := maxCommentRequests
	for i := range issues {
		issue := &issues[i]
		item, ok := issue.item(selected)
		if !ok {
			page.Skipped = append(page.Skipped, contract.Skipped{})
			continue
		}
		if item.UpdatedAt.Before(req.Since) || item.UpdatedAt.After(req.Until) {
			continue
		}
		updated, err := a.completeComments(ctx, token, selected, issue, item, &commentBudget)
		if err != nil {
			return err
		}
		count := len(issue.Fields.Comments.Comments)
		page.Truncated = page.Truncated || issue.Fields.Comments.Total > count || count > maxComments
		// The assignee comes first. If every comment has a different author,
		// retain all the text and report that the participant list was cut.
		if len(updated.Participants) > contract.MaxParticipants {
			updated.Participants = updated.Participants[:contract.MaxParticipants]
			page.Truncated = true
		}
		page.Items = append(page.Items, updated)
	}
	page.Usage.Requests += maxCommentRequests - commentBudget
	return nil
}
