package local_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const abandonMsg = "abandon a request that did not end within the drain grace"

// stuck is a handler that never returns, as a loop that does not look at
// its context would, until the test ends. It hands the context it runs
// under to the test.
type stuck struct {
	ctx     chan context.Context
	release chan struct{}
}

func newStuck(c *qt.C) *stuck {
	h := &stuck{ctx: make(chan context.Context, 1), release: make(chan struct{})}
	c.Cleanup(func() { close(h.release) })
	return h
}

func (h *stuck) run(ctx context.Context) {
	h.ctx <- ctx
	<-h.release
}

// awaitServe returns the result of Serve from done, or fails the test when
// Serve does not return within bubbleLimit.
func awaitServe(c *qt.C, done <-chan error) error {
	c.Helper()
	return awaitServeWithin(c, done, bubbleLimit)
}

// awaitServeWithin returns the result of Serve from done, or fails the
// test when Serve does not return within limit.
func awaitServeWithin(c *qt.C, done <-chan error, limit time.Duration) error {
	c.Helper()
	timer := clock.Real{}.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C():
		c.Fatalf("Serve did not return within %v", limit)
		return nil
	}
}

// count waits up to realLimit for n values on ch, and stops the test
// otherwise.
func count(c *qt.C, ch <-chan struct{}, n int, msg string) {
	c.Helper()
	timer := clock.Real{}.NewTimer(realLimit)
	defer timer.Stop()
	for i := range n {
		select {
		case <-ch:
		case <-timer.C():
			c.Fatalf("%s: %d of %d", msg, i, n)
		}
	}
}

// TestADrainAbandonsARequestThatDoesNotEnd serves a request whose handler
// never returns and one that ends within the drain grace, then drains the
// server, as a stop does or as an honored drain request for a handoff
// does. The drain answers the request that ends, and once the grace has
// passed it stops waiting for the other: its context ends with
// ErrAbandoned, its connection closes without an answer, Serve returns,
// and the log and Abandoned name its method and request ID.
func TestADrainAbandonsARequestThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	for _, handoff := range []bool{false, true} {
		name := "stop"
		if handoff {
			name = "handoff"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				const grace = 3 * time.Second
				logs := &logRecorder{}
				fake := newFake(c)
				hang := newStuck(c)
				slow := make(chan struct{})
				fake.list = func(ctx context.Context, q application.ListTasks) (application.TaskPage, error) {
					if q.Limit == 1 {
						hang.run(ctx)
						return application.TaskPage{}, ctx.Err()
					}
					close(slow)
					timer := clock.Real{}.NewTimer(grace - time.Second)
					defer timer.Stop()
					<-timer.C()
					return application.TaskPage{}, nil
				}
				s := newServerWith(c, fake, func(cfg *local.Config) {
					anyPeer(cfg)
					cfg.Logger, cfg.DrainGrace = logs.logger(), grace
					cfg.Drainer = &fakeDrainer{decide: func(context.Context) (local.DrainDecision, error) {
						return local.DrainDecision{Target: "sha256:next"}, nil
					}}
				})
				l := newChanListener()
				done := serveOn(c, s, l)
				p, q, owner := l.dial(c), l.dial(c), l.dial(c)
				for _, peer := range []*peer{p, q, owner} {
					peer.hello()
				}
				p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID, Limit: 1}))
				ctx := <-hang.ctx
				q.send(request(c, 2, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
				<-slow

				clk := clock.Real{}
				start := clk.Now()
				if handoff {
					c.Assert(result[ipc.DrainResult](c, owner.call(3, ipc.MethodDrain, nil)), qt.DeepEquals,
						ipc.DrainResult{State: ipc.StateDraining, Target: "sha256:next"})
				} else {
					s.Drain()
				}
				c.Assert(q.recv().Error, qt.IsNil, qt.Commentf("a request that ends within the grace is answered"))
				c.Assert(s.Abandoned(), qt.IsNil, qt.Commentf("the grace has not passed"))

				c.Assert(awaitServe(c, done), qt.IsNil)
				c.Assert(clk.Now().Sub(start), qt.Equals, grace, qt.Commentf("Serve returns once the grace has passed"))
				c.Assert(context.Cause(ctx), qt.ErrorIs, local.ErrAbandoned)
				_, err := p.frames.Next()
				c.Assert(err, qt.IsNotNil, qt.Commentf("the connection closes without an answer"))

				rid := application.RequestID(ctx)
				err = s.Abandoned()
				c.Assert(err, qt.ErrorIs, local.ErrAbandoned)
				c.Assert(err, qt.ErrorMatches,
					`stopped waiting for the requests that did not end within 3s of the drain: tasks.list \(request `+rid+`\)`)
				entries := logs.find(abandonMsg)
				c.Assert(entries, qt.HasLen, 1)
				c.Assert(entries[0].Level.String(), qt.Equals, "ERROR")
				c.Assert(entries[0].Attrs, qt.DeepEquals, map[string]string{"method": "tasks.list", "request_id": rid, "grace": "3s"})
			})
		})
	}
}

