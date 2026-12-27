// Package slack reads selected channels and threads through the Slack Web API.
package slack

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
	provider = "slack"
	apiHost  = "slack.com"
	maxPage  = 15
)

// Adapter reads only a routed Slack workspace member's selected channels.
type Adapter struct {
	secrets contract.SecretStore
	client  *http.Client
}

// New configures a reader with an optional hermetic transport.
func New(secrets contract.SecretStore, transport http.RoundTripper) *Adapter {
	return &Adapter{secrets: secrets, client: &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Manifest describes bounded history and reply reads with partial coverage.
func (*Adapter) Manifest() contract.Manifest {
	return contract.Manifest{
		Engine: domain.EngineAPI, Providers: []string{provider},
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch}, MaxPage: maxPage, Tombstones: true,
	}
}

type sourceScope struct {
	team, member, slug, channel, thread string
}

func (s sourceScope) workspaceURL() string { return "https://" + s.slug + ".slack.com/" }
func (s sourceScope) linkPrefix() string   { return s.workspaceURL() + "archives/" + s.channel + "/" }

func parseSource(src contract.Source) (s sourceScope, ok bool) {
	team, rest, _ := strings.Cut(src.Account, "/")
	member, slug, _ := strings.Cut(rest, "/")
	channel, thread, hasThread := strings.Cut(src.Resource, "/")
	if !validID(team, "T") || !validID(member, "UW") || !validSlug(slug) || !validID(channel, "CGD") {
		return s, false
	}
	if hasThread {
		if _, valid := timestamp(thread); !valid {
			return s, false
		}
	}
	return sourceScope{team: team, member: member, slug: slug, channel: channel, thread: thread}, true
}

func validID(value, prefixes string) bool {
	if len(value) < 2 || len(value) > 40 || !strings.ContainsRune(prefixes, rune(value[0])) {
		return false
	}
	return !strings.ContainsFunc(value[1:], func(r rune) bool {
		return (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

func validSlug(value string) bool {
	return value != "" && len(value) <= 63 && value[0] != '-' && value[len(value)-1] != '-' &&
		!strings.ContainsFunc(value, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
		})
}

// URLPrefixes limits the canonical message links to the routed workspace
// and channel.
func (*Adapter) URLPrefixes(src contract.Source) []string {
	s, ok := parseSource(src)
	if !ok {
		return nil
	}
	return []string{s.linkPrefix()}
}

// Acquire reads one channel-history or thread page.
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
	return a.messages(ctx, token, req, s)
}

func check(req contract.Request) (sourceScope, error) {
	if err := req.Check(); err != nil {
		return sourceScope{}, contract.Fail(contract.ClassMalformed, err)
	}
	s, ok := parseSource(req.Source)
	if !ok || req.Source.Provider != provider || req.Limit > maxPage || req.Access.Engine != domain.EngineAPI ||
		req.Access.Host != "local" || req.Access.Capability != domain.CapabilitySearch {
		return sourceScope{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Slack account, conversation or page size"))
	}
	if req.Access.Identity != req.Source.Account {
		return sourceScope{}, contract.Fail(contract.ClassAccessDenied, errors.New("the Slack profile serves another account"))
	}
	return s, nil
}

func (a *Adapter) verify(ctx context.Context, token contract.Secret, s sourceScope) error {
	var who struct {
		result

		Team   string `json:"team_id"`
		Member string `json:"user_id"`
		URL    string `json:"url"`
	}
	if err := a.call(ctx, token, http.MethodPost, "auth.test", nil, &who); err != nil {
		return err
	}
	if who.Team != s.team || who.Member != s.member || who.URL != s.workspaceURL() {
		return contract.Fail(contract.ClassAccessDenied, errors.New("the Slack credential belongs to another account or workspace"))
	}
	return nil
}

func pageQuery(req contract.Request, s sourceScope) (string, url.Values) {
	q := url.Values{
		"channel": {s.channel}, "limit": {strconv.Itoa(req.Limit)}, "inclusive": {"true"},
		"latest": {strconv.FormatInt(req.Until.Unix()+1, 10)},
	}
	// Replies are filtered by creation time on the wire. Revisit the selected
	// thread under the ordinary page budget to catch edits of older replies.
	if s.thread == "" && !req.Since.IsZero() {
		q.Set("oldest", strconv.FormatInt(req.Since.Unix(), 10))
	}
	if req.Cursor != "" {
		q.Set("cursor", string(req.Cursor))
	}
	if s.thread != "" {
		q.Set("ts", s.thread)
		return "conversations.replies", q
	}
	return "conversations.history", q
}

func (a *Adapter) messages(ctx context.Context, token contract.Secret, req contract.Request, s sourceScope) (contract.Page, error) {
	method, params := pageQuery(req, s)
	var batch struct {
		result

		Messages []message `json:"messages"`
		HasMore  bool      `json:"has_more"`
		Meta     struct {
			Next string `json:"next_cursor"`
		} `json:"response_metadata"`
	}
	if err := a.call(ctx, token, http.MethodGet, method, params, &batch); err != nil {
		return contract.Page{}, err
	}
	next := contract.Cursor(strings.TrimSpace(batch.Meta.Next))
	if batch.Messages == nil || len(batch.Messages) > req.Limit || next != "" && next == req.Cursor {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Slack message page"))
	}
	out := contract.Page{
		Next: next, More: next != "", Truncated: batch.HasMore && next == "",
		Usage: contract.Usage{Requests: 2, InputTokens: contract.Exactly(0), OutputTokens: contract.Exactly(0)},
	}
	for i := range batch.Messages {
		item, ok := batch.Messages[i].item(s)
		if !ok {
			out.Skipped = append(out.Skipped, contract.Skipped{})
			continue
		}
		if !item.UpdatedAt.Before(req.Since) && !item.UpdatedAt.After(req.Until) {
			out.Items = append(out.Items, item)
		}
	}
	return out, nil
}
