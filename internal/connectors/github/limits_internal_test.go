package github

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func gitHubRequest(t *testing.T) contract.Request {
	t.Helper()
	id, err := domain.ParseSourceConnectionID("4c1f0f0e-6c1b-4b43-9d0c-0d3f6a0f9b51")
	qt.Assert(t, err, qt.IsNil)
	start := time.Date(2026, time.November, 29, 14, 0, 0, 0, time.UTC)
	return contract.Request{
		Source: contract.Source{Connection: id, Provider: provider, Account: "1", Resource: "northwind/desk"},
		Access: contract.Access{Engine: domain.EngineAPI, Host: "local", Identity: "1", Capability: domain.CapabilitySearch},
		Limit:  2, Since: start, Until: start.Add(time.Hour),
	}
}

func TestGitHubNamesAreBounded(t *testing.T) {
	t.Parallel()
	owner, name := strings.Repeat("o", 39), strings.Repeat("n", 100)
	for repo, want := range map[string]bool{
		owner + "/" + name: true, owner + "o/" + name: false, owner + "/" + name + "n": false, "northwind": false,
		"northwind/": false, "/desk": false, "northwind/..": false, "northwind/desk?": false, "a-b/c_d.e": true,
	} {
		qt.Check(t, validRepo(repo), qt.Equals, want, qt.Commentf("repository %q", repo))
	}
	for scope, want := range map[string]bool{
		"northwind/desk": true, "northwind/desk?actor=" + owner: true, "northwind/desk?actor=" + owner + "o": false,
		"northwind/desk?": false, "northwind/desk?actor=": false, "northwind/desk?actor=a&actor=b": false,
		"northwind/desk?actor=a/b": false, "northwind/desk?event=pull_request": true, "northwind/desk?event=push": false,
		"northwind/desk?event=review_request": false, "northwind/desk?event=review_request&actor=dev": true,
		"northwind/desk?state=open": false,
	} {
		_, ok := parseScope(scope)
		qt.Check(t, ok, qt.Equals, want, qt.Commentf("scope %q", scope))
	}
	for tag, want := range map[string]bool{
		`""`: true, `"`: false, ``: false, `W/""`: true, `W/"`: false, `"!~"`: true, `" "`: false, "\"\x7f\"": false, `"a"b"`: false,
		`"abc`: false, `abc"`: false, `"` + strings.Repeat("a", 254) + `"`: true, `"` + strings.Repeat("a", 255) + `"`: false,
	} {
		qt.Check(t, validTag(tag), qt.Equals, want, qt.Commentf("tag %q", tag))
	}
}

func TestGitHubRefusesAnotherSource(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*contract.Request)
		page   int
		class  contract.Class
	}{
		"the largest page":   {func(r *contract.Request) { r.Limit = maxPage }, 1, ""},
		"a larger page":      {func(r *contract.Request) { r.Limit = maxPage + 1 }, 0, contract.ClassMalformed},
		"another provider":   {func(r *contract.Request) { r.Source.Provider = "slack" }, 0, contract.ClassMalformed},
		"another engine":     {func(r *contract.Request) { r.Access.Engine = domain.EngineMCP }, 0, contract.ClassMalformed},
		"another host":       {func(r *contract.Request) { r.Access.Host = "studio" }, 0, contract.ClassMalformed},
		"another capability": {func(r *contract.Request) { r.Access.Capability = domain.CapabilityDelta }, 0, contract.ClassMalformed},
		"the second page":    {func(r *contract.Request) { r.Cursor = "2" }, 2, ""},
		"the first page":     {func(r *contract.Request) { r.Cursor = "1" }, 0, contract.ClassCursorExpired},
		"a padded page":      {func(r *contract.Request) { r.Cursor = "02" }, 0, contract.ClassCursorExpired},
		"another cursor":     {func(r *contract.Request) { r.Cursor = "next" }, 0, contract.ClassCursorExpired},
	} {
		req := gitHubRequest(t)
		tc.change(&req)
		pos, err := readPosition(req, repositoryScope{})
		qt.Check(t, contract.ClassOf(err), qt.Equals, tc.class, qt.Commentf("%s", name))
		qt.Check(t, pos.page, qt.Equals, tc.page, qt.Commentf("%s", name))
	}
}

type gitHubTransport func(*http.Request) (*http.Response, error)

