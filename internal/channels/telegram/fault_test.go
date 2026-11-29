package telegram_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// TestFaultsByAnswer runs every operation against one answer of the Bot
// API or of something in front of it. The fault names the operation, and
// only a failed send reports whether the message may be out.
func TestFaultsByAnswer(t *testing.T) {
	t.Parallel()
	html := fixture(t, "error_502_bad_gateway.html")
	second := time.Second
	// closed is a fault after which nothing is out, open one after which a
	// message may be, and limited a rate limit with its wait.
	closed := func(code domain.ChannelFault, status int) channels.FaultError {
		return channels.FaultError{Code: code, Status: status}
	}
	open := func(status int) channels.FaultError {
		return channels.FaultError{Code: domain.FaultUnavailable, Status: status, Ambiguous: true}
	}
	limited := func(wait time.Duration) channels.FaultError {
		return channels.FaultError{Code: domain.FaultRateLimited, Status: 429, RetryAfter: wait}
	}

	for _, tc := range []struct {
		name   string
		status int
		body   string
		// want is the fault without its operation. Its Ambiguous is what
		// a send reports; no other operation sets it.
		want channels.FaultError
	}{
		{"401", 401, fixture(t, "error_401_unauthorized.json"), closed(domain.FaultUnauthorized, 401)},
		{"404", 404, fixture(t, "error_404_not_found.json"), closed(domain.FaultUnauthorized, 404)},
		{"404 that is not JSON", 404, html, closed(domain.FaultUnauthorized, 404)},
		{"401 without a body", 401, "", closed(domain.FaultUnauthorized, 401)},

		{"403 blocked by the user", 403, fixture(t, "error_403_blocked.json"), closed(domain.FaultBlocked, 403)},
		{"403 user is deactivated", 403, fixture(t, "error_403_deactivated.json"), closed(domain.FaultBlocked, 403)},
		{
			"403 cannot start a conversation", 403, fixture(t, "error_403_cannot_initiate.json"),
			closed(domain.FaultBlocked, 403),
		},
		{"403 kicked", 403, fixture(t, "error_403_kicked.json"), closed(domain.FaultBlocked, 403)},
		{"403 that is not JSON", 403, html, closed(domain.FaultBlocked, 403)},
		{"400 chat not found", 400, fixture(t, "error_400_chat_not_found.json"), closed(domain.FaultBlocked, 400)},
		{
			"400 chat not found in other letters", 400, `{"ok":false,"error_code":400,"description":"BAD REQUEST: CHAT NOT FOUND"}`,
			closed(domain.FaultBlocked, 400),
		},

		{"400 message too long", 400, fixture(t, "error_400_message_too_long.json"), closed(domain.FaultRejected, 400)},
		{"400 query too old", 400, fixture(t, "error_400_query_too_old.json"), closed(domain.FaultRejected, 400)},
		{"400 without a description", 400, `{"ok":false,"error_code":400}`, closed(domain.FaultRejected, 400)},
		{"400 that is not JSON", 400, "chat not found", closed(domain.FaultRejected, 400)},
		{
			"chat not found under another status", 500, `{"ok":false,"error_code":500,"description":"chat not found"}`,
			open(500),
		},
		{"402", 402, `{"ok":false,"error_code":402,"description":"Payment Required"}`, closed(domain.FaultRejected, 402)},
		{"405", 405, html, closed(domain.FaultRejected, 405)},
		{"413", 413, html, closed(domain.FaultRejected, 413)},
		{"499", 499, "", closed(domain.FaultRejected, 499)},

		{"409 another consumer", 409, fixture(t, "error_409_other_consumer.json"), closed(domain.FaultConflict, 409)},
		{"409 a webhook", 409, fixture(t, "error_409_webhook.json"), closed(domain.FaultConflict, 409)},

		{
			"429 with a wait", 429, fixture(t, "error_429_retry_after.json"),
			limited(17 * second),
		},
		{
			"429 with a wait of a second", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":1}}`,
			limited(second),
		},
		{
			"429 with a wait of an hour", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":3600}}`,
			limited(time.Hour),
		},
		{
			"429 with a wait over an hour", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":3601}}`,
			limited(time.Hour),
		},
		{
			"429 with the longest wait a number holds", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":9223372036854775807}}`,
			limited(time.Hour),
		},
		{
			"429 with a wait of zero", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":0}}`,
			limited(30 * second),
		},
		{
			"429 with a negative wait", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":-5}}`,
			limited(30 * second),
		},
		{
			"429 without parameters", 429, `{"ok":false,"error_code":429,"description":"Too Many Requests"}`,
			limited(30 * second),
		},
		{
			"429 with a wait in quotes", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":"17"}}`,
			limited(30 * second),
		},
		{"429 that is not JSON", 429, html, limited(30 * second)},

		{
			"500", 500, fixture(t, "error_500_internal.json"),
			open(500),
		},
		{"502 that is not JSON", 502, html, open(502)},
		{"503 without a body", 503, "", open(503)},
		{"504", 504, html, open(504)},
		{
			"500 that says ok", 500, `{"ok":true,"result":{"id":7000000001,"message_id":121}}`,
			open(500),
		},
		{
			"a 5xx with a wait is no rate limit", 503, `{"ok":false,"error_code":503,"parameters":{"retry_after":17}}`,
			open(503),
		},

		{"200 that is not JSON", 200, html, open(200)},
		{"200 without a body", 200, "", open(200)},
		{"200 with half an answer", 200, `{"ok":true,"result":`, open(200)},
		{"200 with two answers", 200, `{"ok":true,"result":[]} {"ok":true}`, open(200)},
		{"200 with a list", 200, `[]`, open(200)},
		{"200 with null", 200, `null`, open(200)},
		{"200 with ok in quotes", 200, `{"ok":"true","result":[]}`, open(200)},
		{"200 with an empty object", 200, `{}`, open(200)},
		{"200 that is not ok and has no code", 200, `{"ok":false}`, open(200)},
		{
			"200 that is not ok and has an unknown code", 200, `{"ok":false,"error_code":777,"description":"chat not found"}`,
			open(200),
		},
		{
			"200 that is not ok and has the code of a redirect", 200, `{"ok":false,"error_code":303}`,
			open(200),
		},
		{"204", 204, "", open(204)},

		{
			"the code of the body under the status 200", 200, fixture(t, "error_403_blocked.json"),
			closed(domain.FaultBlocked, 403),
		},
		{
			"the code of the body under another status", 502, fixture(t, "error_401_unauthorized.json"),
			closed(domain.FaultUnauthorized, 401),
		},
		{
			"the wait of the body under the status 200", 200, fixture(t, "error_429_retry_after.json"),
			limited(17 * second),
		},
		{
			"a code of the body that is no error leaves the status", 404, `{"ok":false,"error_code":200}`,
			closed(domain.FaultUnauthorized, 404),
		},

		{"a status below 200", 199, "", open(199)},
		{"a status above 599", 600, "", open(600)},
		{"no status", 0, fixture(t, "get_me.json"), open(0)},
	} {
		for _, op := range operations() {
			t.Run(tc.name+", "+op.op, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				transport := newFake(t, answers(tc.status, tc.body))

				err := op.call(t.Context(), transport.adapter(), auth())
				want := tc.want
				want.Op, want.Ambiguous = op.op, tc.want.Ambiguous && op.op == opSend
				c.Assert(faultOf(c, err), qt.Equals, want)
				c.Assert(transport.requests(), qt.HasLen, 1)
				transport.settled(c, op.limit)
			})
		}
	}
}

