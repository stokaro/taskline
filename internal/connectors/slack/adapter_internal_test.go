package slack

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
	account  = "TTEAM/UMEMBER/northwind"
	channel  = "CPLANNING"
	rootID   = "1700000100.000001"
	replyID  = "1700000101.000002"
	editID   = "1700000102.000003"
	identity = `{"ok":true,"url":"https://northwind.slack.com/","team_id":"TTEAM","user_id":"UMEMBER"}`
)

type testSecret struct{}

func (testSecret) Get(context.Context, string) ([]byte, error) { return []byte("synthetic"), nil }

func (testSecret) Put(context.Context, string, []byte) error { return contract.ErrSecretUnavailable }

func (testSecret) Delete(context.Context, string) error { return contract.ErrSecretUnavailable }

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func fixtureRequest(t *testing.T, resource string) contract.Request {
	t.Helper()
	id, err := domain.ParseSourceConnectionID("1e77a57d-bdfa-400d-ac3a-30e2ae38ef1e")
	qt.Assert(t, err, qt.IsNil)
	start := time.Unix(1_700_000_100, 0).UTC()
	return contract.Request{
		Source: contract.Source{Connection: id, Provider: provider, Account: account, Resource: resource},
		Access: contract.Access{Engine: domain.EngineAPI, Host: "local", Identity: account, Capability: domain.CapabilitySearch},
		Since:  start, Until: start.Add(time.Hour), Limit: 4,
	}
}

func TestSlackThreadKeepsReplyAndRevisionInItsScope(t *testing.T) {
	t.Parallel()
	req := fixtureRequest(t, channel+"/"+rootID)
	calls := 0
	a := New(testSecret{}, testTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		qt.Assert(t, r.URL.Scheme, qt.Equals, "https")
		qt.Assert(t, r.URL.Host, qt.Equals, apiHost)
		qt.Assert(t, r.Header.Get("Authorization") == "Bearer synthetic", qt.IsTrue)
		if r.URL.Path == "/api/auth.test" {
			qt.Assert(t, r.Method, qt.Equals, http.MethodPost)
			return reply(http.StatusOK, identity)
		}
		qt.Assert(t, r.Method, qt.Equals, http.MethodGet)
		qt.Assert(t, r.URL.Path, qt.Equals, "/api/conversations.replies")
		q := r.URL.Query()
		qt.Assert(t, q.Get("channel"), qt.Equals, channel)
		qt.Assert(t, q.Get("ts"), qt.Equals, rootID)
		if q.Get("cursor") != "" {
			qt.Assert(t, q.Get("cursor"), qt.Equals, "page/1=")
			return reply(http.StatusOK, `{"ok":true,"messages":[]}`)
		}
		return reply(http.StatusOK, `{"ok":true,"has_more":true,"response_metadata":{"next_cursor":"page/1="},
			"messages":[{"type":"message","text":"We need the handoff","user":"UMEMBER","ts":"`+replyID+`",
			"thread_ts":"`+rootID+`","edited":{"ts":"`+editID+`"}},
			{"type":"message","text":"another thread","ts":"1700000110.000001","thread_ts":"1700000120.000001"}]}`)
	}))
	out, err := a.read(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, out.More, qt.IsTrue)
	qt.Assert(t, out.Usage.Requests, qt.Equals, 2)
	checked, err := contract.Check(a.URLPrefixes(req.Source), req, out)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
	qt.Assert(t, checked.Holes, qt.HasLen, 1)
	item := &checked.Observations[0]
	qt.Assert(t, item.Thread, qt.Equals, channel+":"+rootID)
	qt.Assert(t, item.Version, qt.Equals, editID)
	qt.Assert(t, item.Author.Handle, qt.Equals, "UMEMBER")
	qt.Assert(t, item.URL, qt.Equals, "https://northwind.slack.com/archives/CPLANNING/p1700000101000002?cid=CPLANNING&thread_ts="+rootID)
	req.Cursor = out.Next
	last, err := a.read(t.Context(), req)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, last.More, qt.IsFalse)
	qt.Assert(t, calls, qt.Equals, 4)
}

func TestSlackRefusalPreservesCursorAndCoverage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		profile, body string
		status        int
		class         contract.Class
		calls         int
	}{
		"another workspace": {
			`{"ok":true,"url":"https://northwind.slack.com/","team_id":"TOTHER","user_id":"UMEMBER"}`,
			"", 200, contract.ClassAccessDenied, 1,
		},
		"revoked": {`{"ok":false,"error":"token_revoked"}`, "", 200, contract.ClassNeedsUserAction, 1},
		"access":  {identity, `{"ok":false,"error":"not_in_channel"}`, 200, contract.ClassAccessDenied, 2},
		"paging":  {identity, `{"ok":false,"error":"invalid_cursor"}`, 200, contract.ClassCursorExpired, 2},
		"limit":   {identity, "", 429, contract.ClassRateLimited, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := fixtureRequest(t, channel)
			req.Cursor = "saved"
			calls := 0
			a := New(testSecret{}, testTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Path == "/api/auth.test" {
					return reply(http.StatusOK, tc.profile)
				}
				qt.Assert(t, r.URL.Path, qt.Equals, "/api/conversations.history")
				qt.Assert(t, r.URL.Query().Get("cursor"), qt.Equals, "saved")
				return reply(tc.status, tc.body)
			}))
			out, err := a.read(t.Context(), req)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			qt.Assert(t, out, qt.DeepEquals, contract.Page{})
			qt.Assert(t, calls, qt.Equals, tc.calls)
		})
	}
}