func (f gitHubTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// gitHubAnswer is an adapter whose every request gets body.
func gitHubAnswer(body string) *Adapter {
	return New(nil, gitHubTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
}

func TestGitHubAccountsAreNumbered(t *testing.T) {
	t.Parallel()
	token := contract.NewSecret([]byte("synthetic"))
	for name, tc := range map[string]struct {
		account, identity, body string
		class                   contract.Class
	}{
		"the first account": {"1", "1", `{"id":1}`, ""},
		"no account":        {"0", "0", `{"id":0}`, contract.ClassAccessDenied},
		"another account":   {"1", "1", `{"id":2}`, contract.ClassAccessDenied},
		"another profile":   {"1", "2", `{"id":1}`, contract.ClassAccessDenied},
	} {
		req := gitHubRequest(t)
		req.Source.Account, req.Access.Identity = tc.account, tc.identity
		err := gitHubAnswer(tc.body).verifyAccount(t.Context(), token, req)
		qt.Check(t, contract.ClassOf(err), qt.Equals, tc.class, qt.Commentf("%s", name))
	}
	selected := repositoryScope{repo: "northwind/desk", actor: "Dev", event: reviewKind}
	for name, tc := range map[string]struct {
		body     string
		included bool
		class    contract.Class
	}{
		"the first account": {`{"users":[{"id":1,"login":"dev"}]}`, true, ""},
		"no account":        {`{"users":[{"id":0,"login":"dev"}]}`, false, contract.ClassMalformed},
		"another reviewer":  {`{"users":[{"id":0,"login":"desk"}]}`, false, ""},
		"no reviewers":      {`{}`, false, contract.ClassMalformed},
	} {
		item := contract.Item{ExternalID: "PR_1"}
		included, err := gitHubAnswer(tc.body).readReviewRequest(t.Context(), token, selected, 7, &item)
		qt.Check(t, contract.ClassOf(err), qt.Equals, tc.class, qt.Commentf("%s", name))
		qt.Check(t, []bool{included, item.Kind == reviewKind}, qt.DeepEquals, []bool{tc.included, tc.included}, qt.Commentf("%s", name))
	}
}

func TestGitHubScopesTellIssuesFromPullRequests(t *testing.T) {
	t.Parallel()
	row := func(pull bool, state string) *issue {
		r := &issue{State: state, Author: user{Login: "dev"}}
		if pull {
			r.PullRequest = &struct{}{}
		}
		return r
	}
	for _, tc := range []struct {
		event                       string
		issue, openPull, closedPull bool
	}{
		{"", true, true, true}, {issueKind, true, false, false}, {pullKind, false, true, true}, {reviewKind, false, true, false},
	} {
		s := repositoryScope{event: tc.event}
		qt.Check(t, []bool{s.includes(row(false, "open")), s.includes(row(true, "open")), s.includes(row(true, "closed"))},
			qt.DeepEquals, []bool{tc.issue, tc.openPull, tc.closedPull}, qt.Commentf("event %q", tc.event))
	}
}

func TestGitHubResponsesAreBounded(t *testing.T) {
	t.Parallel()
	pad := func(size int) io.Reader { return strings.NewReader("[]" + strings.Repeat(" ", size-2)) }
	var out []issue
	qt.Assert(t, decodeResponse(pad(maxResponseBytes), &out), qt.IsNil)
	qt.Assert(t, contract.ClassOf(decodeResponse(pad(maxResponseBytes+1), &out)), qt.Equals, contract.ClassMalformed)
	qt.Assert(t, contract.ClassOf(decodeResponse(strings.NewReader("<html>"), &out)), qt.Equals, contract.ClassMalformed)

	const path = "/repos/northwind/desk/issues"
	for link, want := range map[string]bool{
		"<https://" + apiHost + path + "?page=2>": true, "<https://" + apiHost + "/repositories/1/issues?page=2>": true,
		"<https://" + apiHost + "/repositories/0/issues?page=2>": false, "<https://" + apiHost + "/repositories/-1/issues>": false,
		"<https://" + apiHost + "/repositories/1/pulls>": false, "<https://" + apiHost + "/repositories/1>": false,
		"<https://" + apiHost + "/user>": false, "<http://" + apiHost + path + ">": false, "<https://example.test" + path + ">": false,
		"https://" + apiHost + path: false, "<https://" + apiHost + path: false,
	} {
		_, ok := parseLink(link, path)
		qt.Check(t, ok, qt.Equals, want, qt.Commentf("link %s", link))
	}
	next := func(page int) []string {
		return []string{"<https://" + apiHost + path + "?" + url.Values{"page": {strconv.Itoa(page)}}.Encode() + `>; rel="next"`}
	}
	for page, want := range map[int]contract.Cursor{1: "", 2: "", 3: "3", 4: ""} {
		cursor, err := nextPage(next(page), path, 2)
		qt.Check(t, cursor, qt.Equals, want, qt.Commentf("page %d", page))
		qt.Check(t, err == nil, qt.Equals, want != "", qt.Commentf("page %d", page))
	}
	_, err := nextPage(append(next(3), next(3)...), path, 2)
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
}

func TestGitHubRetryHint(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.November, 29, 14, 0, 0, 0, time.UTC)
	in := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	for name, tc := range map[string]struct {
		retry, reset, date string
		want               time.Duration
	}{
		"seconds":             {"30", in(time.Minute), now.Format(http.TimeFormat), 30 * time.Second},
		"the reset":           {"", in(time.Minute), now.Format(http.TimeFormat), time.Minute},
		"a reset long away":   {"", in(1000 * time.Hour), now.Format(http.TimeFormat), contract.MaxRetryAfter},
		"a reset gone by":     {"", in(-time.Minute), now.Format(http.TimeFormat), 0},
		"a reset, undated":    {"", in(time.Minute), "", 0},
		"no reset and a date": {"0", "", now.Format(http.TimeFormat), 0},
	} {
		headers := http.Header{}
		headers.Set("Retry-After", tc.retry)
		headers.Set("X-Ratelimit-Reset", tc.reset)
		headers.Set("Date", tc.date)
		qt.Check(t, retryHint(headers), qt.Equals, tc.want, qt.Commentf("%s", name))
	}
}

func TestCallsHaveADeadline(t *testing.T) {
	t.Parallel()
	qt.Assert(t, New(nil, nil).client.Timeout, qt.Equals, 30*time.Second)
}
