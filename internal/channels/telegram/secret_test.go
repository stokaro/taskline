package telegram_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
)

// said returns every text an error gives of itself: its message, its
// forms under the verbs that print a value, and the same of each error it
// wraps.
func said(err error) []string {
	var out []string
	for ; err != nil; err = errors.Unwrap(err) {
		out = append(out, err.Error())
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			out = append(out, fmt.Sprintf(verb, err))
		}
	}
	return out
}

// TestNoErrorHoldsTheToken fails every operation in every way the adapter
// knows, with the token in every place something outside the adapter can
// put it: the error of the transport, which names the URL, the body and
// the headers of an answer, and the token itself when it has another
// shape. No text of the returned error holds the token or a part of it.
func TestNoErrorHoldsTheToken(t *testing.T) {
	t.Parallel()
	valid := credentials("7000000001", "k")
	token := string(valid.Token)
	address := pinnedScheme + "://" + pinnedHost + "/bot" + token + "/sendMessage"
	echo := func(status int) responder {
		return func(req *http.Request) (*http.Response, error) {
			resp := reply(status, `{"ok":false,"error_code":`+strconv.Itoa(status)+`,"description":"no bot at `+req.URL.String()+`"}`)
			resp.Header.Set("Location", req.URL.String())
			return resp, nil
		}
	}

	// An answered callback query needs no result, so the answer that
	// fails the others for theirs is told apart by its operation.
	results := operations()[:3]
	for _, op := range results {
		c := qt.New(t)
		transport := newFake(t, answers(http.StatusOK, `{"ok":true,"result":"`+token+`"}`))
		err := op.call(t.Context(), transport.adapter(), valid)
		c.Assert(err, qt.IsNotNil, qt.Commentf("%s", op.op))
		for _, text := range said(err) {
			c.Assert(text, qt.Not(qt.Contains), strings.Repeat("k", 8), qt.Commentf("%s", op.op))
		}
	}

	for _, tc := range []struct {
		name    string
		token   string
		respond responder
	}{
		{"an error of the transport that names the URL", token, fails(&url.Error{Op: "Post", URL: address, Err: io.ErrUnexpectedEOF})},
		{"an error of the transport that is the token", token, fails(errors.New(token))},
		{"a dial error that names the URL", token, fails(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to " + address)})},
		{"a deadline", token, fails(fmt.Errorf("Post %q: %w", address, context.DeadlineExceeded))},
		{"a body that breaks with the URL", token, func(*http.Request) (*http.Response, error) {
			resp := reply(http.StatusOK, "")
			resp.Body = &broken{part: strings.NewReader(token), readErr: errors.New("reading " + address), closeErr: errors.New(token)}
			return resp, nil
		}},
		{"a redirect to a URL with the token", token, echo(http.StatusFound)},
		{"401 that names the URL", token, echo(http.StatusUnauthorized)},
		{"400 that names the URL", token, echo(http.StatusBadRequest)},
		{"403 that names the URL", token, echo(http.StatusForbidden)},
		{"404 that names the URL", token, echo(http.StatusNotFound)},
		{"409 that names the URL", token, echo(http.StatusConflict)},
		{"429 that names the URL", token, echo(http.StatusTooManyRequests)},
		{"500 that names the URL", token, echo(http.StatusInternalServerError)},
		{"200 that is not ok and names the URL", token, echo(http.StatusOK)},
		{"an answer that is the token", token, answers(http.StatusOK, token)},
		{"an answer that is too long", token, tooLong},

		{"a token without a colon", strings.ReplaceAll(token, ":", ""), answers(http.StatusOK, "{}")},
		{"a token with a path", token + "/../getMe", answers(http.StatusOK, "{}")},
		{"a token with a line break", token + "\n", answers(http.StatusOK, "{}")},
		{"a secret of another shape", "a-secret-that-is-no-token/" + strings.Repeat("k", 35), answers(http.StatusOK, "{}")},
	} {
		for _, op := range operations() {
			t.Run(tc.name+", "+op.op, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				transport := newFake(t, tc.respond)

				err := op.call(t.Context(), transport.adapter(), channels.Credentials{Token: []byte(tc.token)})
				c.Assert(err, qt.IsNotNil)
				for _, text := range said(err) {
					c.Assert(text, qt.Not(qt.Contains), tc.token)
					c.Assert(text, qt.Not(qt.Contains), strings.Repeat("k", 8), qt.Commentf("a part of the secret"))
					c.Assert(text, qt.Not(qt.Contains), "7000000001", qt.Commentf("the ID of the bot"))
					c.Assert(text, qt.Not(qt.Contains), pinnedHost, qt.Commentf("a URL"))
				}
				var transportErr *url.Error
				c.Assert(errors.As(err, &transportErr), qt.IsFalse)
			})
		}
	}
}

// TestCanceledCallsHoldNoToken covers the failures that need a context:
// one that is done before the call and one that ends during it.
func TestCanceledCallsHoldNoToken(t *testing.T) {
	t.Parallel()
	valid := credentials("7000000001", "k")

	for _, op := range operations() {
		c := qt.New(t)
		done, cancel := context.WithCancel(t.Context())
		cancel()
		during, stop := context.WithCancel(t.Context())
		transport := newFake(t, func(req *http.Request) (*http.Response, error) {
			stop()
			<-req.Context().Done()
			return nil, &url.Error{Op: "Post", URL: req.URL.String(), Err: context.Cause(req.Context())}
		})

		for _, ctx := range []context.Context{done, during} {
			err := op.call(ctx, transport.adapter(), valid)
			c.Assert(err, qt.IsNotNil)
			for _, text := range said(err) {
				c.Assert(text, qt.Not(qt.Contains), strings.Repeat("k", 8), qt.Commentf("%s", op.op))
				c.Assert(text, qt.Not(qt.Contains), pinnedHost, qt.Commentf("%s", op.op))
			}
		}
	}
}
