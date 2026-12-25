package linear

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func TestWorkspaceKeysAreBounded(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{
		"": false, "a": true, "az-09": true, strings.Repeat("z", 63): true, strings.Repeat("z", 64): false,
		"-a": false, "a-": false, "a`b": false, "a{b": false, "a/b": false, "a:b": false, "A": false, "a_b": false,
	} {
		qt.Check(t, validSlug(value), qt.Equals, want, qt.Commentf("workspace %q", value))
	}
	for value, want := range map[string]bool{
		teamID: true, strings.ToUpper(teamID): false, "00000000-0000-0000-0000-000000000000": false, "team": false,
	} {
		qt.Check(t, canonicalUUID(value), qt.Equals, want, qt.Commentf("ID %q", value))
	}
}

func TestLinearRefusesAnotherSource(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*contract.Request)
		class  contract.Class
	}{
		"a project":          {func(r *contract.Request) { r.Source.Resource = "project/" + teamID }, ""},
		"an assignee":        {func(r *contract.Request) { r.Source.Resource = "assignee/" + teamID }, ""},
		"a label":            {func(r *contract.Request) { r.Source.Resource = "label/" + teamID }, contract.ClassMalformed},
		"a team by name":     {func(r *contract.Request) { r.Source.Resource = "team/desk" }, contract.ClassMalformed},
		"the largest page":   {func(r *contract.Request) { r.Limit = maxPage }, ""},
		"a larger page":      {func(r *contract.Request) { r.Limit = maxPage + 1 }, contract.ClassMalformed},
		"another provider":   {func(r *contract.Request) { r.Source.Provider = "slack" }, contract.ClassMalformed},
		"another engine":     {func(r *contract.Request) { r.Access.Engine = domain.EngineMCP }, contract.ClassMalformed},
		"another host":       {func(r *contract.Request) { r.Access.Host = "studio" }, contract.ClassMalformed},
		"another capability": {func(r *contract.Request) { r.Access.Capability = domain.CapabilityDelta }, contract.ClassMalformed},
		"an invalid account": {func(r *contract.Request) { r.Source.Account = workspaceID + "/" + viewerID }, contract.ClassMalformed},
		"another account": {func(r *contract.Request) {
			r.Access.Identity = workspaceID + "/" + teamID + "/northwind"
		}, contract.ClassAccessDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request(t)
			tc.change(&req)
			_, _, err := check(req)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
		})
	}
}

// linearPage serves the identity and then body as the issues of a page.
func linearPage(t *testing.T, req contract.Request, body string) (contract.Page, error) {
	t.Helper()
	first := true
	return New(fixtureSecret{}, fixtureTransport(func(*http.Request) (*http.Response, error) {
		if first {
			first = false
			return reply(http.StatusOK, verified)
		}
		return reply(http.StatusOK, body)
	})).Acquire(t.Context(), req)
}

// issues is a page of the issues in nodes.
func issues(info string, nodes ...string) string {
	return `{"data":{"issues":{"nodes":[` + strings.Join(nodes, ",") + `],"pageInfo":` + info + `}}}`
}

