package telegram_test

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/telegram"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// silent is a responder of a provider that never answers: it holds the
// request until its context is done.
func silent(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, context.Cause(req.Context())
}

// TestCallsEndAtTheirDeadline runs each operation against a provider that
// never answers, on the fake clock of a synctest bubble: a call that does
// not wait for updates gives up after 30 seconds, and a Receive ten
// seconds after the wait it asked for.
func TestCallsEndAtTheirDeadline(t *testing.T) {
	t.Parallel()
	ops := operations()
	receive := func(wait time.Duration) func(context.Context, *telegram.Adapter, channels.Credentials) error {
		return func(ctx context.Context, a *telegram.Adapter, auth channels.Credentials) error {
			_, err := a.Receive(ctx, auth, 41, wait)
			return err
		}
	}

	for _, tc := range []struct {
		name string
		op   string
		call func(context.Context, *telegram.Adapter, channels.Credentials) error
		want time.Duration
	}{
		{"identify", opIdentify, ops[0].call, 30 * time.Second},
		{"send", opSend, ops[1].call, 30 * time.Second},
		{"answer", opAnswer, ops[3].call, 30 * time.Second},
		{"receive without a wait", opReceive, receive(0), 10 * time.Second},
		{"receive with a wait", opReceive, receive(25 * time.Second), 35 * time.Second},
		{"receive with a wait of a fraction", opReceive, receive(25*time.Second + 900*time.Millisecond), 35 * time.Second},
		{"receive with the longest wait", opReceive, receive(time.Hour), 60 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				transport := newFake(t, silent)
				start := clock.Real{}.Now()

				err := tc.call(t.Context(), transport.adapter(), auth())
				c.Assert(clock.Real{}.Now().Sub(start), qt.Equals, tc.want)
				c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{
					Code: domain.FaultUnavailable, Op: tc.op, Ambiguous: tc.op == opSend,
				})
				c.Assert(transport.requests(), qt.HasLen, 1)
			})
		})
	}
}

// TestACallEndsAtTheDeadlineOfItsCaller checks that the adapter's own
// bound does not replace a shorter one of the caller.
func TestACallEndsAtTheDeadlineOfItsCaller(t *testing.T) {
	t.Parallel()

	for _, op := range operations() {
		t.Run(op.op, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				transport := newFake(t, silent)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				start := clock.Real{}.Now()

				err := op.call(ctx, transport.adapter(), auth())
				c.Assert(clock.Real{}.Now().Sub(start), qt.Equals, 5*time.Second)
				c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{
					Code: domain.FaultUnavailable, Op: op.op, Ambiguous: op.op == opSend,
				})
				c.Assert(ctx.Err(), qt.ErrorIs, context.DeadlineExceeded, qt.Commentf("the caller sees its own deadline"))
			})
		})
	}
}

// TestReceiveOutlastsItsWait checks that the answer of a wait that passed
// without an update still arrives: the Bot API answers at the end of the
// wait, and the exchange has ten seconds more than that.
func TestReceiveOutlastsItsWait(t *testing.T) {
	t.Parallel()
	const wait = 25 * time.Second

	for _, tc := range []struct {
		name string
		// after is how long the provider takes to answer.
		after time.Duration
		fault bool
	}{
		{"an answer at the end of the wait", wait, false},
		{"an answer nine seconds late", wait + 9*time.Second, false},
		{"an answer eleven seconds late", wait + 11*time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				transport := newFake(t, func(req *http.Request) (*http.Response, error) {
					if err := clock.Sleep(req.Context(), clock.Real{}, tc.after); err != nil {
						return nil, err
					}
					return reply(http.StatusOK, `{"ok":true,"result":[]}`), nil
				})
				start := clock.Real{}.Now()

				got, err := transport.adapter().Receive(t.Context(), auth(), 41, wait)
				c.Assert(got, qt.HasLen, 0)
				if tc.fault {
					c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnavailable, Op: opReceive})
					c.Assert(clock.Real{}.Now().Sub(start), qt.Equals, wait+10*time.Second)
					return
				}
				c.Assert(err, qt.IsNil)
				c.Assert(clock.Real{}.Now().Sub(start), qt.Equals, tc.after)
			})
		})
	}
}
