package github_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/github"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	connection = "95212cb8-3115-4763-b22e-0c491f138cb2"
	repository = "example-org/platform"
	issuePath  = "/repos/" + repository + "/issues"
	identity   = "{\"id\":314,\"login\":\"example-bot\"}"
)

type tokenStore struct {
	t   *testing.T
	err error
}

func (s tokenStore) Get(_ context.Context, ref string) ([]byte, error) {
	s.t.Helper()
	qt.Assert(s.t, ref, qt.Equals, "connector/"+connection)
	return []byte("synthetic"), s.err
}

func (s tokenStore) Put(context.Context, string, []byte) error {
	s.t.Error("unexpected secret write")
	return contract.ErrSecretUnavailable
}

func (s tokenStore) Delete(context.Context, string) error {
	s.t.Error("unexpected secret delete")
	return contract.ErrSecretUnavailable
}

type transport func(*http.Request) (*http.Response, error)

func (send transport) RoundTrip(r *http.Request) (*http.Response, error) { return send(r) }

func request(t *testing.T) contract.Request {
	t.Helper()
	id, err := domain.ParseSourceConnectionID(connection)
	qt.Assert(t, err, qt.IsNil)
	since := time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)
	return contract.Request{
		Source: contract.Source{Connection: id, Provider: "github", Account: "314", Resource: repository},
		Access: contract.Access{
			Engine: domain.EngineAPI, Host: "local", Identity: "314", Capability: domain.CapabilitySearch,
		},
		Limit: 3, Since: since, Until: since.Add(time.Hour),
	}
}

type fixture struct {
	code int
	head http.Header
	body string
}

func (f fixture) reply(r *http.Request) (*http.Response, error) {
	return &http.Response{Request: r, StatusCode: f.code, Header: f.head, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func verifyGET(t *testing.T, r *http.Request) {
	t.Helper()
	qt.Assert(t, r.Method, qt.Equals, http.MethodGet)
	qt.Assert(t, r.URL.Scheme, qt.Equals, "https")
	qt.Assert(t, r.URL.Host, qt.Equals, "api.github.com")
	qt.Assert(t, r.Header.Get("Authorization") == "Bearer synthetic", qt.IsTrue)
}

func TestAcquirePages(t *testing.T) {
	t.Parallel()
	req := request(t)
	calls := 0
	a := github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
		calls++
		verifyGET(t, r)
		if r.URL.Path == "/user" {
			return (fixture{code: http.StatusOK, body: identity}).reply(r)
		}
		qt.Assert(t, r.URL.Path, qt.Equals, issuePath)
		q := r.URL.Query()
		qt.Assert(t, q.Get("since"), qt.Equals, req.Since.Add(-time.Second).Format(time.RFC3339))
		qt.Assert(t, q.Get("per_page"), qt.Equals, "3")
		qt.Assert(t, q.Get("state"), qt.Equals, "all")
		if q.Get("page") == "1" {
			return (fixture{
				code: http.StatusOK,
				head: http.Header{"Link": {`<https://api.github.com/repositories/123/issues?page=2>; rel="next"`}},
				body: `[` + issueJSON + `,` + foreignJSON + `,` + futureJSON + `]`,
			}).reply(r)
		}
		qt.Assert(t, q.Get("page"), qt.Equals, "2")
		return (fixture{code: http.StatusOK, body: `[` + pullJSON + `]`}).reply(r)
	}))
	m := a.Manifest()
	qt.Assert(t, m.Check(), qt.IsNil)
	qt.Assert(t, m.ScanCoverage(domain.CapabilitySearch, contract.ScanSummary{}), qt.Equals, contract.CoveragePartial)

	first, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, first.More, qt.IsTrue)
	qt.Assert(t, first.Next, qt.Equals, contract.Cursor("2"))
	qt.Assert(t, first.Usage.Requests, qt.Equals, 2)
	checked, err := contract.Check(a.URLPrefixes(req.Source), req, first)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Holes, qt.DeepEquals, []contract.Hole{{ExternalID: "I_wrong", Reason: contract.HoleSkipped}})
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	issue := checked.Observations[0]
	qt.Assert(t, issue.Participants, qt.DeepEquals, []contract.Party{{Handle: "reviewer"}})
	qt.Assert(t, issue.URL, qt.Equals, "https://github.com/"+repository+"/issues/1")
	qt.Assert(t, issue.Fingerprint, qt.HasLen, 64)

	req.Cursor = first.Next
	last, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, last.More, qt.IsFalse)
	qt.Assert(t, last.Items, qt.HasLen, 1)
	qt.Assert(t, last.Items[0].Kind, qt.Equals, "pull_request")
	qt.Assert(t, last.Items[0].Status, qt.Equals, contract.StatusDone)
	again, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, again, qt.DeepEquals, last)
	qt.Assert(t, calls, qt.Equals, 6)
}

