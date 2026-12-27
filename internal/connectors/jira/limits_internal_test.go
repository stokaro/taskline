package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func TestSiteAndIssueNamesAreBounded(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{
		"": false, "a": true, "az-09": true, strings.Repeat("z", 63): true, strings.Repeat("z", 64): false,
		"-a": false, "a-": false, "a`b": false, "a{b": false, "a/b": false, "a:b": false, "A": false, "a_b": false,
	} {
		qt.Check(t, validSlug(value), qt.Equals, want, qt.Commentf("site %q", value))
	}
	for value, want := range map[string]bool{
		"": false, "AZaz09": true, "_": true, strings.Repeat("a", 128): true, strings.Repeat("a", 129): false,
		"@": false, "[": false, "`": false, "{": false, "/": false, ":": false,
	} {
		qt.Check(t, safePart(value, "_"), qt.Equals, want, qt.Commentf("name %q", value))
	}
	for key, want := range map[string]bool{
		"WORK-1": true, "WORK-81": true, "WORK_2-81": true, "WORK-0": false, "WORK-081": false, "WORK-": false, "WORK": false,
		"-81": false, "WORK-+1": false,
	} {
		qt.Check(t, issueKey(key), qt.Equals, want, qt.Commentf("issue %q", key))
	}
}

func TestJiraRefusesAnotherSource(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*contract.Request)
		class  contract.Class
	}{
		"the largest page":   {func(r *contract.Request) { r.Limit = maxPage }, ""},
		"a larger page":      {func(r *contract.Request) { r.Limit = maxPage + 1 }, contract.ClassMalformed},
		"another provider":   {func(r *contract.Request) { r.Source.Provider = "slack" }, contract.ClassMalformed},
		"another engine":     {func(r *contract.Request) { r.Access.Engine = domain.EngineMCP }, contract.ClassMalformed},
		"another host":       {func(r *contract.Request) { r.Access.Host = "studio" }, contract.ClassMalformed},
		"another capability": {func(r *contract.Request) { r.Access.Capability = domain.CapabilityDelta }, contract.ClassMalformed},
		"a short cloud ID":   {func(r *contract.Request) { r.Source.Account = "cloud/user/northwind" }, contract.ClassMalformed},
		"another account":    {func(r *contract.Request) { r.Access.Identity = cloudID + "/other/northwind" }, contract.ClassAccessDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request(t)
			tc.change(&req)
			_, err := check(req)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
		})
	}
}

// jiraPage serves the site, the user and then body as the search page. A
// read of an issue's comments fails the test.
func jiraPage(t *testing.T, req contract.Request, body string) (contract.Page, error) {
	t.Helper()
	return New(fixtureSecret{}, fixtureTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/oauth/token/accessible-resources":
			return reply(http.StatusOK, resource)
		case strings.HasSuffix(r.URL.Path, "/myself"):
			return reply(http.StatusOK, `{"accountId":"`+accountID+`"}`)
		}
		qt.Check(t, strings.HasSuffix(r.URL.Path, "/search/jql"), qt.IsTrue, qt.Commentf("read %s", r.URL.Path))
		return reply(http.StatusOK, body)
	})).read(t.Context(), req)
}

// someComments are n comments numbered from first.
func someComments(first, n int) []issueComment {
	var out []issueComment
	for i := range n {
		out = append(out, issueComment{ID: strconv.Itoa(first + i), Body: adf{Type: "text", Text: "Comment " + strconv.Itoa(first+i)}})
	}
	return out
}

// issueWith is an issue as the search returns it, with n of its total
// comments.
func issueWith(t *testing.T, total, n int) string {
	t.Helper()
	comments, err := json.Marshal(issueComments{Total: total, Comments: someComments(1, n)})
	qt.Assert(t, err, qt.IsNil)
	return `{"key":"WORK-81","id":"404981","fields":{"updated":"2026-11-29T14:30:00.000+0000","comment":` + string(comments) + `}}`
}

func TestJiraPagesStayWithinTheirBounds(t *testing.T) {
	t.Parallel()
	one := issueWith(t, 0, 0)
	two := `"issues":[` + one + `,` + one + `]`
	for name, tc := range map[string]struct {
		body            string
		items           int
		more, truncated bool
		class           contract.Class
	}{
		"a full page":                  {`{` + two + `}`, 2, false, false, ""},
		"the last page":                {`{"isLast":true,` + two + `}`, 2, false, false, ""},
		"a page with another":          {`{"isLast":false,"nextPageToken":"next",` + two + `}`, 2, true, false, ""},
		"more pages without a token":   {`{"isLast":false,` + two + `}`, 2, false, true, ""},
		"more issues than asked":       {`{"issues":[` + one + `,` + one + `,` + one + `]}`, 0, false, false, contract.ClassMalformed},
		"the token it was given":       {`{"nextPageToken":"saved",` + two + `}`, 0, false, false, contract.ClassMalformed},
		"no issues":                    {`{}`, 0, false, false, contract.ClassMalformed},
		"the longest body":             {pad(`{`+two+`}`, maxBody), 2, false, false, ""},
		"a body over the limit":        {pad(`{`+two+`}`, maxBody+1), 0, false, false, contract.ClassMalformed},
		"as many comments as it takes": {`{"issues":[` + issueWith(t, maxComments, maxComments) + `]}`, 1, false, false, ""},
		"more comments than it takes":  {`{"issues":[` + issueWith(t, maxComments+1, maxComments+1) + `]}`, 1, false, true, ""},
		"comments it leaves out":       {`{"issues":[` + issueWith(t, maxComments+1, maxComments) + `]}`, 1, false, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request(t)
			req.Limit, req.Cursor = 2, "saved"
			page, err := jiraPage(t, req, tc.body)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			qt.Assert(t, page.Items, qt.HasLen, tc.items)
			qt.Assert(t, []bool{page.More, page.Truncated}, qt.DeepEquals, []bool{tc.more, tc.truncated})
			for i := range page.Items {
				qt.Assert(t, page.Items[i].BodyTruncated, qt.Equals, strings.Contains(name, "comments") && tc.truncated)
			}
		})
	}
}

