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

func TestSourceNamesAreBounded(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{
		"T": false, "T0": true, "TAZ09": true, "T" + strings.Repeat("A", 39): true, "T" + strings.Repeat("A", 40): false,
		"U09": false, "T@A": false, "T[A": false, "T/0": false, "T:0": false, "Ta": false, "": false,
	} {
		qt.Check(t, validID(value, "T"), qt.Equals, want, qt.Commentf("ID %q", value))
	}
	for value, want := range map[string]bool{
		"": false, "a": true, "az-09": true, strings.Repeat("z", 63): true, strings.Repeat("z", 64): false,
		"-a": false, "a-": false, "a`b": false, "a{b": false, "a/b": false, "a:b": false, "A": false, "a_b": false,
	} {
		qt.Check(t, validSlug(value), qt.Equals, want, qt.Commentf("workspace %q", value))
	}
	for id, want := range map[string]bool{
		"1.000000": true, "123456789012.123456": true, "1234567890123.123456": false, "0.000001": false, ".000001": false,
		"1.00000": false, "1.0000000": false, "1": false, "1/.000000": false, "1:.000000": false, "1.00000:": false,
		"1909.090909": true,
	} {
		_, ok := timestamp(id)
		qt.Check(t, ok, qt.Equals, want, qt.Commentf("message %q", id))
	}
}

func TestSlackRefusesAnotherSource(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*contract.Request)
		class  contract.Class
	}{
		"the largest page":    {func(r *contract.Request) { r.Limit = maxPage }, ""},
		"a larger page":       {func(r *contract.Request) { r.Limit = maxPage + 1 }, contract.ClassMalformed},
		"another provider":    {func(r *contract.Request) { r.Source.Provider = "linear" }, contract.ClassMalformed},
		"another engine":      {func(r *contract.Request) { r.Access.Engine = domain.EngineMCP }, contract.ClassMalformed},
		"another host":        {func(r *contract.Request) { r.Access.Host = "studio" }, contract.ClassMalformed},
		"another capability":  {func(r *contract.Request) { r.Access.Capability = domain.CapabilityDelta }, contract.ClassMalformed},
		"another account":     {func(r *contract.Request) { r.Access.Identity = "TOTHER/UMEMBER/northwind" }, contract.ClassAccessDenied},
		"an invalid account":  {func(r *contract.Request) { r.Source.Account = "TTEAM/UMEMBER/" }, contract.ClassMalformed},
		"an invalid thread":   {func(r *contract.Request) { r.Source.Resource = channel + "/latest" }, contract.ClassMalformed},
		"an invalid resource": {func(r *contract.Request) { r.Source.Resource = "general" }, contract.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := fixtureRequest(t, channel)
			tc.change(&req)
			_, err := check(req)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
		})
	}
}

// slackPage serves the identity and then body as the message page.
func slackPage(t *testing.T, req contract.Request, body string) (contract.Page, error) {
	t.Helper()
	a := New(testSecret{}, testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/auth.test" {
			qt.Check(t, r.Header.Get("Content-Type"), qt.Equals, "application/x-www-form-urlencoded")
			return reply(http.StatusOK, identity)
		}
		qt.Check(t, r.Header.Get("Content-Type"), qt.Equals, "", qt.Commentf("a read sends no form"))
		return reply(http.StatusOK, body)
	}))
	return a.read(t.Context(), req)
}