// TestRedirectsAreNotFollowed checks that a redirect is a fault and that
// the token, which is in the URL, goes nowhere else: the transport gets
// the one request.
func TestRedirectsAreNotFollowed(t *testing.T) {
	t.Parallel()
	html := fixture(t, "redirect_302_found.html")

	for _, tc := range []struct {
		name     string
		status   int
		location string
		body     string
	}{
		{"302 to another host", 302, "https://example.com/elsewhere", html},
		{"301 to the same host", 301, "https://api.telegram.org/elsewhere", html},
		{"303 to a path", 303, "/elsewhere", html},
		{"307, which repeats the request", 307, "https://example.com/elsewhere", html},
		{"308, which repeats the request", 308, "http://api.telegram.org/elsewhere", html},
		{"300 without a location", 300, "", html},
		{"304", 304, "", ""},
		{"a redirect whose body names an error", 302, "https://example.com/", fixture(t, "error_401_unauthorized.json")},
		{"a redirect whose body says ok", 302, "https://example.com/", fixture(t, "get_me.json")},
	} {
		for _, op := range operations() {
			t.Run(tc.name+", "+op.op, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				transport := newFake(t, func(*http.Request) (*http.Response, error) {
					resp := reply(tc.status, tc.body)
					if tc.location != "" {
						resp.Header.Set("Location", tc.location)
					}
					return resp, nil
				})

				err := op.call(t.Context(), transport.adapter(), auth())
				c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{
					Code: domain.FaultUnavailable, Op: op.op, Status: tc.status, Ambiguous: op.op == opSend,
				})
				c.Assert(transport.requests(), qt.HasLen, 1, qt.Commentf("nothing follows the redirect"))
				transport.settled(c, op.limit)
			})
		}
	}
}