// pad fills a JSON body up to size bytes.
func pad(body string, size int) string { return body + strings.Repeat(" ", size-len(body)) }

// TestJiraKeepsTheFullerComments compares the comments a search returned
// with those the issue's own endpoint does.
func TestJiraKeepsTheFullerComments(t *testing.T) {
	t.Parallel()
	const embedded = 2
	for name, tc := range map[string]struct {
		fetched, total int
		replaced       bool
	}{
		"fewer, and more to come":    {1, 5, false},
		"fewer, since some are gone": {1, 1, true},
		"none, since all are gone":   {0, 0, true},
		"as many, of more":           {2, 5, true},
		"more":                       {3, 5, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			a := New(fixtureSecret{}, fixtureTransport(func(*http.Request) (*http.Response, error) {
				reads++
				body, err := json.Marshal(map[string]any{"startAt": 0, "total": tc.total, "comments": someComments(7, tc.fetched)})
				qt.Check(t, err, qt.IsNil)
				return reply(http.StatusOK, string(body))
			}))
			read := &issue{ID: "404981", Key: "WORK-81"}
			read.Fields.Updated = "2026-11-29T14:30:00.000+0000"
			read.Fields.Comments = issueComments{Total: 5, Comments: someComments(1, embedded)}
			where := site{cloud: cloudID, account: accountID, slug: "northwind"}
			base, ok := read.item(where)
			qt.Assert(t, ok, qt.IsTrue)
			budget := 1
			got, err := a.completeComments(t.Context(), contract.NewSecret([]byte("synthetic")), where, read, base, &budget)
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, []int{reads, budget}, qt.DeepEquals, []int{1, 0})
			qt.Assert(t, got.Version != base.Version, qt.Equals, tc.replaced)
			qt.Assert(t, strings.Contains(got.Body, "Comment 1"), qt.Equals, !tc.replaced)
		})
	}
}

// TestJiraReadsNoMoreCommentsThanItTakes: the page asks for exactly the
// comments the item can hold, and no empty page follows.
func TestJiraReadsNoMoreCommentsThanItTakes(t *testing.T) {
	t.Parallel()
	reads := 0
	a := New(fixtureSecret{}, fixtureTransport(func(r *http.Request) (*http.Response, error) {
		reads++
		qt.Check(t, r.URL.Query().Get("maxResults"), qt.Equals, strconv.Itoa(maxComments))
		body, err := json.Marshal(map[string]any{"startAt": 0, "total": maxComments + 5, "comments": someComments(1, maxComments)})
		qt.Check(t, err, qt.IsNil)
		return reply(http.StatusOK, string(body))
	}))
	budget := maxCommentRequests
	got, err := a.issueComments(t.Context(), contract.NewSecret([]byte("synthetic")), site{cloud: cloudID}, "404981", &budget)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, []int{reads, budget, len(got.Comments), got.Total}, qt.DeepEquals,
		[]int{1, maxCommentRequests - 1, maxComments, maxComments + 5})
	zero, five := 0, 5
	for name, page := range map[string]commentPage{
		"no start": {Total: &five}, "no total": {Start: &zero}, "another start": {Start: &five, Total: &five},
		"more than there are":     {Start: &zero, Total: &five, Comments: someComments(1, 6)},
		"more than were asked":    {Start: &zero, Total: &five, Comments: someComments(1, 5)},
		"a comment it had":        {Start: &zero, Total: &five, Comments: someComments(9, 1)},
		"an ID that is no number": {Start: &zero, Total: &five, Comments: []issueComment{{ID: "first"}}},
	} {
		err := page.check(0, 4, map[string]bool{"9": true})
		qt.Check(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed, qt.Commentf("%s", name))
	}
	qt.Assert(t, commentPage{Start: &zero, Total: &five, Comments: someComments(1, 4)}.check(0, 4, map[string]bool{}), qt.IsNil)
	three := 3
	last := commentPage{Start: &three, Total: &five, Comments: someComments(4, 2)}
	qt.Assert(t, last.check(three, 2, map[string]bool{}), qt.IsNil)
	last.Comments = someComments(4, 3)
	qt.Assert(t, contract.ClassOf(last.check(three, 3, map[string]bool{})), qt.Equals, contract.ClassMalformed)
}