// TestADrainAbandonsAHelloThatDoesNotEnd has a hello whose credential
// check never returns, which holds the session's reader, and checks that
// the drain stops waiting for it at the grace and names it. The default
// grace is the longest request deadline plus the write timeout of its
// answer, so a handler that honors its context always ends within it; at
// that grace the hello's own deadline has ended first. A grace shorter
// than the hello timeout ends its context with ErrAbandoned.
func TestADrainAbandonsAHelloThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		grace time.Duration
		cause error
	}{
		{name: "default grace", grace: local.DefaultDrainGrace, cause: context.DeadlineExceeded},
		{name: "short grace", grace: 2 * time.Second, cause: local.ErrAbandoned},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				logs := &logRecorder{}
				fake := newFake(c)
				hang := newStuck(c)
				fake.auth = func(ctx context.Context, _, _ string) (application.Actor, application.Client, error) {
					hang.run(ctx)
					return application.Actor{}, application.Client{}, ctx.Err()
				}
				s := newServerWith(c, fake, func(cfg *local.Config) {
					anyPeer(cfg)
					cfg.Logger, cfg.DrainGrace = logs.logger(), tc.grace
				})
				l := newChanListener()
				done := serveOn(c, s, l)
				p := l.dial(c)
				p.send(request(c, 1, ipc.MethodHello, clientHello("codex-personal")))
				ctx := <-hang.ctx

				clk := clock.Real{}
				start := clk.Now()
				s.Drain()
				c.Assert(awaitServe(c, done), qt.IsNil)
				c.Assert(clk.Now().Sub(start), qt.Equals, tc.grace)
				c.Assert(local.DefaultDrainGrace, qt.Equals, ipc.MaxTimeout+10*time.Second)
				c.Assert(context.Cause(ctx), qt.ErrorIs, tc.cause)
				rid := application.RequestID(ctx)
				c.Assert(s.Abandoned(), qt.ErrorMatches,
					`stopped waiting for the requests that did not end within `+tc.grace.String()+
						` of the drain: hello \(request `+rid+`\)`)
				c.Assert(logs.find(abandonMsg), qt.HasLen, 1)
			})
		})
	}
}

// TestADrainAbandonsRequestsInTheirOrder has two connections each with a
// request that does not end, and checks that the error names them in the
// order they began.
func TestADrainAbandonsRequestsInTheirOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		hang := newStuck(c)
		hang.ctx = make(chan context.Context, 2)
		fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
			hang.run(ctx)
			return application.TaskPage{}, ctx.Err()
		}
		fake.create = func(ctx context.Context, _ application.CreateTask) (application.MutationResult, error) {
			hang.run(ctx)
			return application.MutationResult{}, ctx.Err()
		}
		s := newServerWith(c, fake, func(cfg *local.Config) {
			anyPeer(cfg)
			cfg.DrainGrace = time.Second
		})
		l := newChanListener()
		done := serveOn(c, s, l)
		p, q := l.dial(c), l.dial(c)
		p.hello()
		q.hello()
		q.send(request(c, 1, ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: wsID, IdempotencyKey: keyA, Title: "t"}))
		first := application.RequestID(<-hang.ctx)
		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		second := application.RequestID(<-hang.ctx)

		s.Drain()
		c.Assert(awaitServe(c, done), qt.IsNil)
		c.Assert(s.Abandoned(), qt.ErrorMatches, `stopped waiting for the requests that did not end within 1s of the drain: `+
			`tasks.create \(request `+first+`\), tasks.list \(request `+second+`\)`)
	})
}