// TestFaultsOfTheTransport checks that an error of the transport is a
// fault that holds nothing of it. With a transport that was handed in,
// nothing tells whether the request left, so a failed send may be out.
func TestFaultsOfTheTransport(t *testing.T) {
	t.Parallel()
	address := pinnedScheme + "://" + pinnedHost + "/bot" + string(auth().Token) + "/sendMessage"

	for _, tc := range []struct {
		name    string
		respond responder
		cause   error
	}{
		{"an error with the URL", nil, &url.Error{Op: "Post", URL: address, Err: io.ErrUnexpectedEOF}},
		{"a dial error", nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}},
		{"a name that does not resolve", nil, &net.DNSError{Err: "no such host", Name: pinnedHost, IsNotFound: true}},
		{"a deadline", nil, context.DeadlineExceeded},
		{"a cancellation", nil, context.Canceled},
		{"the end of the stream", nil, io.EOF},
		{"no answer and no error", func(*http.Request) (*http.Response, error) { return nil, nil }, nil}, //nolint:nilnil // a broken transport
		{"an answer without a body", func(*http.Request) (*http.Response, error) {
			resp := reply(http.StatusOK, "")
			resp.Body = nil
			return resp, nil
		}, nil},
	} {
		for _, op := range operations() {
			t.Run(tc.name+", "+op.op, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				respond := tc.respond
				if respond == nil {
					respond = fails(tc.cause)
				}
				transport := newFake(t, respond)

				err := op.call(t.Context(), transport.adapter(), auth())
				c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnavailable, Op: op.op, Ambiguous: op.op == opSend})
				if tc.cause != nil {
					c.Assert(errors.Is(err, tc.cause), qt.IsFalse, qt.Commentf("the fault does not wrap the error of the transport"))
				}
				c.Assert(transport.requests(), qt.HasLen, 1)
			})
		}
	}
}

// broken is a body that gives part of an answer and then fails to read
// or to close.
type broken struct {
	part     io.Reader
	readErr  error
	closeErr error
}

func (b *broken) Read(p []byte) (int, error) {
	n, err := b.part.Read(p)
	if errors.Is(err, io.EOF) && b.readErr != nil {
		err = b.readErr
	}
	return n, err
}

func (b *broken) Close() error { return b.closeErr }