func TestSlackPagesStayWithinTheirBounds(t *testing.T) {
	t.Parallel()
	one := `{"type":"message","text":"One","ts":"1700000101.000002"}`
	full := `{"ok":true,"messages":[` + one + `,` + one + `]`
	for name, tc := range map[string]struct {
		body            string
		items           int
		more, truncated bool
		class           contract.Class
	}{
		"a full page":                    {full + `}`, 2, false, false, ""},
		"a full page with another":       {full + `,"has_more":true,"response_metadata":{"next_cursor":" next "}}`, 2, true, false, ""},
		"more without a cursor":          {full + `,"has_more":true}`, 2, false, true, ""},
		"more messages than asked":       {full[:len(full)-1] + `,` + one + `]}`, 0, false, false, contract.ClassMalformed},
		"the cursor it was given":        {full + `,"response_metadata":{"next_cursor":"saved"}}`, 0, false, false, contract.ClassMalformed},
		"no messages":                    {`{"ok":true}`, 0, false, false, contract.ClassMalformed},
		"the longest body":               {pad(full+`}`, maxBody), 2, false, false, ""},
		"a body over the limit":          {pad(full+`}`, maxBody+1), 0, false, false, contract.ClassMalformed},
		"an answer that is not JSON":     {"<html>", 0, false, false, contract.ClassMalformed},
		"a failure without a known code": {`{"ok":false,"error":"method_deprecated"}`, 0, false, false, contract.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := fixtureRequest(t, channel)
			req.Limit, req.Cursor = 2, "saved"
			page, err := slackPage(t, req, tc.body)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			if err != nil {
				qt.Assert(t, page, qt.DeepEquals, contract.Page{})
			}
			qt.Assert(t, page.Items, qt.HasLen, tc.items)
			qt.Assert(t, []bool{page.More, page.Truncated}, qt.DeepEquals, []bool{tc.more, tc.truncated})
			if tc.more {
				qt.Assert(t, page.Next, qt.Equals, contract.Cursor("next"))
			}
		})
	}
}

// pad fills a JSON body up to size bytes.
func pad(body string, size int) string { return body + strings.Repeat(" ", size-len(body)) }

func TestSlackFailuresAreClassified(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]contract.Class{
		http.StatusTooManyRequests: contract.ClassRateLimited, http.StatusUnauthorized: contract.ClassNeedsUserAction,
		http.StatusForbidden: contract.ClassAccessDenied, http.StatusNotFound: contract.ClassAccessDenied,
		http.StatusMultipleChoices: contract.ClassAccessDenied, http.StatusPermanentRedirect: contract.ClassAccessDenied,
		http.StatusBadRequest: contract.ClassMalformed, http.StatusTeapot: contract.ClassMalformed,
		http.StatusInternalServerError: contract.ClassTransient, http.StatusBadGateway: contract.ClassTransient,
		http.StatusAccepted: contract.ClassMalformed,
	} {
		qt.Check(t, contract.ClassOf(httpFailure(&http.Response{StatusCode: status, Header: http.Header{}})), qt.Equals, want,
			qt.Commentf("HTTP %d", status))
	}
	limited := http.Header{"Retry-After": {"30"}}
	for code, want := range map[string]contract.Class{
		"ratelimited": contract.ClassRateLimited, "account_inactive": contract.ClassNeedsUserAction,
		"missing_scope": contract.ClassAccessDenied, "service_unavailable": contract.ClassTransient, "": contract.ClassMalformed,
	} {
		qt.Check(t, contract.ClassOf(slackFailure(code, limited)), qt.Equals, want, qt.Commentf("%q", code))
	}
	wait, ok := contract.RetryAfter(slackFailure("ratelimited", limited))
	qt.Assert(t, []any{wait.Seconds(), ok}, qt.DeepEquals, []any{30.0, true})
	wait, _ = contract.RetryAfter(httpFailure(&http.Response{StatusCode: http.StatusTooManyRequests, Header: limited}))
	qt.Assert(t, wait.Seconds(), qt.Equals, 30.0)
}

// brokenBody fails while it is read, or when it is closed.
type brokenBody struct {
	io.Reader
	closeErr error
}

func (b brokenBody) Close() error { return b.closeErr }