// TestADrainAbandonsADrainDecisionThatDoesNotEnd has a Drainer that never
// decides and a stop that begins while it decides. The decision counts as
// a running request, so the stop waits for it, but only for the grace:
// its context ends with ErrAbandoned, and Abandoned names it with the
// request ID of the drain request that started it, whose client gave up.
func TestADrainAbandonsADrainDecisionThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		hang := newStuck(c)
		drainer := &fakeDrainer{decide: func(ctx context.Context) (local.DrainDecision, error) {
			hang.run(ctx)
			return local.DrainDecision{}, ctx.Err()
		}}
		s := newServerWith(c, newFake(c), func(cfg *local.Config) {
			anyPeer(cfg)
			cfg.Drainer, cfg.DrainGrace = drainer, 2*time.Second
		})
		l := newChanListener()
		done := serveOn(c, s, l)
		p := l.dial(c)
		frame, err := json.Marshal(ipc.Request{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("1"), Method: ipc.MethodDrain, TimeoutMS: 100})
		c.Assert(err, qt.IsNil)
		p.send(string(frame))
		ctx := <-hang.ctx
		c.Assert(code(c, p.recv()), qt.Equals, ipc.CodeCanceled)

		s.Drain()
		c.Assert(awaitServe(c, done), qt.IsNil)
		c.Assert(context.Cause(ctx), qt.ErrorIs, local.ErrAbandoned)
		c.Assert(s.Abandoned(), qt.ErrorMatches, `stopped waiting for the requests that did not end within 2s of the drain: `+
			`drain decision \(request `+application.RequestID(ctx)+`\)`)
	})
}

// TestServeConnReturnsWhenADrainAbandonsItsRequest serves one connection
// with ServeConn, without Serve, and checks that it returns once the
// drain abandons the request it runs.
func TestServeConnReturnsWhenADrainAbandonsItsRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		hang := newStuck(c)
		fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
			hang.run(ctx)
			return application.TaskPage{}, ctx.Err()
		}
		s := newServerWith(c, fake, func(cfg *local.Config) { cfg.DrainGrace = time.Second })
		client, server := net.Pipe()
		c.Cleanup(func() { c.Check(client.Close(), qt.IsNil) })
		served := make(chan error, 1)
		go func() {
			s.ServeConn(c.Context(), server)
			served <- nil
		}()
		p := newPeer(c, client, bubbleLimit)
		p.hello()
		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		ctx := <-hang.ctx

		s.Drain()
		c.Assert(awaitServe(c, served), qt.IsNil)
		c.Assert(context.Cause(ctx), qt.ErrorIs, local.ErrAbandoned)
		c.Assert(s.Abandoned(), qt.ErrorIs, local.ErrAbandoned)
	})
}

// TestAClientThatStopsReadingCausesNoAbandonment drains a server with
// the default grace while a request ends 1 s before the longest request
// deadline and its client has stopped reading. The answer's write then
// takes its whole timeout, 10 s, which ends past the request deadline.
// The default grace covers both, so the drain waits until the write
// times out and the connection closes, Serve returns nil and nothing is
// abandoned: a client that stops reading does not make the core report
// an abandonment or exit with its status.
func TestAClientThatStopsReadingCausesNoAbandonment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		logs := &logRecorder{}
		fake := newFake(c)
		const runs = ipc.MaxTimeout - time.Second
		fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
			timer := clock.Real{}.NewTimer(runs)
			defer timer.Stop()
			<-timer.C()
			return application.TaskPage{}, nil
		}
		s := newServerWith(c, fake, func(cfg *local.Config) {
			anyPeer(cfg)
			cfg.Logger = logs.logger()
		})
		l := newChanListener()
		done := serveOn(c, s, l)
		p := l.dial(c)
		p.hello()
		clk := clock.Real{}
		start := clk.Now()
		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		synctest.Wait()

		s.Drain()
		c.Assert(awaitServe(c, done), qt.IsNil)
		c.Assert(clk.Now().Sub(start), qt.Equals, runs+10*time.Second, qt.Commentf("the answer's write timed out"))
		c.Assert(clk.Now().Sub(start) < local.DefaultDrainGrace, qt.IsTrue)
		later := clock.Real{}.NewTimer(local.DefaultDrainGrace)
		<-later.C()
		c.Assert(s.Abandoned(), qt.IsNil)
		c.Assert(logs.find(abandonMsg), qt.HasLen, 0)
		_, err := p.frames.Next()
		c.Assert(err, qt.IsNotNil, qt.Commentf("the connection closed without the answer"))
	})
}

