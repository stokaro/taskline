package github_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/github"
)

const (
	discussionScope = repository + "?event=discussion"
	commentScope    = repository + "?event=discussion_comment&number=1"
	discussionURL   = "https://github.com/" + repository + "/discussions/1"
	discussionJSON  = `{"id":"D_one","number":1,"title":"Preview","closed":false,"url":"` + discussionURL + `",
		"author":{"login":"dev"},"body":"I will prepare the preview","createdAt":"2026-11-27T09:00:00Z","updatedAt":"2026-11-28T09:00:00Z"}`
	commentJSON = `{"id":"DC_one","databaseId":1,"discussion":{"id":"D_one","number":1,"title":"Preview"},
		"url":"` + discussionURL + `#discussioncomment-1","author":{"login":"dev"},"body":"I will review it",
		"createdAt":"2026-11-28T09:00:00Z","updatedAt":"2026-11-28T10:00:00Z"}`
	lastInfo = `{"hasNextPage":false}`
)

func discussionsJSON(nodes, info string) string {
	return `{"data":{"repository":{"discussions":{"nodes":[` + nodes + `],"pageInfo":` + info + `}}}}`
}

func commentsJSON(nodes string) string {
	return `{"data":{"repository":{"discussion":{"comments":{"nodes":[` + nodes + `],"pageInfo":` + lastInfo + `}}}}}`
}

type graphRequest struct {
	Query     string `json:"query"`
	Variables struct {
		Owner  string `json:"owner"`
		Name   string `json:"name"`
		Number int    `json:"number"`
		First  int    `json:"first"`
		After  string `json:"after"`
	} `json:"variables"`
}

func discussionAdapter(t *testing.T, reply func(graphRequest) fixture) *github.Adapter {
	t.Helper()
	verified := false
	return github.New(tokenStore{t: t}, transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/user" {
			verifyGET(t, r)
			verified = true
			return (fixture{code: http.StatusOK, body: identity}).reply(r)
		}
		qt.Assert(t, verified, qt.IsTrue)
		verified = false
		qt.Assert(t, r.Method, qt.Equals, http.MethodPost)
		qt.Assert(t, r.URL.String(), qt.Equals, "https://api.github.com/graphql")
		qt.Assert(t, r.Header.Get("Authorization") == "Bearer synthetic", qt.IsTrue)
		qt.Assert(t, r.Header.Get("Content-Type"), qt.Equals, "application/json")
		qt.Assert(t, r.Header.Get("If-None-Match"), qt.Equals, "")
		body, err := io.ReadAll(r.Body)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, r.Body.Close(), qt.IsNil)
		var q graphRequest
		qt.Assert(t, json.Unmarshal(body, &q), qt.IsNil)
		qt.Assert(t, strings.HasPrefix(q.Query, "query "), qt.IsTrue)
		qt.Assert(t, strings.Contains(q.Query, "mutation"), qt.IsFalse)
		qt.Assert(t, q.Variables.Owner+"/"+q.Variables.Name, qt.Equals, repository)
		return reply(q).reply(r)
	}))
}

func TestDiscussionPagesAndReplay(t *testing.T) {
	t.Parallel()
	req := request(t)
	req.Source.Resource = discussionScope + "&actor=DEV"
	row := discussionJSON
	a := discussionAdapter(t, func(q graphRequest) fixture {
		qt.Assert(t, q.Variables.First, qt.Equals, req.Limit)
		qt.Assert(t, q.Variables.Number, qt.Equals, 0)
		qt.Assert(t, strings.Contains(q.Query, "discussions(first: $first, after: $after"), qt.IsTrue)
		if q.Variables.After == "" {
			other := strings.Replace(row, `"dev"`, `"sam"`, 1)
			later := strings.Replace(row, "28T09", "28T11", 1)
			nodes := strings.Join([]string{row, other, later}, ",")
			return fixture{code: http.StatusOK, body: discussionsJSON(nodes, `{"hasNextPage":true,"endCursor":"xyz=="}`)}
		}
		qt.Assert(t, q.Variables.After, qt.Equals, "xyz==")
		before := strings.Replace(row, "28T09", "28T08", 1)
		return fixture{code: http.StatusOK, body: discussionsJSON(before, lastInfo)}
	})
	page, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.More, qt.IsTrue)
	qt.Assert(t, page.Usage.Requests, qt.Equals, 2)
	checked, err := contract.Check(a.URLPrefixes(req.Source), req, page)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	first := checked.Observations[0]
	qt.Assert(t, first.ExternalID, qt.Equals, "D_one")
	qt.Assert(t, first.URL, qt.Equals, discussionURL)
	qt.Assert(t, first.Kind, qt.Equals, "discussion")
	qt.Assert(t, first.Status, qt.Equals, contract.StatusOpen)
	qt.Assert(t, first.Body, qt.Equals, "I will prepare the preview")
	again, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, again, qt.DeepEquals, page)
	row = strings.Replace(row, `"closed":false`, `"closed":true`, 1)
	changed, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, changed.Items[0].ExternalID, qt.Equals, first.ExternalID)
	qt.Assert(t, changed.Items[0].Status, qt.Equals, contract.StatusDone)
	qt.Assert(t, changed.Items[0].Version, qt.Not(qt.Equals), first.Version)
	req.Cursor = page.Next
	last, err := a.Acquire(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, last.More, qt.IsFalse)
	qt.Assert(t, last.Next, qt.Equals, contract.Cursor(""))
	qt.Assert(t, last.Items, qt.HasLen, 0)
	req.Source.Resource = commentScope
	_, err = a.Acquire(t.Context(), req)
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassCursorExpired)
}