func TestJiraDocumentsAreBounded(t *testing.T) {
	t.Parallel()
	nested := func(depth int) *adf {
		n := adf{Type: "text", Text: "deep"}
		for range depth {
			n = adf{Type: "doc", Content: []adf{n}}
		}
		return &n
	}
	read := func(n *adf) (string, bool) {
		w := adfText{}
		w.add(n, 0)
		return w.String(), w.truncated
	}
	for depth, whole := range map[int]bool{0: true, 24: true, 25: false} {
		text, truncated := read(nested(depth))
		qt.Check(t, []any{text == "deep", truncated}, qt.DeepEquals, []any{whole, !whole}, qt.Commentf("depth %d", depth))
	}
	for size, whole := range map[int]bool{4*contract.MaxBodyLength - 1: true, 4 * contract.MaxBodyLength: false} {
		text, truncated := read(&adf{Type: "doc", Content: []adf{
			{Type: "text", Text: strings.Repeat("a", size)}, {Type: "text", Text: "b"},
		}})
		qt.Check(t, []any{strings.HasSuffix(text, "b"), truncated}, qt.DeepEquals, []any{whole, !whole}, qt.Commentf("%d bytes", size))
	}
	text, truncated := read(&adf{Type: "doc", Content: []adf{
		{Type: "paragraph", Content: []adf{{Type: "text", Text: "one"}, {Type: "hardBreak"}, {Type: "text", Text: "two"}}},
		{Type: "mediaSingle"},
	}})
	qt.Assert(t, []any{text, truncated}, qt.DeepEquals, []any{"one\ntwo\n", true})
}

func TestJiraFailuresAreClassified(t *testing.T) {
	t.Parallel()
	limited := http.Header{"Retry-After": {"30"}}
	for status, want := range map[int]contract.Class{
		http.StatusTooManyRequests: contract.ClassRateLimited, http.StatusUnauthorized: contract.ClassNeedsUserAction,
		http.StatusForbidden: contract.ClassAccessDenied, http.StatusNotFound: contract.ClassAccessDenied,
		http.StatusMultipleChoices: contract.ClassAccessDenied, http.StatusPermanentRedirect: contract.ClassAccessDenied,
		http.StatusBadRequest: contract.ClassMalformed, http.StatusTeapot: contract.ClassMalformed,
		http.StatusAccepted: contract.ClassMalformed, http.StatusInternalServerError: contract.ClassTransient,
		http.StatusBadGateway: contract.ClassTransient,
	} {
		err := responseError(&http.Response{StatusCode: status, Header: limited})
		qt.Check(t, contract.ClassOf(err), qt.Equals, want, qt.Commentf("HTTP %d", status))
		wait, _ := contract.RetryAfter(err)
		qt.Check(t, wait.Seconds() == 30, qt.Equals, want == contract.ClassRateLimited, qt.Commentf("HTTP %d", status))
	}
	run := func(ctx context.Context, tr fixtureTransport) error {
		_, err := New(fixtureSecret{}, tr).read(ctx, request(t))
		return err
	}
	lost := func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }
	qt.Assert(t, contract.ClassOf(run(t.Context(), lost)), qt.Equals, contract.ClassTransient)
	ctx, cancel := context.WithCancel(t.Context())
	qt.Assert(t, run(ctx, func(*http.Request) (*http.Response, error) {
		cancel()
		return nil, io.ErrUnexpectedEOF
	}), qt.ErrorIs, context.Canceled)
	other := fmt.Sprintf(`[{"id":%q,"url":"https://acme.atlassian.net"}]`, cloudID)
	for _, sites := range []string{`[]`, other} {
		err := run(t.Context(), func(*http.Request) (*http.Response, error) { return reply(http.StatusOK, sites) })
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	}
}

func TestCallsHaveADeadline(t *testing.T) {
	t.Parallel()
	qt.Assert(t, New(nil, nil).client.Timeout, qt.Equals, 20*time.Second)
}

func TestExternalIssueLinksStayOnTheSelectedSite(t *testing.T) {
	t.Parallel()
	src := contract.Source{Account: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee/user/acme"}
	const prefix = "https://acme.atlassian.net/browse/"
	const issue = prefix + "PLAN-7"
	qt.Assert(t, MatchesIssueLink(src, "42", issue), qt.IsTrue)
	for _, id := range []string{"", "0", "042", "PLAN-7", "-2", "18446744073709551616"} {
		qt.Check(t, MatchesIssueLink(src, id, issue), qt.IsFalse)
	}
	for _, link := range []string{prefix, prefix + "PLAN", issue + "?q=1", issue + "/other", "https://other.atlassian.net/browse/PLAN-7"} {
		qt.Check(t, MatchesIssueLink(src, "42", link), qt.IsFalse)
	}
}