func TestSlackThreadRevisitsOlderEditsAndOnlyExplicitDeletions(t *testing.T) {
	t.Parallel()
	req := fixtureRequest(t, channel+"/"+rootID)
	req.Since = req.Since.Add(2 * time.Second)
	_, q := pageQuery(req, sourceScope{channel: channel, thread: rootID})
	qt.Assert(t, q.Has("oldest"), qt.IsFalse)
	page, err := slackPage(t, req, `{"ok":true,"messages":[
 {"type":"message","subtype":"message_changed","previous_message":{"ts":"`+replyID+`"},
 "message":{"type":"message","ts":"`+replyID+`","thread_ts":"`+rootID+`",
 "edited":{"ts":"`+editID+`"},"text":"Changed"}},
 {"type":"message","subtype":"message_deleted","ts":"1700000110.000001","deleted_ts":"1700000101.000007",
 "previous_message":{"ts":"1700000101.000007","thread_ts":"`+rootID+`","text":"old body"}},
 {"type":"message","subtype":"message_deleted","ts":"1700000111.000001","deleted_ts":"1700000101.000008"},
 {"type":"message","subtype":"message_deleted","ts":"1700000112.000001","deleted_ts":"`+rootID+`","channel":"COTHER"}
 ]}`)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.Skipped, qt.HasLen, 2)
	qt.Assert(t, page.Items, qt.HasLen, 2)
	qt.Assert(t, page.Items[0].Body, qt.Equals, "Changed")
	qt.Assert(t, page.Items[1].ExternalID, qt.Equals, channel+":1700000101.000007")
	qt.Assert(t, page.Items[1].Deleted, qt.IsTrue)
	qt.Assert(t, page.Items[1].Body, qt.Equals, "")
	checked, err := contract.Check(new(Adapter).URLPrefixes(req.Source), req, page)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Observations, qt.HasLen, 2)
}

func TestChangedMessageRejectsAnUnrelatedPreviousVersion(t *testing.T) {
	t.Parallel()
	req := fixtureRequest(t, channel)
	page, err := slackPage(t, req, `{"ok":true,"messages":[
 {"type":"message","subtype":"message_changed","previous_message":{"ts":"`+rootID+`"},
 "message":{"type":"message","ts":"`+replyID+`","edited":{"ts":"`+editID+`"},"text":"Changed"}}
 ]}`)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.Items, qt.HasLen, 0)
	qt.Assert(t, page.Skipped, qt.HasLen, 1)
}

func TestThreadRejectsConflictingEventMetadata(t *testing.T) {
	t.Parallel()
	req := fixtureRequest(t, channel+"/"+rootID)
	page, err := slackPage(t, req, `{"ok":true,"messages":[
        {"type":"message","subtype":"message_changed","previous_message":{"ts":"`+replyID+`","thread_ts":"1700000100.000099"},
         "message":{"type":"message","ts":"`+replyID+`","thread_ts":"`+rootID+`","edited":{"ts":"`+editID+`"},"text":"Changed"}},
        {"type":"message","subtype":"message_deleted","ts":"1700000110.000001","deleted_ts":"`+replyID+`",
         "thread_ts":"1700000100.000099","previous_message":{"ts":"`+replyID+`","thread_ts":"`+rootID+`"}},
        {"type":"message","ts":"`+rootID+`","thread_ts":"1700000100.000099","text":"Unrelated"}
    ]}`)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.Items, qt.HasLen, 0)
	qt.Assert(t, page.Skipped, qt.HasLen, 3)
}

func TestChannelIncludesRepliesFromDifferentThreads(t *testing.T) {
	t.Parallel()
	req := fixtureRequest(t, channel)
	page, err := slackPage(t, req, `{"ok":true,"messages":[
        {"type":"message","ts":"`+replyID+`","thread_ts":"`+rootID+`","text":"First"},
        {"type":"message","ts":"1700000110.000001","thread_ts":"1700000105.000001","text":"Second"}
    ]}`)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.Items, qt.HasLen, 2)
	qt.Assert(t, page.Skipped, qt.HasLen, 0)
}

func TestChannelRejectsEventsWithAnotherPreviousChannel(t *testing.T) {
	t.Parallel()
	req := fixtureRequest(t, channel)
	page, err := slackPage(t, req, `{"ok":true,"messages":[
        {"type":"message","subtype":"message_changed","previous_message":{"ts":"`+replyID+`","channel":"COTHER"},
         "message":{"type":"message","ts":"`+replyID+`","edited":{"ts":"`+editID+`"},"text":"Changed"}},
        {"type":"message","subtype":"message_deleted","ts":"1700000110.000001","deleted_ts":"`+replyID+`",
         "previous_message":{"ts":"`+replyID+`","channel":"COTHER"}},
        {"type":"message","subtype":"message_deleted","ts":"1700000110.000003","deleted_ts":"`+rootID+`",
         "previous_message":{"ts":"`+rootID+`","channel":"`+channel+`"}}
    ]}`)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, page.Items, qt.HasLen, 1)
	qt.Assert(t, page.Items[0].ExternalID, qt.Equals, channel+":"+rootID)
	qt.Assert(t, page.Skipped, qt.HasLen, 2)
}