// TestAnswersThatCannotBeRead checks that the status alone classifies an
// answer whose body breaks, and that a success whose body breaks is not
// taken as one: for a send, the message may be out.
func TestAnswersThatCannotBeRead(t *testing.T) {
	t.Parallel()
	failure := errors.New("the connection broke")

	for _, tc := range []struct {
		name   string
		status int
		read   error
		closed error
		want   channels.FaultError
	}{
		{"a success that breaks", 200, failure, nil, channels.FaultError{Code: domain.FaultUnavailable, Status: 200, Ambiguous: true}},
		{"a success that does not close", 200, nil, failure, channels.FaultError{Code: domain.FaultUnavailable, Status: 200, Ambiguous: true}},
		{"a refused token that breaks", 401, failure, nil, channels.FaultError{Code: domain.FaultUnauthorized, Status: 401}},
		{"a block that does not close", 403, nil, failure, channels.FaultError{Code: domain.FaultBlocked, Status: 403}},
		{
			"a rate limit that breaks", 429, failure, nil,
			channels.FaultError{Code: domain.FaultRateLimited, Status: 429, RetryAfter: 30 * time.Second},
		},
		{"an outage that breaks", 502, failure, nil, channels.FaultError{Code: domain.FaultUnavailable, Status: 502, Ambiguous: true}},
	} {
		for _, op := range operations() {
			t.Run(tc.name+", "+op.op, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				transport := newFake(t, func(*http.Request) (*http.Response, error) {
					resp := reply(tc.status, "")
					// The whole of a fine answer, so only the failure tells.
					resp.Body = &broken{part: strings.NewReader(op.fine), readErr: tc.read, closeErr: tc.closed}
					return resp, nil
				})

				err := op.call(t.Context(), transport.adapter(), auth())
				want := tc.want
				want.Op, want.Ambiguous = op.op, tc.want.Ambiguous && op.op == opSend
				c.Assert(faultOf(c, err), qt.Equals, want)
				c.Assert(errors.Is(err, failure), qt.IsFalse)
				transport.settled(c, op.limit)
			})
		}
	}
}

// TestAnswersAreReadUpToTheirLimit checks the bound of each operation: an
// answer of exactly as many bytes is taken, and one byte more is a fault
// of which no more than that byte was read.
func TestAnswersAreReadUpToTheirLimit(t *testing.T) {
	t.Parallel()

	for _, op := range operations() {
		t.Run(op.op, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			padded := func(size int64) string { return op.fine + strings.Repeat(" ", int(size)-len(op.fine)) }

			transport := newFake(t, answers(http.StatusOK, padded(op.limit)))
			c.Assert(op.call(t.Context(), transport.adapter(), auth()), qt.IsNil)
			c.Assert(transport.requests(), qt.HasLen, 1)

			want := channels.FaultError{Code: domain.FaultUnavailable, Op: op.op, Status: http.StatusOK, Ambiguous: op.op == opSend}
			transport = newFake(t, answers(http.StatusOK, padded(op.limit+1)))
			c.Assert(faultOf(c, op.call(t.Context(), transport.adapter(), auth())), qt.Equals, want)
			transport.settled(c, op.limit)

			transport = newFake(t, tooLong)
			c.Assert(faultOf(c, op.call(t.Context(), transport.adapter(), auth())), qt.Equals, want)
			transport.settled(c, op.limit)
			// Only Receive asks again, for fewer updates.
			requests := 1
			if op.op == opReceive {
				requests = 3
			}
			c.Assert(transport.requests(), qt.HasLen, requests)
		})
	}
}

// TestALongErrorIsJudgedByItsStatus checks that an answer over the limit
// with the status of an error is that error, and that Receive does not
// ask again for it.
func TestALongErrorIsJudgedByItsStatus(t *testing.T) {
	t.Parallel()

	for _, op := range operations() {
		c := qt.New(t)
		transport := newFake(t, func(*http.Request) (*http.Response, error) {
			resp := reply(http.StatusUnauthorized, "")
			resp.Body = endless()
			return resp, nil
		})

		err := op.call(t.Context(), transport.adapter(), auth())
		c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnauthorized, Op: op.op, Status: http.StatusUnauthorized})
		c.Assert(transport.requests(), qt.HasLen, 1, qt.Commentf("%s", op.op))
		transport.settled(c, op.limit)
	}
}

