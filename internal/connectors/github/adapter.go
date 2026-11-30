// Package github reads issue and pull request evidence from selected
// repositories on GitHub.com.
package github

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
	provider = "github"
	apiHost  = "api.github.com"
	webBase  = "https://github.com/"
	maxPage  = 100
)

// Adapter reads selected repositories using a token scoped to the
// connection. It only uses GET and verifies the token's account before
// requesting repository contents.
type Adapter struct {
	secrets contract.SecretStore
	client  *http.Client
}

// New builds an adapter. Transport may be nil to use the standard HTTP
// transport, or a hermetic transport in a test. Requests have a deadline
// and redirects are returned as responses without following them.
func New(secrets contract.SecretStore, transport http.RoundTripper) *Adapter {
	return &Adapter{secrets: secrets, client: &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Manifest describes bounded, paginated reads by updated time. Offset
// pagination over a changing repository cannot attest complete coverage.
func (*Adapter) Manifest() contract.Manifest {
	return contract.Manifest{
		Engine: domain.EngineAPI, Providers: []string{provider},
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch}, MaxPage: maxPage,
	}
}

// URLPrefixes returns the canonical base of the selected repository.
func (*Adapter) URLPrefixes(src contract.Source) []string {
	if !validRepo(src.Resource) {
		return nil
	}
	return []string{webBase + src.Resource + "/"}
}

// Acquire reads one page, resuming from a page number issued by this
// adapter. The cursor can never replace the configured scope or API host.
func (a *Adapter) Acquire(ctx context.Context, req contract.Request) (contract.Page, error) {
	page, err := pageNumber(req)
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
	if err := a.verifyAccount(ctx, token, req); err != nil {
		return contract.Page{}, err
	}
	return a.issues(ctx, token, req, page)
}

func pageNumber(req contract.Request) (int, error) {
	if err := req.Check(); err != nil {
		return 0, contract.Fail(contract.ClassMalformed, err)
	}
	if req.Source.Provider != provider || req.Access.Engine != domain.EngineAPI || req.Access.Host != "local" ||
		req.Access.Capability != domain.CapabilitySearch || !validRepo(req.Source.Resource) || req.Limit > maxPage {
		return 0, contract.Fail(contract.ClassMalformed, errors.New("invalid GitHub resource, capability or page size"))
	}
	if req.Cursor == "" {
		return 1, nil
	}
	page, err := strconv.Atoi(string(req.Cursor))
	if err != nil || page < 2 || strconv.Itoa(page) != string(req.Cursor) {
		return 0, contract.Fail(contract.ClassCursorExpired, errors.New("invalid GitHub page cursor"))
	}
	return page, nil
}

func validRepo(repo string) bool {
	owner, name, found := strings.Cut(repo, "/")
	return found && len(owner) <= 39 && len(name) <= 100 && validSegment(owner) && validSegment(name)
}

func validSegment(s string) bool {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_."
	return s != "" && s != "." && s != ".." && !strings.ContainsFunc(s, func(r rune) bool {
		return !strings.ContainsRune(alphabet, r)
	})
}

func (a *Adapter) verifyAccount(ctx context.Context, token contract.Secret, req contract.Request) error {
	var account user
	if _, err := a.get(ctx, token, "/user", nil, &account); err != nil {
		return err
	}
	// The stable numeric ID identifies the same account across login
	// changes. The profile and the connection must name that identity.
	if account.ID < 1 || strconv.FormatInt(account.ID, 10) != req.Source.Account || req.Source.Account != req.Access.Identity {
		return contract.Fail(contract.ClassAccessDenied, errors.New("GitHub credential belongs to another account"))
	}
	return nil
}

func (a *Adapter) issues(ctx context.Context, token contract.Secret, req contract.Request, page int) (contract.Page, error) {
	query := url.Values{
		"state": {"all"}, "sort": {"updated"}, "direction": {"desc"},
		"per_page": {strconv.Itoa(req.Limit)}, "page": {strconv.Itoa(page)},
	}
	if !req.Since.IsZero() {
		// The endpoint takes whole seconds and reads strictly after since.
		since := req.Since.UTC().Truncate(time.Second).Add(-time.Second)
		query.Set("since", since.Format(time.RFC3339))
	}
	path := "/repos/" + req.Source.Resource + "/issues"
	var records []issue
	headers, err := a.get(ctx, token, path, query, &records)
	if err != nil {
		return contract.Page{}, err
	}
	if records == nil || len(records) > req.Limit {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("invalid GitHub issue page"))
	}
	next, err := nextPage(headers.Values("Link"), path, page)
	if err != nil {
		return contract.Page{}, err
	}
	out := contract.Page{Next: next, More: next != "", Usage: contract.Usage{
		Requests: 2, InputTokens: contract.Exactly(0), OutputTokens: contract.Exactly(0),
	}}
	for i := range records {
		row := &records[i]
		item, ok := row.item(req.Source.Resource)
		if !ok {
			out.Skipped = append(out.Skipped, contract.Skipped{ExternalID: row.NodeID})
			continue
		}
		if item.UpdatedAt.Before(req.Since) || item.UpdatedAt.After(req.Until) {
			continue
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}
