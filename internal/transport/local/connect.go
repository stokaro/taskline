package local

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// HandoffWait bounds how long [Connect] waits for a core that replaces
// itself or opens its store. The old image finishes its running requests
// within their deadlines of at most 10 s, and writing an answer may take
// 10 s more; starting the new image takes a fraction of a second, unless
// it migrates the store, which can take longer. Connect then fails, and
// the client tries again later.
const HandoffWait = 30 * time.Second

// handoffPoll is how often Connect looks for the new image.
const handoffPoll = 50 * time.Millisecond

// ErrHandoffTimeout classifies a [Connect] that waited [HandoffWait] for a
// core that replaces itself.
var ErrHandoffTimeout = errx.NewSentinel("the core did not come back from its handoff")

// ErrStartTimeout classifies a [Connect] that waited [HandoffWait] for a
// core that holds the lock and answered temporarily_unavailable, as a core
// that opens its store does.
var ErrStartTimeout = errx.NewSentinel("the core did not finish starting")

// Connect opens a session with the core of the store in l. Each attempt
// checks the runtime directory and the socket the way the core created
// them ([runtime.Verify]), so nothing is sent to a socket that another
// user could have put in place, and then opens the session with dial.
//
// Connect follows the client rule of the handoff (docs/api-and-mcp.md,
// "Handoff"; [runtime.HandoffPending]). While the handoff marker lies next
// to the socket and the lock in the data directory is held, the core is
// replacing itself with the binary at its launch path, so a failed attempt
// means that the new image does not serve yet, not that the store has no
// core: a missing socket, a refused connection, a dial or hello that ran
// out of time, a socket not yet restricted to its owner
// ([runtime.ErrSocketMode]), a hello answered with temporarily_unavailable
// by a core that opens its store ([AnswerStarting]), and a core that
// drains. Connect then tries again every 50 ms for up to [HandoffWait],
// and fails with an error classified [ErrHandoffTimeout] after that. Only
// an endpoint that is not the user's fails at once ([runtime.ErrInsecure]
// other than ErrSocketMode). When an attempt failed while the marker was
// there and the marker is gone when Connect looks, the new image may have
// begun to serve in between, so Connect tries once more.
//
// A core that opens its store without a handoff, in an ordinary start,
// answers hello with temporarily_unavailable too. When that is the answer
// and the lock is held, Connect also tries again every 50 ms for up to
// HandoffWait, and then fails with the last answer, classified
// [ErrStartTimeout]. A core at its connection limit gives the same answer
// and is waited for the same way.
//
// Otherwise it returns the first attempt's result: a missing socket as
// [runtime.ErrNotFound], a socket nobody listens on as [ErrUnavailable],
// a temporarily_unavailable [*CallError] from a core that no longer holds
// the lock, and a core that drains to stop as a session whose requests
// get temporarily_unavailable.
func Connect(
	ctx context.Context, l runtime.Layout, c clock.Clock, dial func(ctx context.Context, socket string) (*Client, error),
) (*Client, error) {
	deadline := c.Now().Add(HandoffWait)
	waited := false
	for {
		cl, err := connectOnce(ctx, l, dial)
		if err == nil && cl.Hello().State != ipc.StateDraining {
			return cl, nil
		}
		if errors.Is(err, runtime.ErrInsecure) && !errors.Is(err, runtime.ErrSocketMode) {
			return nil, err
		}
		back, timeout, berr := comingBack(l, c, err)
		if berr != nil {
			return nil, errors.Join(err, berr, closeClient(cl))
		}
		if !back && !waited {
			return cl, err
		}
		if cerr := closeClient(cl); cerr != nil {
			return nil, cerr
		}
		if !back {
			// The marker went away, or the starting core let go of the
			// lock, after the attempt failed: the core may serve by now.
			waited = false
			continue
		}
		waited = true
		if !c.Now().Before(deadline) {
			return nil, timeout(err)
		}
		if serr := clock.Sleep(ctx, c, handoffPoll); serr != nil {
			return nil, errx.Wrap("wait for the core to come back from its handoff", serr)
		}
	}
}

// comingBack reports whether a core that the failed attempt err did not
// reach is coming back: the marker lies next to the socket and the lock is
// held, or the core is starting, that is, it answered hello with
// temporarily_unavailable, as a core that opens its store does, and holds
// the lock. When it is, timeout makes the error for a Connect that waited
// HandoffWait from the last attempt's error. The answer is a boolean, not
// a kind to compare, so that no mutant of a comparison makes Connect retry
// without end.
func comingBack(l runtime.Layout, c clock.Clock, err error) (back bool, timeout func(last error) error, _ error) {
	pending, perr := runtime.HandoffPending(l)
	if perr != nil || pending {
		return pending, func(error) error { return handoffTimeout(l, c) }, perr
	}
	ce, ok := errors.AsType[*CallError](err)
	if !ok || ce.Code() != ipc.CodeTemporarilyUnavailable {
		return false, nil, nil
	}
	held, perr := runtime.LockHeld(l.Lock)
	return held, startTimeout, perr
}

// startTimeout is the error of a Connect that waited HandoffWait for a
// core that holds the lock and kept answering last.
func startTimeout(last error) error {
	return errx.Wrap("the core holds the lock but did not accept a session within "+HandoffWait.String(), last, ErrStartTimeout)
}

func connectOnce(ctx context.Context, l runtime.Layout, dial func(ctx context.Context, socket string) (*Client, error)) (*Client, error) {
	if err := runtime.Verify(l); err != nil {
		return nil, err
	}
	return dial(ctx, l.Socket)
}

// closeClient closes cl when it is a session.
func closeClient(cl *Client) error {
	if cl == nil {
		return nil
	}
	return cl.Close()
}

// handoffTimeout describes a handoff that did not finish in time, with the
// process ID and the age of the marker when it can be read. A new image
// that migrates the store can take longer than Connect waits, so the
// message does not advise stopping the core.
func handoffTimeout(l runtime.Layout, c clock.Clock) error {
	who, since := "the core", ""
	if m, err := runtime.ReadMarker(l); err == nil {
		who += " (PID " + strconv.Itoa(m.PID) + ")"
		if !m.Time.IsZero() {
			since = " " + c.Now().Sub(m.Time).Round(time.Second).String() + " ago"
		}
	}
	return errx.Classify(errors.New(who+" began replacing itself with the binary at its launch path"+since+
		" and did not accept a session within "+HandoffWait.String()+"; it may be migrating the store, which can take "+
		"longer: see its log and try again later"), ErrHandoffTimeout)
}