func TestSlackConnectionFailures(t *testing.T) {
	t.Parallel()
	req := fixtureRequest(t, channel)
	run := func(ctx context.Context, tr testTransport) contract.Class {
		_, err := New(testSecret{}, tr).read(ctx, req)
		return contract.ClassOf(err)
	}
	qt.Assert(t, run(t.Context(), func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }),
		qt.Equals, contract.ClassTransient)
	for _, body := range []io.ReadCloser{
		brokenBody{Reader: io.MultiReader(strings.NewReader("{"), errReader{})},
		brokenBody{Reader: strings.NewReader(identity), closeErr: io.ErrUnexpectedEOF},
	} {
		qt.Check(t, run(t.Context(), func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}, nil
		}), qt.Equals, contract.ClassTransient)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_, err := New(testSecret{}, testTransport(func(*http.Request) (*http.Response, error) {
		cancel()
		return nil, io.ErrUnexpectedEOF
	})).read(ctx, req)
	qt.Assert(t, err, qt.ErrorIs, context.Canceled)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestCallsHaveADeadline(t *testing.T) {
	t.Parallel()
	qt.Assert(t, New(nil, nil).client.Timeout, qt.Equals, 20*time.Second)
}

// TestSlackReadsTheWholeWindow: Slack takes whole seconds and leaves the
// last one out, and an ID names a message to the microsecond.
func TestSlackReadsTheWholeWindow(t *testing.T) {
	t.Parallel()
	_, query := pageQuery(fixtureRequest(t, channel), sourceScope{channel: channel})
	qt.Assert(t, []string{query.Get("oldest"), query.Get("latest"), query.Get("limit")}, qt.DeepEquals,
		[]string{"1700000100", "1700003701", "4"})
	at, ok := timestamp("1700000100.000001")
	qt.Assert(t, ok, qt.IsTrue)
	qt.Assert(t, at, qt.Equals, time.Unix(1_700_000_100, 1000).UTC())
}

func TestExternalPermalinksRespectThreadAndIdentity(t *testing.T) {
	t.Parallel()
	src := contract.Source{Account: "TACME/UONE/acme", Resource: "CPLAN/1700000100.000001"}
	const prefix = "https://acme.slack.com/archives/CPLAN/p"
	const root = prefix + "1700000100000001"
	const reply = prefix + "1700000100000002"
	const id = "CPLAN:1700000100.000002"
	const thread = "thread_ts=1700000100.000001"
	const rootID = "CPLAN:1700000100.000001"
	qt.Assert(t, MatchesPermalink(src, rootID, root), qt.IsTrue)
	qt.Assert(t, MatchesPermalink(src, rootID, root+"?thread_ts=1699999999.000001&cid=CPLAN"), qt.IsFalse)
	for link, want := range map[string]bool{
		reply + "?" + thread + "&cid=CPLAN": true,
		reply + "?cid=CPLAN&" + thread:      true,
		root:                                false, reply: false, reply + "?" + thread: false,
		reply + "?" + thread + "&cid=COTHER":             false,
		reply + "?" + thread + "&cid=CPLAN&cid=CPLAN":    false,
		reply + "?" + thread + "&cid=CPLAN&" + thread:    false,
		reply + "?" + thread + "&cid=CPLAN&extra=1":      false,
		reply + "?thread_ts=1700000100.000003&cid=CPLAN": false,
		reply + "?thread_ts=1700000100.000002&cid=CPLAN": false,
		reply + "?thread_ts=&cid=CPLAN":                  false,
		reply + "?thread_ts=%&cid=CPLAN":                 false,
	} {
		qt.Check(t, MatchesPermalink(src, id, link), qt.Equals, want, qt.Commentf("%s", link))
	}
	src.Resource = "CPLAN"
	qt.Assert(t, MatchesPermalink(src, id, reply), qt.IsTrue)
	for _, other := range []string{"COTHER:1700000100.000002", "CPLAN", "CPLAN:1700000100.2", "CPLAN:1700000100.000001"} {
		qt.Check(t, MatchesPermalink(src, other, reply), qt.IsFalse)
	}
}