// TestSuccessWithoutAUsableResult checks an answer that says ok and has
// no result the operation can use. For a send the message is out and its
// receipt is lost, so the fault is ambiguous.
func TestSuccessWithoutAUsableResult(t *testing.T) {
	t.Parallel()
	ops := operations()
	identify, send, answer := ops[0], ops[1], ops[3]

	for _, tc := range []struct {
		name string
		op   operation
		body string
	}{
		{"identify without a result", identify, `{"ok":true}`},
		{"identify with an empty result", identify, `{"ok":true,"result":{}}`},
		{"identify with a result that is no object", identify, `{"ok":true,"result":true}`},
		{"identify with the ID zero", identify, `{"ok":true,"result":{"id":0,"first_name":"Taskline Test Bot"}}`},
		{"identify with a negative ID", identify, `{"ok":true,"result":{"id":-7000000001,"first_name":"Taskline Test Bot"}}`},
		{"identify with an ID in quotes", identify, `{"ok":true,"result":{"id":"7000000001","first_name":"Taskline Test Bot"}}`},
		{"identify with an ID over 52 bits", identify, `{"ok":true,"result":{"id":4503599627370496,"first_name":"Taskline Test Bot"}}`},
		{"send without a result", send, `{"ok":true}`},
		{"send with an empty result", send, `{"ok":true,"result":{}}`},
		{"send with a result that is no object", send, `{"ok":true,"result":true}`},
		{"send with a message ID in quotes", send, `{"ok":true,"result":{"message_id":"121"}}`},
		{"send with a message ID that is null", send, `{"ok":true,"result":{"message_id":null}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			transport := newFake(t, answers(http.StatusOK, tc.body))

			err := tc.op.call(t.Context(), transport.adapter(), auth())
			c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{
				Code: domain.FaultUnavailable, Op: tc.op.op, Status: http.StatusOK, Ambiguous: tc.op.op == opSend,
			})
			c.Assert(transport.requests(), qt.HasLen, 1)
		})
	}

	t.Run("an answered callback query needs no result", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		for _, body := range []string{`{"ok":true}`, `{"ok":true,"result":false}`, `{"ok":true,"result":{"more":1}}`} {
			transport := newFake(t, answers(http.StatusOK, body))
			c.Assert(answer.call(t.Context(), transport.adapter(), auth()), qt.IsNil, qt.Commentf("%s", body))
		}
	})

	t.Run("a sent message has the ID the answer gives", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		for body, want := range map[string]string{
			`{"ok":true,"result":{"message_id":0}}`:                "0",
			`{"ok":true,"result":{"message_id":9007199254740993}}`: "9007199254740993",
		} {
			transport := newFake(t, answers(http.StatusCreated, body))
			got, err := transport.adapter().SendContent(t.Context(), auth(), ada(), note{text: "Reminder"}, nil)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, channels.Receipt{MessageID: want})
		}
	})
}

// TestTokenShapes checks that a token goes into a path only with the
// shape of one. Anything else is refused before a request, so no token
// can add a segment, a query or another host to the URL.
func TestTokenShapes(t *testing.T) {
	t.Parallel()
	secret := strings.Repeat("x", 35)

	for _, tc := range []struct {
		name  string
		token string
		valid bool
	}{
		{"the usual shape", "7000000001:" + secret, true},
		{"an ID of one digit and a secret of 30", "7:" + secret[:30], true},
		{"an ID of 20 digits and a secret of 64", strings.Repeat("7", 20) + ":" + strings.Repeat("x", 64), true},
		{"every kind of character of a secret", "7000000001:" + "AZaz09_-" + secret[:27], true},

		{"nothing", "", false},
		{"no colon", "7000000001" + secret, false},
		{"no ID", ":" + secret, false},
		{"no secret", "7000000001:", false},
		{"an ID of 21 digits", strings.Repeat("7", 21) + ":" + secret, false},
		{"an ID with a letter", "70000a0001:" + secret, false},
		{"an ID with a sign", "-7000000001:" + secret, false},
		{"digits of another script in the ID", "７０００:" + secret, false},
		{"a secret of 29", "7000000001:" + secret[:29], false},
		{"a secret of 65", "7000000001:" + strings.Repeat("x", 65), false},
		{"a second colon", "7000000001:" + secret[:20] + ":" + secret[:14], false},
		{"a slash", "7000000001:" + secret[:20] + "/" + secret[:14], false},
		{"a path that climbs", "7000000001:" + secret + "/../../getMe", false},
		{"a query", "7000000001:" + secret + "?chat_id=1", false},
		{"a fragment", "7000000001:" + secret + "#fragment", false},
		{"an escape", "7000000001:" + secret[:20] + "%2F" + secret[:12], false},
		{"a dot", "7000000001:" + secret[:20] + "." + secret[:14], false},
		{"a host", "7000000001:" + secret[:15] + "@example.com/" + secret[:10], false},
		{"a space inside", "7000000001:" + secret[:20] + " " + secret[:14], false},
		{"a space before", " 7000000001:" + secret, false},
		{"a line break after", "7000000001:" + secret + "\n", false},
		{"a line break and a header", "7000000001:" + secret + "\r\nHost: example.com", false},
		{"a zero byte", "7000000001:" + secret[:20] + "\x00" + secret[:14], false},
		{"a letter of another script", "7000000001:" + secret[:20] + "é" + secret[:13], false},
		{"the prefix of the path", "bot7000000001:" + secret, false},
	} {
		for _, op := range operations() {
			t.Run(tc.name+", "+op.op, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				transport := newFake(t, answers(http.StatusOK, op.fine))

				err := op.call(t.Context(), transport.adapter(), channels.Credentials{Token: []byte(tc.token)})
				if tc.valid {
					c.Assert(err, qt.IsNil)
					c.Assert(strings.HasPrefix(transport.only(c).Path, "/bot"+tc.token+"/"), qt.IsTrue)
					c.Assert(strings.Count(transport.only(c).Path, "/"), qt.Equals, 2)
					return
				}
				c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnauthorized, Op: op.op})
				c.Assert(transport.requests(), qt.HasLen, 0)
			})
		}
	}
}

func TestAContextThatIsDoneMakesNoRequest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	for _, op := range operations() {
		c := qt.New(t)
		transport := newFake(t, answers(http.StatusOK, op.fine))

		err := op.call(ctx, transport.adapter(), auth())
		c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnavailable, Op: op.op})
		c.Assert(errors.Is(err, context.Canceled), qt.IsFalse, qt.Commentf("the caller tells a cancellation by its own context"))
		c.Assert(transport.requests(), qt.HasLen, 0, qt.Commentf("%s", op.op))
	}
}

// TestACallEndsWithItsContext cancels the caller's context while the
// request is with the transport. The request left, so a send may be out.
func TestACallEndsWithItsContext(t *testing.T) {
	t.Parallel()

	for _, op := range operations() {
		c := qt.New(t)
		ctx, cancel := context.WithCancel(t.Context())
		transport := newFake(t, func(req *http.Request) (*http.Response, error) {
			cancel()
			<-req.Context().Done()
			return nil, context.Cause(req.Context())
		})

		err := op.call(ctx, transport.adapter(), auth())
		c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnavailable, Op: op.op, Ambiguous: op.op == opSend})
		c.Assert(errors.Is(err, context.Canceled), qt.IsFalse)
		c.Assert(ctx.Err(), qt.ErrorIs, context.Canceled)
		c.Assert(transport.requests(), qt.HasLen, 1, qt.Commentf("%s", op.op))
	}
}