func TestLinearPagesStayWithinTheirBounds(t *testing.T) {
	t.Parallel()
	const last, more = `{"hasNextPage":false}`, `{"hasNextPage":true,"endCursor":"next"}`
	_, node, _ := strings.Cut(sample, `"nodes":[`)
	node, _, _ = strings.Cut(node, `],"pageInfo"`)
	at := func(link string) string { return strings.Replace(node, issueURL, link, 1) }
	const base = "https://linear.app/northwind/issue/"
	for name, tc := range map[string]struct {
		body           string
		items, skipped int
		next           contract.Cursor
		class          contract.Class
	}{
		"a full page":              {issues(last, node, node), 2, 0, "", ""},
		"a full page with another": {issues(more, node, node), 2, 0, "next", ""},
		"more issues than asked":   {issues(last, node, node, node), 0, 0, "", contract.ClassMalformed},
		"no page":                  {`{"data":{"issues":{"nodes":[]}}}`, 0, 0, "", contract.ClassMalformed},
		"no cursor":                {issues(`{"hasNextPage":true}`), 0, 0, "", contract.ClassMalformed},
		"the cursor it was given":  {issues(`{"hasNextPage":true,"endCursor":"saved"}`), 0, 0, "", contract.ClassMalformed},
		"a link without a title":   {issues(last, at(base+"WORK-81")), 1, 0, "", ""},
		"a link to another issue":  {issues(last, at(base+"WORK-82"), at(base+"WORK-810/guide")), 0, 2, "", ""},
		"a link with a query":      {issues(last, at(base+"WORK-81/guide?x=1"), at(base+"WORK-81/guide#x")), 0, 2, "", ""},
		"a link elsewhere":         {issues(last, at("https://linear.app/acme/issue/WORK-81")), 0, 1, "", ""},
		"the longest body":         {pad(issues(last, node), maxBody), 1, 0, "", ""},
		"a body over the limit":    {pad(issues(last, node), maxBody+1), 0, 0, "", contract.ClassMalformed},
		"an empty result":          {`{"data":null}`, 0, 0, "", contract.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request(t)
			req.Limit, req.Cursor = 2, "saved"
			page, err := linearPage(t, req, tc.body)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			qt.Assert(t, []int{len(page.Items), len(page.Skipped)}, qt.DeepEquals, []int{tc.items, tc.skipped})
			qt.Assert(t, page.Next, qt.Equals, tc.next)
			qt.Assert(t, page.More, qt.Equals, tc.next != "")
		})
	}
}

// pad fills a JSON body up to size bytes.
func pad(body string, size int) string { return body + strings.Repeat(" ", size-len(body)) }

func TestLinearFailuresAreClassified(t *testing.T) {
	t.Parallel()
	limited := http.Header{"Retry-After": {"30"}}
	for status, want := range map[int]contract.Class{
		http.StatusTooManyRequests: contract.ClassRateLimited, http.StatusUnauthorized: contract.ClassNeedsUserAction,
		http.StatusForbidden: contract.ClassAccessDenied, http.StatusNotFound: contract.ClassAccessDenied,
		http.StatusMultipleChoices: contract.ClassAccessDenied, http.StatusPermanentRedirect: contract.ClassAccessDenied,
		http.StatusTeapot: contract.ClassMalformed, http.StatusAccepted: contract.ClassMalformed,
		http.StatusInternalServerError: contract.ClassTransient, http.StatusBadGateway: contract.ClassTransient,
	} {
		err := decode(&http.Response{StatusCode: status, Header: limited, Body: io.NopCloser(strings.NewReader("{}"))}, nil)
		qt.Check(t, contract.ClassOf(err), qt.Equals, want, qt.Commentf("HTTP %d", status))
		wait, _ := contract.RetryAfter(err)
		qt.Check(t, wait.Seconds() == 30, qt.Equals, want == contract.ClassRateLimited, qt.Commentf("HTTP %d", status))
	}
	run := func(ctx context.Context, tr fixtureTransport) error {
		_, err := New(fixtureSecret{}, tr).Acquire(ctx, request(t))
		return err
	}
	lost := func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }
	qt.Assert(t, contract.ClassOf(run(t.Context(), lost)), qt.Equals, contract.ClassTransient)
	ctx, cancel := context.WithCancel(t.Context())
	qt.Assert(t, run(ctx, func(*http.Request) (*http.Response, error) {
		cancel()
		return nil, io.ErrUnexpectedEOF
	}), qt.ErrorIs, context.Canceled)
}

func TestCallsHaveADeadline(t *testing.T) {
	t.Parallel()
	qt.Assert(t, New(nil, nil).client.Timeout, qt.Equals, 20*time.Second)
}
