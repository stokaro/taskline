// Package gmail reads a configured mailbox search or label through the Gmail API.
package gmail

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	provider   = "gmail"
	apiHost    = "gmail.googleapis.com"
	mailPrefix = "https://mail.google.com/mail/u/"
	myMailbox  = "/gmail/v1/users/me"
	maxPage    = 25
	maxResults = "maxResults"
)

// Adapter issues read-only requests to Gmail for a single routed account.
type Adapter struct {
	secrets contract.SecretStore
	client  *http.Client
}

// New configures the adapter with scoped secret storage and an optional
// transport for hermetic tests. Redirects cannot carry a mailbox token.
func New(secrets contract.SecretStore, transport http.RoundTripper) *Adapter {
	return &Adapter{secrets: secrets, client: &http.Client{
		Transport: transport,
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Manifest declares selective search and incremental label reads.
func (*Adapter) Manifest() contract.Manifest {
	return contract.Manifest{
		Engine: domain.EngineAPI, Providers: []string{provider},
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch, domain.CapabilityDelta},
		Tombstones:   true, MaxPage: maxPage,
	}
}

// URLPrefixes scopes generated links to the selected mailbox.
func (*Adapter) URLPrefixes(src contract.Source) []string {
	if !mailboxAddress(src.Account) {
		return nil
	}
	return []string{mailPrefix + url.PathEscape(src.Account) + "/"}
}

// Acquire reads one page from the selected mailbox without changing read state.
func (a *Adapter) Acquire(ctx context.Context, req contract.Request) (contract.Page, error) {
	return a.read(ctx, req)
}

func (a *Adapter) read(ctx context.Context, req contract.Request) (contract.Page, error) {
	if err := check(req); err != nil {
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
	profile, err := a.verifyAccount(ctx, token, req.Source.Account)
	if err != nil {
		return contract.Page{}, err
	}
	if req.Access.Capability == domain.CapabilityDelta {
		return a.delta(ctx, token, req, profile.HistoryID)
	}
	return a.messages(ctx, token, req, messageQuery(req), "")
}

func check(req contract.Request) error {
	if err := req.Check(); err != nil {
		return contract.Fail(contract.ClassMalformed, err)
	}
	if req.Source.Provider != provider || req.Access.Engine != domain.EngineAPI || req.Access.Host != "local" ||
		!supportedCapability(req.Access.Capability) || !mailboxAddress(req.Source.Account) ||
		strings.TrimSpace(req.Source.Resource) == "" || req.Limit > maxPage {
		return contract.Fail(contract.ClassMalformed, errors.New("invalid Gmail mailbox, query, capability or page size"))
	}
	if req.Source.Account != req.Access.Identity {
		return contract.Fail(contract.ClassAccessDenied, errors.New("the Gmail profile serves a different account"))
	}
	if req.Access.Capability == domain.CapabilityDelta && !validID(labelID(req.Source.Resource)) {
		return contract.Fail(contract.ClassMalformed, errors.New("the Gmail delta capability requires a label-id: resource"))
	}
	return nil
}

func supportedCapability(c domain.AcquisitionCapability) bool {
	return c == domain.CapabilitySearch || c == domain.CapabilityDelta
}

func mailboxAddress(value string) bool {
	address, err := mail.ParseAddress(value)
	return err == nil && value == address.Address && len(value) <= 254 && !strings.ContainsAny(value, "/\\%?#\t\r\n")
}

type mailboxProfile struct {
	Email     string `json:"emailAddress"`
	HistoryID string `json:"historyId"`
}

func (a *Adapter) verifyAccount(ctx context.Context, token contract.Secret, expected string) (mailboxProfile, error) {
	var profile mailboxProfile
	if err := a.get(ctx, token, myMailbox+"/profile", nil, &profile); err != nil {
		return mailboxProfile{}, err
	}
	if !strings.EqualFold(expected, profile.Email) {
		return mailboxProfile{}, contract.Fail(contract.ClassAccessDenied, errors.New("the Gmail credential belongs to another mailbox"))
	}
	return profile, nil
}

func messageQuery(req contract.Request) url.Values {
	// Gmail treats numeric search boundaries as Unix seconds. Read the
	// inclusive whole-second envelope and filter the exact window in Go.
	query := "(" + req.Source.Resource + ") before:" + strconv.FormatInt(req.Until.Unix()+1, 10)
	if !req.Since.IsZero() {
		query += " after:" + strconv.FormatInt(req.Since.Unix()-1, 10)
	}
	out := url.Values{"q": {query}, maxResults: {strconv.Itoa(req.Limit)}}
	if req.Cursor != "" {
		out.Set("pageToken", string(req.Cursor))
	}
	return out
}

type listing struct {
	Messages []messageRef `json:"messages"`
	Next     string       `json:"nextPageToken"`
}

func (a *Adapter) messages(
	ctx context.Context, token contract.Secret, req contract.Request, query url.Values, label string,
) (contract.Page, error) {
	var listed listing
	if err := a.get(ctx, token, myMailbox+"/messages", query, &listed); err != nil {
		if req.Cursor != "" && errors.Is(err, errInvalidPage) {
			return contract.Page{}, contract.Fail(contract.ClassCursorExpired, errors.New("the Gmail page token expired"))
		}
		return contract.Page{}, err
	}
	if len(listed.Messages) > req.Limit || listed.Next != "" && listed.Next == string(req.Cursor) {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Gmail message page"))
	}
	out := contract.Page{
		Next: contract.Cursor(listed.Next), More: listed.Next != "",
		Usage: contract.Usage{Requests: 2, InputTokens: contract.Exactly(0), OutputTokens: contract.Exactly(0)},
	}
	// Skip only identical references. A conflicting thread for the same
	// ID must still go through the detail response's identity check.
	seen := make(map[messageRef]bool, len(listed.Messages))
	for i, ref := range listed.Messages {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		if err := a.collectMessage(ctx, token, req, &listed.Messages[i], label, &out); err != nil {
			return contract.Page{}, err
		}
	}
	return out, nil
}

func (a *Adapter) collectMessage(
	ctx context.Context, token contract.Secret, req contract.Request, ref *messageRef, label string, out *contract.Page,
) error {
	if !validID(ref.ID) || !validID(ref.Thread) {
		out.Skipped = append(out.Skipped, contract.Skipped{})
		return nil
	}
	out.Usage.Requests++
	item, err := a.detail(ctx, token, req.Source.Account, ref, label)
	if errors.Is(err, errMissing) {
		out.Skipped = append(out.Skipped, contract.Skipped{ExternalID: ref.ID})
		return nil
	}
	if err != nil {
		return err
	}
	if !item.UpdatedAt.Before(req.Since) && (label != "" || !item.UpdatedAt.After(req.Until)) {
		out.Items = append(out.Items, item)
	}
	return nil
}