func TestIssueChangesWithinOneSecond(t *testing.T) {
	t.Parallel()
	req := request(t)
	var row string
	a := github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
		verifyGET(t, r)
		if r.URL.Path == "/user" {
			return (fixture{code: http.StatusOK, body: identity}).reply(r)
		}
		qt.Assert(t, r.URL.Path, qt.Equals, issuePath)
		return (fixture{code: http.StatusOK, body: "[" + row + "]"}).reply(r)
	}))
	read := func(body string) contract.Observation {
		t.Helper()
		row = body
		page, err := a.Acquire(t.Context(), req)
		qt.Assert(t, err, qt.IsNil)
		checked, err := contract.Check(a.URLPrefixes(req.Source), req, page)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, checked.Observations, qt.HasLen, 1)
		return checked.Observations[0]
	}

	const first = `{"id":1,"login":"ada"}`
	const second = `{"id":2,"login":"sam"}`
	assigned := strings.Replace(issueJSON, `{"login":"reviewer"}`, first, 1)
	changed := strings.Replace(assigned, first, second, 1)
	before, after := read(assigned), read(changed)
	qt.Assert(t, before.ExternalID, qt.Equals, after.ExternalID)
	qt.Assert(t, before.UpdatedAt, qt.Equals, after.UpdatedAt)
	qt.Assert(t, before.Version, qt.Not(qt.Equals), after.Version)
	qt.Assert(t, contract.Assignee(before.Attributes), qt.Equals, contract.Party{Handle: "1", Name: "ada"})
	qt.Assert(t, contract.Assignee(after.Attributes), qt.Equals, contract.Party{Handle: "2", Name: "sam"})
	seen := map[string]bool{}
	var known contract.Known
	apply := func(obs contract.Observation) contract.Change {
		known.Seen = seen[obs.Version]
		seen[obs.Version] = true
		var change contract.Change
		known, change = contract.Apply(known, obs)
		return change
	}
	qt.Assert(t, apply(before), qt.Equals, contract.ChangeNew)
	qt.Assert(t, apply(after), qt.Equals, contract.ChangeChanged)
	qt.Assert(t, apply(read(changed)), qt.Equals, contract.ChangeNone)
	qt.Assert(t, apply(read(assigned)), qt.Equals, contract.ChangeNone)
	qt.Assert(t, known.Version, qt.Equals, after.Version)
	qt.Assert(t, apply(read(strings.Replace(changed, `"open"`, `"closed"`, 1))), qt.Equals, contract.ChangeChanged)

	// No single owner can be inferred from several assignees or a login alone.
	both := read(strings.Replace(assigned, first, first+","+second, 1))
	qt.Assert(t, both.Participants, qt.HasLen, 2)
	qt.Assert(t, contract.Assignee(both.Attributes), qt.Equals, contract.Party{})
	qt.Assert(t, contract.Assignee(read(issueJSON).Attributes), qt.Equals, contract.Party{})
}

func TestConditionalReadBindsValidatorToTheSameWindow(t *testing.T) {
	t.Parallel()
	req := request(t)
	const tag = `W/"same-revision"`
	var seen []string
	a := github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
		verifyGET(t, r)
		if r.URL.Path == "/user" {
			qt.Assert(t, r.Header.Get("If-None-Match"), qt.Equals, "")
			return (fixture{code: http.StatusOK, body: identity}).reply(r)
		}
		incoming := r.Header.Get("If-None-Match")
		seen = append(seen, incoming)
		if incoming == tag {
			return (fixture{code: http.StatusNotModified}).reply(r)
		}
		h := make(http.Header)
		h.Set("ETag", tag)
		return (fixture{code: http.StatusOK, head: h, body: "[" + issueJSON + "]"}).reply(r)
	}))
	qt.Assert(t, a.Manifest().Conditional, qt.IsTrue)
	first, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, first.Items, qt.HasLen, 1)
	qt.Assert(t, first.Next, qt.Not(qt.Equals), contract.Cursor(""))
	req.Cursor = first.Next
	again, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, again.NotModified, qt.IsTrue)
	qt.Assert(t, again.Next, qt.Equals, first.Next)
	qt.Assert(t, again.Items, qt.HasLen, 0)
	qt.Assert(t, again.Usage.Requests, qt.Equals, 2)

	// GitHub rounds the wire lower bound to seconds. A subsecond change
	// can still change local filtering and requires a new read.
	req.Since = req.Since.Add(time.Millisecond)
	changed, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, changed.NotModified, qt.IsFalse)
	qt.Assert(t, changed.Next, qt.Not(qt.Equals), first.Next)
	qt.Assert(t, seen, qt.DeepEquals, []string{"", tag, ""})
}