// TestADrainThatFinishesAbandonsNothing drains a server whose request
// ends just before the grace passes: the request is answered, and
// nothing is abandoned, then or later.
func TestADrainThatFinishesAbandonsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		const grace = 2 * time.Second
		logs := &logRecorder{}
		fake := newFake(c)
		started := make(chan context.Context, 1)
		fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
			started <- ctx
			timer := clock.Real{}.NewTimer(grace - time.Nanosecond)
			defer timer.Stop()
			<-timer.C()
			return application.TaskPage{}, nil
		}
		s := newServerWith(c, fake, func(cfg *local.Config) {
			anyPeer(cfg)
			cfg.Logger, cfg.DrainGrace = logs.logger(), grace
		})
		l := newChanListener()
		done := serveOn(c, s, l)
		p := l.dial(c)
		p.hello()
		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		ctx := <-started

		s.Drain()
		c.Assert(p.recv().Error, qt.IsNil)
		c.Assert(awaitServe(c, done), qt.IsNil)
		later := clock.Real{}.NewTimer(2 * grace)
		<-later.C()
		c.Assert(s.Abandoned(), qt.IsNil)
		c.Assert(context.Cause(ctx), qt.Not(qt.ErrorIs), local.ErrAbandoned)
		c.Assert(logs.find(abandonMsg), qt.HasLen, 0)
	})
}