func TestDiscussionCommentIdentity(t *testing.T) {
	t.Parallel()
	req := request(t)
	req.Source.Resource, req.Limit = commentScope, 1
	row := commentJSON
	a := discussionAdapter(t, func(q graphRequest) fixture {
		qt.Assert(t, q.Variables.Number, qt.Equals, 1)
		qt.Assert(t, q.Variables.First, qt.Equals, 1)
		qt.Assert(t, strings.Contains(q.Query, "discussion(number: $number)"), qt.IsTrue)
		qt.Assert(t, strings.Contains(q.Query, "comments(first: $first, after: $after)"), qt.IsTrue)
		return fixture{code: http.StatusOK, body: commentsJSON(row)}
	})
	read := func() contract.Observation {
		t.Helper()
		page, err := a.Acquire(t.Context(), req)
		qt.Assert(t, err, qt.IsNil)
		checked, err := contract.Check(a.URLPrefixes(req.Source), req, page)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, checked.Observations, qt.HasLen, 1)
		return checked.Observations[0]
	}
	first := read()
	qt.Assert(t, first.Kind, qt.Equals, "discussion_comment")
	qt.Assert(t, first.Author.Handle, qt.Equals, "dev")
	qt.Assert(t, first.Thread, qt.Equals, "D_one")
	qt.Assert(t, first.URL, qt.Equals, discussionURL+"#discussioncomment-1")
	qt.Assert(t, first.Body, qt.Equals, "I will review it")
	qt.Assert(t, read(), qt.DeepEquals, first)
	row = strings.Replace(row, "will review", "have reviewed", 1)
	changed := read()
	qt.Assert(t, changed.ExternalID, qt.Equals, "DC_one")
	qt.Assert(t, changed.ExternalID, qt.Equals, first.ExternalID)
	qt.Assert(t, changed.Version, qt.Not(qt.Equals), first.Version)
}

func TestDiscussionScopeAndBounds(t *testing.T) {
	t.Parallel()
	req := request(t)
	var body string
	a := discussionAdapter(t, func(graphRequest) fixture { return fixture{code: http.StatusOK, body: body} })
	for _, scope := range []string{
		"?number=1", "?event=issue&number=1", "?event=discussion&number=1", "?event=discussion_comment",
		"?event=discussion_comment&number=0", "?event=discussion_comment&number=01", "?event=discussion_comment&number=2147483648",
	} {
		req.Source.Resource = repository + scope
		_, err := a.Acquire(t.Context(), req)
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed, qt.Commentf("%s", scope))
	}
	req.Source.Resource, req.Limit = discussionScope, 1
	req.Cursor = "2"
	_, err := a.Acquire(t.Context(), req)
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassCursorExpired)
	req.Cursor = ""
	for _, pair := range [][2]string{
		{`"number":1`, `"number":0`},
		{`"id":"D_one"`, `"id":""`},
		{"example-org", "outside"},
		{`"closed":false`, `"closed":null`},
		{`"updatedAt"`, `"absent"`},
		{`"body"`, `"absent"`},
	} {
		body = discussionsJSON(strings.Replace(discussionJSON, pair[0], pair[1], 1), lastInfo)
		page, err := a.Acquire(t.Context(), req)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, page.Skipped, qt.HasLen, 1)
	}
	req.Source.Resource = commentScope
	for _, pair := range [][2]string{
		{`"number":1`, `"number":2`},
		{`"id":"D_one"`, `"id":""`},
		{"example-org", "outside"},
		{`"databaseId":1`, `"databaseId":0`},
	} {
		body = commentsJSON(strings.Replace(commentJSON, pair[0], pair[1], 1))
		page, err := a.Acquire(t.Context(), req)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, page.Skipped, qt.HasLen, 1)
	}
}

func TestDiscussionErrorsDoNotAdvance(t *testing.T) {
	t.Parallel()
	req := request(t)
	req.Source.Resource, req.Limit = discussionScope, 1
	var f fixture
	a := discussionAdapter(t, func(graphRequest) fixture { return f })
	for _, body := range []string{
		`{}`, `{"data":{"repository":null}}`, discussionsJSON("", "{}"), discussionsJSON("", `{"hasNextPage":true}`),
		discussionsJSON(discussionJSON+","+discussionJSON, lastInfo),
	} {
		f = fixture{code: http.StatusOK, body: body}
		_, err := a.Acquire(t.Context(), req)
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
	}
	for fault, class := range map[string]contract.Class{
		"FORBIDDEN": contract.ClassAccessDenied, "NOT_FOUND": contract.ClassAccessDenied, "RATE_LIMITED": contract.ClassRateLimited,
		"INVALID_CURSOR_ARGUMENTS": contract.ClassCursorExpired, "OTHER": contract.ClassTransient,
	} {
		body := `{"errors":[{"type":"` + fault + `"}],` + discussionsJSON(discussionJSON, lastInfo)[1:]
		f = fixture{code: http.StatusOK, body: body}
		page, err := a.Acquire(t.Context(), req)
		qt.Assert(t, contract.ClassOf(err), qt.Equals, class)
		qt.Assert(t, page, qt.DeepEquals, contract.Page{})
	}
	f = fixture{code: http.StatusForbidden}
	_, err := a.Acquire(t.Context(), req)
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
}