func TestRepositoryActorAndEventFiltersAreExplicit(t *testing.T) {
	t.Parallel()
	req := request(t)
	calls := 0
	a := github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
		calls++
		verifyGET(t, r)
		if r.URL.Path == "/user" {
			return (fixture{code: http.StatusOK, body: identity}).reply(r)
		}
		qt.Assert(t, r.URL.Path, qt.Equals, issuePath)
		qt.Assert(t, r.Header.Get("If-None-Match"), qt.Equals, "")
		return (fixture{
			code: http.StatusOK, head: http.Header{"Etag": {`"filtered"`}},
			body: "[" + issueJSON + "," + pullJSON + "]",
		}).reply(r)
	}))
	req.Source.Resource = repository + "?actor=REVIEWER&event=issue"
	page, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	checked, err := contract.Check(a.URLPrefixes(req.Source), req, page)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	qt.Assert(t, checked.Observations[0].URL, qt.Equals, "https://github.com/"+repository+"/issues/1")

	req.Cursor = page.Next
	req.Source.Resource = repository + "?actor=unrelated&event=issue"
	page, err = a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.Items, qt.HasLen, 0)
	qt.Assert(t, calls, qt.Equals, 4)

	for _, invalid := range []string{"?actor=", "?actor=a&actor=b", "?event=unknown", "?event=review_request", "?host=example.invalid"} {
		req.Source.Resource = repository + invalid
		_, err = a.Acquire(t.Context(), req)
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
	}
	qt.Assert(t, calls, qt.Equals, 4)
}

func TestRequestedReviewerReadsAreBoundedAndKeepTheirOwnIdentity(t *testing.T) {
	t.Parallel()
	req := request(t)
	req.Source.Resource = repository + "?actor=reviewer&event=review_request"
	req.Limit = 30
	reviewCalls := 0
	revoked := false
	a := github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
		verifyGET(t, r)
		qt.Assert(t, r.Header.Get("If-None-Match"), qt.Equals, "")
		switch r.URL.Path {
		case "/user":
			return (fixture{code: http.StatusOK, body: identity}).reply(r)
		case issuePath:
			qt.Assert(t, r.URL.Query().Get("per_page"), qt.Equals, "20")
			open := strings.Replace(pullJSON, `"state":"closed"`, `"state":"open","assignees":[{"id":1,"login":"ada"}]`, 1)
			return (fixture{
				code: http.StatusOK, head: http.Header{"Etag": {`"pull-page"`}},
				body: "[" + issueJSON + "," + open + "]",
			}).reply(r)
		case "/repos/" + repository + "/pulls/2/requested_reviewers":
			reviewCalls++
			if revoked {
				return (fixture{code: http.StatusForbidden}).reply(r)
			}
			return (fixture{
				code: http.StatusOK,
				body: `{"users":[{"id":271,"login":"reviewer"},{"id":102,"login":"another"}],"teams":[]}`,
			}).reply(r)
		default:
			t.Fatalf("unexpected endpoint %s", r.URL.Path)
			return (fixture{code: http.StatusInternalServerError}).reply(r)
		}
	}))
	page, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	checked, err := contract.Check(a.URLPrefixes(req.Source), req, page)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	item := checked.Observations[0]
	qt.Assert(t, strings.HasPrefix(item.ExternalID, "review_request:"), qt.IsTrue)
	qt.Assert(t, item.Kind, qt.Equals, "review_request")
	qt.Assert(t, item.Participants, qt.DeepEquals, []contract.Party{{Handle: "reviewer"}})
	qt.Assert(t, contract.Assignee(item.Attributes), qt.Equals, contract.Party{})
	qt.Assert(t, item.URL, qt.Equals, "https://github.com/"+repository+"/pull/2")
	qt.Assert(t, page.Next, qt.Equals, contract.Cursor(""))
	qt.Assert(t, page.Usage.Requests, qt.Equals, 3)
	second, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, second, qt.DeepEquals, page)
	revoked = true
	_, err = a.Acquire(t.Context(), req)
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	qt.Assert(t, reviewCalls, qt.Equals, 3)
}