// TestAnswersThatWaitToBeWrittenAreNotAbandoned runs eight requests on
// one connection, as many as a connection runs at once, whose client does
// not read. Every handler has returned when the drain begins, so the
// answers wait for the connection: the first in its write, the others
// behind it. The grace passes while they wait. The drain then closes the
// connection without the answers, but it reports and logs no request,
// since none was left running: a client that reads slowly does not make
// the core report an abandonment. The test runs in real time, because in
// a synctest bubble the answers that wait for the connection's writer are
// not durably blocked and the fake clock would not move.
func TestAnswersThatWaitToBeWrittenAreNotAbandoned(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	// The grace starts once every handler has returned, so it only has to
	// cover the encoding of their answers.
	const grace = realLimit / 4
	logs := &logRecorder{}
	fake := newFake(c)
	started, returned, gate := make(chan struct{}, 8), make(chan struct{}, 8), make(chan struct{})
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		started <- struct{}{}
		<-gate
		returned <- struct{}{}
		return application.TaskPage{}, nil
	}
	s := newServerWith(c, fake, func(cfg *local.Config) {
		anyPeer(cfg)
		cfg.Logger, cfg.DrainGrace = logs.logger(), grace
	})
	l := newChanListener()
	done := serveOn(c, s, l)
	p := l.dial(c)
	p.limit = realLimit
	p.hello()
	for i := 1; i <= 8; i++ {
		p.send(request(c, i, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
	}
	count(c, started, 8, "the requests did not start")
	close(gate)
	count(c, returned, 8, "the handlers did not return")

	clk := clock.Real{}
	start := clk.Now()
	s.Drain()
	c.Assert(awaitServeWithin(c, done, grace+realLimit), qt.IsNil)
	c.Assert(clk.Now().Sub(start) >= grace, qt.IsTrue, qt.Commentf("the answers held the drain until the grace"))
	c.Assert(s.Abandoned(), qt.IsNil)
	c.Assert(logs.find(abandonMsg), qt.HasLen, 0)
	// The connection closes. Serve does not wait for the close, so an
	// answer still under way may come first.
	ended := false
	for range 9 {
		if ended = p.ends(); ended {
			break
		}
	}
	c.Assert(ended, qt.IsTrue, qt.Commentf("the connection closes"))
}

// TestARequestThatWaitsForASlotIsRefusedByTheDrain sends nine requests on
// one connection, one more than a connection runs at once, and drains the
// server. Every handler honors its context and ends just after its
// deadline. The ninth still waited for a slot when the drain began, so it
// never runs: once a slot frees, it is refused as on any draining server,
// and nothing is abandoned. Had it begun once a slot freed, its deadline
// would have started 10 s into the drain and ended past the grace. The
// refusal races with the end of the drain: once the eighth request has
// ended the server has drained and closes the connection, as it does for
// any request it reads at that moment, so the refusal may not come.
func TestARequestThatWaitsForASlotIsRefusedByTheDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		logs := &logRecorder{}
		fake := newFake(c)
		var started atomic.Int32
		fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
			started.Add(1)
			<-ctx.Done()
			// It rolls back and logs, which takes a moment.
			timer := clock.Real{}.NewTimer(time.Millisecond)
			defer timer.Stop()
			<-timer.C()
			return application.TaskPage{}, ctx.Err()
		}
		s := newServerWith(c, fake, func(cfg *local.Config) {
			anyPeer(cfg)
			cfg.Logger = logs.logger()
		})
		l := newChanListener()
		done := serveOn(c, s, l)
		p := l.dial(c)
		p.hello()
		for i := 1; i <= 9; i++ {
			p.send(request(c, i, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		}
		synctest.Wait()
		c.Assert(started.Load(), qt.Equals, int32(8), qt.Commentf("the ninth waits for a slot"))

		s.Drain()
		got := map[string]ipc.Code{}
		for range 10 {
			frame, err := p.frames.Next()
			if err != nil {
				break
			}
			var r ipc.Response
			c.Assert(json.Unmarshal(frame, &r), qt.IsNil)
			got[string(r.ID)] = code(c, r)
		}
		want := map[string]ipc.Code{}
		for i := 1; i <= 8; i++ {
			want[strconv.Itoa(i)] = ipc.CodeCanceled
		}
		if _, ok := got["9"]; ok {
			want["9"] = ipc.CodeTemporarilyUnavailable
		}
		c.Assert(got, qt.DeepEquals, want)
		c.Assert(awaitServe(c, done), qt.IsNil)
		c.Assert(s.Abandoned(), qt.IsNil)
		c.Assert(logs.find(abandonMsg), qt.HasLen, 0)
	})
}

// TestARequestThatEndsAsTheGracePasses ends a request at the instant the
// grace passes. The end of the drain and the grace are then due at once,
// and the grace may fire after the server has drained; it then does
// nothing, and the server, which drained once, stays drained. Which comes
// first is up to the scheduler, so the test repeats the race.
func TestARequestThatEndsAsTheGracePasses(t *testing.T) {
	t.Parallel()
	const grace = 2 * time.Second
	for range 200 {
		synctest.Test(t, func(t *testing.T) {
			c := qt.New(t)
			fake := newFake(c)
			fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
				timer := clock.Real{}.NewTimer(grace)
				defer timer.Stop()
				<-timer.C()
				return application.TaskPage{}, nil
			}
			s := newServerWith(c, fake, func(cfg *local.Config) { anyPeer(cfg); cfg.DrainGrace = grace })
			l := newChanListener()
			done := serveOn(c, s, l)
			p := l.dial(c)
			p.hello()
			p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
			synctest.Wait()

			s.Drain()
			// The answer comes, or the connection closes without it.
			if _, err := p.frames.Next(); err != nil {
				c.Logf("the connection closed without the answer: %v", err)
			}
			c.Assert(awaitServe(c, done), qt.IsNil)
			later := clock.Real{}.NewTimer(2 * grace)
			defer later.Stop()
			<-later.C()
		})
	}
}
