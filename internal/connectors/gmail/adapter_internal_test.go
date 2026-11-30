package gmail

import (
	"context"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	exampleMailbox = "planner@example.test"
	exampleProfile = `{"emailAddress":"` + exampleMailbox + `"}`
)

type fixtureSecret struct{ t *testing.T }

func (s fixtureSecret) Get(_ context.Context, ref string) ([]byte, error) {
	s.t.Helper()
	qt.Assert(s.t, strings.HasPrefix(ref, "connector/"), qt.IsTrue)
	return []byte("synthetic"), nil
}

func (fixtureSecret) Put(context.Context, string, []byte) error { return contract.ErrSecretUnavailable }

func (fixtureSecret) Delete(context.Context, string) error { return contract.ErrSecretUnavailable }

type gmailTransport func(*http.Request) (*http.Response, error)

func (tr gmailTransport) RoundTrip(r *http.Request) (*http.Response, error) { return tr(r) }

func gmailResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func readRequest(t *testing.T) contract.Request {
	t.Helper()
	id, err := domain.ParseSourceConnectionID("d649cdf9-6dce-483a-ad3e-25fd82ecd5f8")
	qt.Assert(t, err, qt.IsNil)
	start := time.Date(2026, time.November, 29, 14, 0, 0, 0, time.UTC)
	return contract.Request{
		Source: contract.Source{Connection: id, Provider: provider, Account: exampleMailbox, Resource: "label:Planning"},
		Access: contract.Access{Engine: domain.EngineAPI, Host: "local", Identity: exampleMailbox, Capability: domain.CapabilitySearch},
		Limit:  4, Since: start, Until: start.Add(time.Hour),
	}
}

func TestGmailPagesAndNormalizesMessageEvidence(t *testing.T) {
	t.Parallel()
	query := readRequest(t)
	date := strconv.FormatInt(query.Since.UnixMilli(), 10)
	subject := mime.QEncoding.Encode("UTF-8", "Café")
	detail := `{"id":"message1","threadId":"thread1","historyId":"101","internalDate":"` + date + `","snippet":"Review the plan",
		"payload":{"headers":[{"name":"Subject","value":"` + subject + `"},
		{"name":"From","value":"Example Contact <contact@example.test>"}]}}`
	calls := 0
	a := New(fixtureSecret{t}, gmailTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		qt.Assert(t, r.Method, qt.Equals, http.MethodGet)
		qt.Assert(t, r.URL.Scheme, qt.Equals, "https")
		qt.Assert(t, r.URL.Host, qt.Equals, apiHost)
		qt.Assert(t, r.Header.Get("Authorization") == "Bearer synthetic", qt.IsTrue)
		switch r.URL.Path {
		case myMailbox + "/profile":
			return gmailResponse(http.StatusOK, exampleProfile)
		case myMailbox + "/messages":
			q := r.URL.Query()
			qt.Assert(t, q.Get("q"), qt.Contains, "(label:Planning)")
			qt.Assert(t, q.Get("q"), qt.Contains, "after:"+strconv.FormatInt(query.Since.Unix()-1, 10))
			qt.Assert(t, q.Get("maxResults"), qt.Equals, "4")
			if q.Get("pageToken") != "" {
				qt.Assert(t, q.Get("pageToken"), qt.Equals, "cursor/+")
				return gmailResponse(http.StatusOK, `{"messages":[]}`)
			}
			return gmailResponse(http.StatusOK, `{"messages":[{"id":"message1","threadId":"thread1"}],"nextPageToken":"cursor/+"}`)
		default:
			qt.Assert(t, r.URL.Path, qt.Equals, myMailbox+"/messages/message1")
			qt.Assert(t, r.URL.Query().Get("fields"), qt.Contains, "payload(headers)")
			return gmailResponse(http.StatusOK, detail)
		}
	}))
	page, err := a.read(t.Context(), query)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.More, qt.IsTrue)
	qt.Assert(t, page.Usage.Requests, qt.Equals, 3)
	checked, err := contract.Check(a.URLPrefixes(query.Source), query, page)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Holes, qt.HasLen, 0)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	verifyMessage(t, &checked.Observations[0])

	query.Cursor = page.Next
	next, err := a.read(t.Context(), query)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, next.More, qt.IsFalse)
	qt.Assert(t, calls, qt.Equals, 5)
	qt.Assert(t, a.Manifest().ScanCoverage(domain.CapabilitySearch, contract.ScanSummary{}), qt.Equals, contract.CoveragePartial)
}

func verifyMessage(t *testing.T, normalized *contract.Observation) {
	t.Helper()
	qt.Assert(t, normalized.ExternalID, qt.Equals, "message1")
	qt.Assert(t, normalized.Version, qt.Equals, "101")
	qt.Assert(t, normalized.Thread, qt.Equals, "thread1")
	qt.Assert(t, normalized.BodyTruncated, qt.IsTrue)
	qt.Assert(t, normalized.Title, qt.Equals, "Café")
	qt.Assert(t, normalized.Author.Handle, qt.Equals, "contact@example.test")
	qt.Assert(t, normalized.URL, qt.Equals, mailPrefix+exampleMailbox+"/#all/thread1")
}

func TestGmailFailureKeepsPageUncommitted(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		profile string
		reply   string
		cursor  contract.Cursor
		code    int
		class   contract.Class
		calls   int
	}{
		"account mismatch": {`{"emailAddress":"other@example.test"}`, "", "", 200, contract.ClassAccessDenied, 1},
		"cursor expired":   {exampleProfile, "", "expired", 400, contract.ClassCursorExpired, 2},
		"permission":       {exampleProfile, "", "", 403, contract.ClassAccessDenied, 2},
		"quota":            {exampleProfile, `{"error":{"errors":[{"reason":"userRateLimitExceeded"}]}}`, "", 403, contract.ClassRateLimited, 2},
		"revoked":          {exampleProfile, "", "", 401, contract.ClassNeedsUserAction, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			query := readRequest(t)
			query.Cursor = test.cursor
			calls := 0
			a := New(fixtureSecret{t}, gmailTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Path == myMailbox+"/profile" {
					return gmailResponse(http.StatusOK, test.profile)
				}
				return gmailResponse(test.code, test.reply)
			}))
			out, err := a.read(t.Context(), query)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, test.class)
			qt.Assert(t, out, qt.DeepEquals, contract.Page{})
			qt.Assert(t, calls, qt.Equals, test.calls)
		})
	}
}
