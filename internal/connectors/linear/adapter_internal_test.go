package linear

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	workspaceID = "3eb33157-84c7-4eb5-a150-776baa5fd296"
	viewerID    = "d9dd33eb-74c9-42cc-942a-13c9421ef117"
	teamID      = "ca554567-f709-4083-8a39-f533bc1b74a0"
	issueID     = "347f6c47-da4e-4792-acfe-662f266b9d6e"
	issueURL    = "https://linear.app/northwind/issue/WORK-81/update-the-desk-guide"
	verified    = `{"data":{"viewer":{"id":"` + viewerID +
		`"},"organization":{"id":"` + workspaceID + `","urlKey":"northwind"}}}`
)

type fixtureSecret struct{}

func (fixtureSecret) Get(context.Context, string) ([]byte, error) { return []byte("synthetic"), nil }

func (fixtureSecret) Put(context.Context, string, []byte) error { return contract.ErrSecretUnavailable }

func (fixtureSecret) Delete(context.Context, string) error { return contract.ErrSecretUnavailable }

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func request(t *testing.T) contract.Request {
	t.Helper()
	connection, err := domain.ParseSourceConnectionID("3360c3b2-d4cf-4cbd-a8cc-35da6acdc578")
	qt.Assert(t, err, qt.IsNil)
	account := workspaceID + "/" + viewerID + "/northwind"
	start := time.Date(2026, time.November, 29, 14, 0, 0, 0, time.UTC)
	return contract.Request{
		Source: contract.Source{Connection: connection, Provider: provider, Account: account, Resource: "team/" + teamID},
		Access: contract.Access{Engine: domain.EngineAPI, Host: "local", Identity: account, Capability: domain.CapabilitySearch},
		Limit:  5, Since: start, Until: start.Add(time.Hour),
	}
}

func TestLinearReadsExplicitScopeAndUsesReturnedCursor(t *testing.T) {
	t.Parallel()
	req := request(t)
	calls := 0
	a := New(fixtureSecret{}, fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		qt.Assert(t, r.Method, qt.Equals, http.MethodPost)
		qt.Assert(t, r.URL.String(), qt.Equals, endpoint)
		qt.Assert(t, r.Header.Get("Authorization") == "Bearer synthetic", qt.IsTrue)
		var payload graphqlRequest
		err := json.NewDecoder(r.Body).Decode(&payload)
		qt.Assert(t, err, qt.IsNil)
		if payload.Query == verifyQuery {
			qt.Assert(t, payload.Variables, qt.IsNil)
			return reply(http.StatusOK, verified)
		}
		qt.Assert(t, payload.Query, qt.Equals, issuesQuery)
		qt.Assert(t, payload.Variables["first"], qt.Equals, float64(5))
		filter, ok := payload.Variables["filter"].(map[string]any)
		qt.Assert(t, ok, qt.IsTrue)
		qt.Assert(t, filter["team"], qt.DeepEquals, map[string]any{"id": map[string]any{"eq": teamID}})
		qt.Assert(t, filter["updatedAt"], qt.DeepEquals, map[string]any{"gte": "2026-11-29T14:00:00Z", "lte": "2026-11-29T15:00:00Z"})
		if payload.Variables["after"] != nil {
			qt.Assert(t, payload.Variables["after"], qt.Equals, "next/1=")
			return reply(http.StatusOK, `{"data":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}`)
		}
		return reply(http.StatusOK, sample)
	}))
	page, err := a.read(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.More, qt.IsTrue)
	checked, err := contract.Check(a.URLPrefixes(req.Source), req, page)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	got := &checked.Observations[0]
	qt.Assert(t, got.Status, qt.Equals, contract.StatusDone)
	qt.Assert(t, got.URL, qt.Equals, issueURL)
	qt.Assert(t, got.DueDate, qt.Equals, "2026-12-01")
	qt.Assert(t, got.Participants, qt.DeepEquals, []contract.Party{{Handle: viewerID, Name: "Example User"}})
	qt.Assert(t, contract.Assignee(got.Attributes), qt.Equals, contract.Party{Handle: viewerID, Name: "Example User"})
	req.Cursor = page.Next
	last, err := a.read(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, last.More, qt.IsFalse)
	qt.Assert(t, calls, qt.Equals, 4)
}

func TestLinearDoesNotAdvanceOnAPartialResultOrDifferentAccount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, identity, issues string
		status, calls          int
		want                   contract.Class
	}{
		{"account", strings.Replace(verified, viewerID, teamID, 1), "", http.StatusOK, 1, contract.ClassAccessDenied},
		{"scope", verified, strings.Replace(sample, teamID, viewerID, 1), http.StatusOK, 2, contract.ClassAccessDenied},
		{
			"fields", verified, strings.Replace(sample, `{"data"`, `{"errors":[{"message":"private"}],"data"`, 1),
			http.StatusOK, 2, contract.ClassMalformed,
		},
		{"rate limit", verified, `{"errors":[{"extensions":{"code":"RATELIMITED"}}]}`, http.StatusBadRequest, 2, contract.ClassRateLimited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			a := New(fixtureSecret{}, fixtureTransport(func(_ *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return reply(http.StatusOK, tc.identity)
				}
				return reply(tc.status, tc.issues)
			}))
			out, err := a.read(t.Context(), request(t))
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.want)
			qt.Assert(t, out, qt.DeepEquals, contract.Page{})
			qt.Assert(t, calls, qt.Equals, tc.calls)
		})
	}
}

const sample = `{"data":{"issues":{"nodes":[{
  "id":"` + issueID + `","identifier":"WORK-81","title":"Desk guide","description":"Review the guide","url":"` + issueURL + `",
  "createdAt":"2026-11-29T14:05:00.000Z","updatedAt":"2026-11-29T14:15:00.000Z","dueDate":"2026-12-01",
  "team":{"id":"` + teamID + `"},"state":{"type":"completed"},"assignee":{"id":"` + viewerID + `","name":"Example User"}
}],"pageInfo":{"hasNextPage":true,"endCursor":"next/1="}}}}`