func TestConditionalReadKeepsNoValidatorForPendingEvidence(t *testing.T) {
	t.Parallel()
	req := request(t)
	a := github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/user" {
			return (fixture{code: http.StatusOK, body: identity}).reply(r)
		}
		h := make(http.Header)
		h.Set("ETag", `"future"`)
		return (fixture{code: http.StatusOK, head: h, body: "[" + futureJSON + "]"}).reply(r)
	}))
	p, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, p.Next, qt.Equals, contract.Cursor(""))
	qt.Assert(t, p.Items, qt.HasLen, 0)
	req.Until = req.Until.Add(24 * time.Hour)
	p, err = a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, p.Items, qt.HasLen, 1, qt.Commentf("an unchanged representation contains newly eligible evidence"))
}

func TestAcquireStopsBeforeReadingAnUnverifiedRepository(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		source    string
		identity  string
		account   string
		cursor    contract.Cursor
		secretErr error
		class     contract.Class
		calls     int
	}{
		"wrong account": {repository, "315", "315", "", nil, contract.ClassAccessDenied, 1},
		"wrong profile": {repository, "315", "314", "", nil, contract.ClassAccessDenied, 1},
		"missing":       {repository, "314", "314", "", contract.ErrSecretNotFound, contract.ClassNeedsUserAction, 0},
		"traversal":     {"example-org/..", "314", "314", "", nil, contract.ClassMalformed, 0},
		"bad cursor":    {repository, "314", "314", "https://example.org", nil, contract.ClassCursorExpired, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request(t)
			req.Source.Resource, req.Source.Account, req.Access.Identity, req.Cursor = tc.source, tc.account, tc.identity, tc.cursor
			calls := 0
			a := github.New(tokenStore{t: t, err: tc.secretErr}, transport(func(r *http.Request) (*http.Response, error) {
				calls++
				qt.Assert(t, r.URL.Path, qt.Equals, "/user")
				return (fixture{code: http.StatusOK, body: identity}).reply(r)
			}))
			page, err := a.Acquire(t.Context(), req)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			qt.Assert(t, page, qt.DeepEquals, contract.Page{})
			qt.Assert(t, calls, qt.Equals, tc.calls)
		})
	}
}

func TestAcquireFailurePreservesPage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reply fixture
		class contract.Class
		wait  time.Duration
	}{
		"revoked": {fixture{code: http.StatusUnauthorized}, contract.ClassNeedsUserAction, 0},
		"hidden":  {fixture{code: http.StatusNotFound}, contract.ClassAccessDenied, 0},
		"redirect": {fixture{code: http.StatusMovedPermanently, head: http.Header{
			"Location": {"https://example.org/elsewhere"},
		}}, contract.ClassAccessDenied, 0},
		"rate limit": {fixture{code: http.StatusForbidden, head: http.Header{
			"Retry-After": {"45"},
		}}, contract.ClassRateLimited, 45 * time.Second},
		"foreign continuation": {fixture{code: http.StatusOK, body: "[]", head: http.Header{
			"Link": {`<https://example.org/elsewhere?page=2>; rel="next"`},
		}}, contract.ClassMalformed, 0},
		"incomplete JSON": {fixture{code: http.StatusOK, body: "["}, contract.ClassMalformed, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
				verifyGET(t, r)
				if r.URL.Path == "/user" {
					return (fixture{code: http.StatusOK, body: identity}).reply(r)
				}
				qt.Assert(t, r.URL.Path, qt.Equals, issuePath)
				return tc.reply.reply(r)
			}))
			page, err := a.Acquire(t.Context(), request(t))
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			qt.Assert(t, page, qt.DeepEquals, contract.Page{})
			if tc.wait > 0 {
				wait, supplied := contract.RetryAfter(err)
				qt.Assert(t, supplied, qt.IsTrue)
				qt.Assert(t, wait, qt.Equals, tc.wait)
			}
		})
	}
}

const (
	issueJSON = `{"node_id":"I_one","number":1,"title":"Confirm release","html_url":"https://github.com/example-org/platform/issues/1",
		"state":"open","updated_at":"2026-11-28T09:05:00Z","user":{"login":"author"},"assignees":[{"login":"reviewer"}]}`
	pullJSON = `{"node_id":"PR_two","number":2,"title":"Fix release","html_url":"https://github.com/example-org/platform/pull/2",
		"state":"closed","updated_at":"2026-11-28T09:01:00Z","pull_request":{}}`
	foreignJSON = `{"node_id":"I_wrong","number":3,"title":"Other repo","html_url":"https://github.com/example-org/other/issues/3",
		"state":"open","updated_at":"2026-11-28T09:05:00Z"}`
	futureJSON = `{"node_id":"I_future","number":4,"title":"Next scan","html_url":"https://github.com/example-org/platform/issues/4",
		"state":"open","updated_at":"2026-11-28T10:01:00Z"}`
)
