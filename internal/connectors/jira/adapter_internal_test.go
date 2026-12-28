package jira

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

const (
	cloudID      = "3eb33157-84c7-4eb5-a150-776baa5fd296"
	accountID    = "example-user"
	atlassianURL = "https://northwind.atlassian.net"
	query        = "project = WORK ORDER BY updated DESC"
	resource     = `[{"id":"` + cloudID + `","url":"` + atlassianURL + `"}]`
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
	connection, err := domain.ParseSourceConnectionID("d9dd33eb-74c9-42cc-942a-13c9421ef117")
	qt.Assert(t, err, qt.IsNil)
	account := cloudID + "/" + accountID + "/northwind"
	start := time.Date(2026, time.November, 29, 14, 0, 0, 0, time.UTC)
	return contract.Request{
		Source: contract.Source{Connection: connection, Provider: provider, Account: account, Resource: query},
		Access: contract.Access{Engine: domain.EngineAPI, Host: "local", Identity: account, Capability: domain.CapabilitySearch},
		Limit:  5, Since: start, Until: start.Add(time.Hour),
	}
}

func TestJiraReadsAndNormalizesAClosedIssue(t *testing.T) {
	t.Parallel()
	req := request(t)
	rest := "/ex/jira/" + cloudID + "/rest/api/3"
	calls := 0
	a := New(fixtureSecret{}, fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		qt.Assert(t, r.Method, qt.Equals, http.MethodGet)
		qt.Assert(t, r.URL.Host, qt.Equals, apiHost)
		qt.Assert(t, r.Header.Get("Authorization") == "Bearer synthetic", qt.IsTrue)
		switch r.URL.Path {
		case "/oauth/token/accessible-resources":
			return reply(http.StatusOK, resource)
		case rest + "/myself":
			return reply(http.StatusOK, `{"accountId":"`+accountID+`"}`)
		case rest + "/issue/404981/comment":
			return reply(http.StatusForbidden, `{}`)
		default:
			qt.Assert(t, r.URL.Path, qt.Equals, rest+"/search/jql")
			qt.Assert(t, r.URL.Query().Get("jql"), qt.Equals, query)
			qt.Assert(t, r.URL.Query().Get("expand"), qt.Equals, "changelog")
			qt.Assert(t, r.URL.Query().Get("fields"), qt.Contains, "comment")
			if r.URL.Query().Get("nextPageToken") != "" {
				qt.Assert(t, r.URL.Query().Get("nextPageToken"), qt.Equals, "next/1=")
				return reply(http.StatusOK, `{"isLast":true,"issues":[]}`)
			}
			return reply(http.StatusOK, closedIssue)
		}
	}))
	out, err := a.read(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, out.More, qt.IsTrue)
	qt.Assert(t, out.Usage.Requests, qt.Equals, 4)
	qt.Assert(t, out.Truncated, qt.IsTrue)
	checked, err := contract.Check(a.URLPrefixes(req.Source), req, out)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	verifyIssue(t, &checked.Observations[0])

	req.Cursor = out.Next
	last, err := a.read(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, last.More, qt.IsFalse)
	qt.Assert(t, calls, qt.Equals, 7)
}

func verifyIssue(t *testing.T, got *contract.Observation) {
	t.Helper()
	qt.Assert(t, got.Status, qt.Equals, contract.StatusDone)
	qt.Assert(t, got.DueDate, qt.Equals, "2026-11-30")
	qt.Assert(t, got.URL, qt.Equals, atlassianURL+"/browse/WORK-81")
	qt.Assert(t, got.Author.Handle, qt.Equals, "reporter-account")
	qt.Assert(t, got.Participants, qt.HasLen, 2)
	qt.Assert(t, contract.Assignee(got.Attributes), qt.Equals, contract.Party{
		Handle: "assignee-account", Name: "Example Assignee",
	})
	qt.Assert(t, got.Body, qt.Contains, "Confirmed by the desk.")
	qt.Assert(t, got.BodyTruncated, qt.IsTrue)
}

func TestJiraRefusesAnotherAccountBeforeReadingIssues(t *testing.T) {
	t.Parallel()
	req := request(t)
	calls := 0
	a := New(fixtureSecret{}, fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path == "/oauth/token/accessible-resources" {
			return reply(http.StatusOK, resource)
		}
		qt.Assert(t, strings.HasSuffix(r.URL.Path, "/myself"), qt.IsTrue)
		return reply(http.StatusOK, `{"accountId":"another-account"}`)
	}))
	out, err := a.read(t.Context(), req)
	qt.Assert(t, out, qt.DeepEquals, contract.Page{})
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	qt.Assert(t, calls, qt.Equals, 2)
}

const closedIssue = `{"nextPageToken":"next/1=","isLast":false,"issues":[{
  "key":"WORK-81","id":"404981","fields":{
    "summary":"Update the desk guide","duedate":"2026-11-30",
    "created":"2026-11-29T14:01:00.000+0000","updated":"2026-11-29T14:30:00.000+0000",
    "reporter":{"accountId":"reporter-account","displayName":"Example Reporter"},
    "assignee":{"accountId":"assignee-account","displayName":"Example Assignee"},
    "status":{"statusCategory":{"key":"done"}},
    "description":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Clarify escalation."}]}]},
    "comment":{"total":2,"comments":[{"author":{"accountId":"comment-account"},"body":{
      "type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Confirmed by the desk."}]}]
    }}]}
  }
}]}`

func TestJiraReportsRejectedPageToken(t *testing.T) {
	t.Parallel()
	req := request(t)
	req.Cursor = "expired"
	a := New(fixtureSecret{}, fixtureTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/oauth/token/accessible-resources":
			return reply(http.StatusOK, resource)
		case strings.HasSuffix(r.URL.Path, "/myself"):
			return reply(http.StatusOK, `{"accountId":"`+accountID+`"}`)
		default:
			return reply(http.StatusBadRequest, `{"errorMessages":["Token expired"]}`)
		}
	}))
	out, err := a.read(t.Context(), req)
	qt.Assert(t, out, qt.DeepEquals, contract.Page{})
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassCursorExpired)
}
