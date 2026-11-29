package local_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeDrainer answers drain requests with decide and counts them.
type fakeDrainer struct {
	decide func(ctx context.Context) (local.DrainDecision, error)

	mu    sync.Mutex
	calls int
}

func (f *fakeDrainer) DecideDrain(ctx context.Context) (local.DrainDecision, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return f.decide(ctx)
}

func (f *fakeDrainer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func refusing(reason ipc.RefusalReason, msg string) *fakeDrainer {
	return &fakeDrainer{decide: func(context.Context) (local.DrainDecision, error) {
		return local.DrainDecision{Refusal: &ipc.DrainRefusal{Reason: reason, Message: msg}}, nil
	}}
}

func withDrainer(d local.Drainer) func(*local.Config) {
	return func(cfg *local.Config) { cfg.Drainer = d }
}

func TestRefusedDrainKeepsTheServerRunning(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	drainer := refusing(ipc.RefusalUnchanged, "the binary at /opt/taskline is the running build")
	fake := newFake(c)
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		return application.TaskPage{}, nil
	}
	s := newServerWith(c, fake, withDrainer(drainer))
	p := connect(c, s)
	p.hello()

	want := ipc.DrainResult{State: ipc.StateRunning, Refusal: &ipc.DrainRefusal{
		Reason: ipc.RefusalUnchanged, Message: "the binary at /opt/taskline is the running build",
	}}
	c.Assert(result[ipc.DrainResult](c, p.call(1, ipc.MethodDrain, nil)), qt.DeepEquals, want)
	c.Assert(result[ipc.DrainResult](c, p.call(2, ipc.MethodDrain, ipc.DrainParams{API: new(ipc.Supported())})), qt.DeepEquals, want,
		qt.Commentf("a client that speaks a version of the core uses it"))
	c.Assert(drainer.count(), qt.Equals, 2, qt.Commentf("each drain is decided anew"))
	c.Assert(result[ipc.HelloResult](c, p.call(3, ipc.MethodHello, helloParams())).State, qt.Equals, ipc.StateRunning)
	r := p.call(4, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID})
	c.Assert(r.Error, qt.IsNil, qt.Commentf("requests still run"))
	select {
	case <-s.Drained():
		c.Fatal("a refused drain drained the server")
	default:
	}
}

func TestRefusedDrainOfAClientOfAnotherVersion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	drainer := refusing(ipc.RefusalSchemaUnsupported, "the binary at /opt/taskline opens store schema versions 1 to 1")
	p := connect(c, newServerWith(c, newFake(c), withDrainer(drainer)))

	newer := ipc.VersionRange{Min: ipc.Version{Major: 2}, Max: ipc.Version{Major: 2, Minor: 3}}
	r := p.call(1, ipc.MethodDrain, ipc.DrainParams{API: &newer})
	c.Assert(code(c, r), qt.Equals, ipc.CodeIncompatibleVersion)
	c.Assert(r.Error.Message, qt.Equals, "the running core (PID 4242) speaks protocol versions 1.0 to 1.0, which this client "+
		"does not, and it was not replaced: the binary at /opt/taskline opens store schema versions 1 to 1; stop it, for "+
		"example with: kill 4242, and start the core again")
	c.Assert(r.Error.Data.Retryable, qt.IsFalse)
	c.Assert(*r.Error.Data.Supported, qt.Equals, ipc.Supported())

	r = p.call(2, ipc.MethodHello, ipc.HelloParams{Client: ipc.ClientInfo{Name: "test"}, API: newer})
	c.Assert(r.Error.Message, qt.Equals, "the client and the server have no protocol version in common",
		qt.Commentf("hello keeps its own message"))
}

// TestDrainRefusedForMaintenanceOfAClientOfAnotherVersion: a core in
// maintenance hands off once the operation ends, so the client is told to
// drain again then, not to stop the core.
func TestDrainRefusedForMaintenanceOfAClientOfAnotherVersion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	drainer := refusing(ipc.RefusalMaintenance, "a maintenance operation is running")
	p := connect(c, newServerWith(c, newFake(c), withDrainer(drainer)))

	newer := ipc.VersionRange{Min: ipc.Version{Major: 2}, Max: ipc.Version{Major: 2}}
	r := p.call(1, ipc.MethodDrain, ipc.DrainParams{API: &newer})
	c.Assert(code(c, r), qt.Equals, ipc.CodeIncompatibleVersion)
	c.Assert(r.Error.Message, qt.Equals, "the running core (PID 4242) speaks protocol versions 1.0 to 1.0, which this client "+
		"does not, and it was not replaced: a maintenance operation is running; wait for the operation to end and drain again")
}

// blockedDrainer decides once release is closed, with decision.
func blockedDrainer(decision local.DrainDecision) (d *fakeDrainer, started <-chan struct{}, release chan<- struct{}) {
	start, rel := make(chan struct{}), make(chan struct{})
	once := sync.OnceFunc(func() { close(start) })
	return &fakeDrainer{decide: func(context.Context) (local.DrainDecision, error) {
		once()
		<-rel
		return decision, nil
	}}, start, rel
}

func TestConcurrentDrainsShareOneDecision(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		refusal := &ipc.DrainRefusal{Reason: ipc.RefusalUnchanged, Message: "unchanged"}
		drainer, started, release := blockedDrainer(local.DrainDecision{Refusal: refusal})
		s := newServerWith(c, newFake(c), withDrainer(drainer))
		a := connectInBubble(c.Context(), c, s)
		b := connectInBubble(c.Context(), c, s)
		a.send(request(c, 1, ipc.MethodDrain, nil))
		<-started
		b.send(request(c, 1, ipc.MethodDrain, nil))
		synctest.Wait()
		close(release)

		want := ipc.DrainResult{State: ipc.StateRunning, Refusal: refusal}
		c.Assert(result[ipc.DrainResult](c, a.recv()), qt.DeepEquals, want)
		c.Assert(result[ipc.DrainResult](c, b.recv()), qt.DeepEquals, want)
		c.Assert(drainer.count(), qt.Equals, 1, qt.Commentf("the second request shares the decision being made"))
	})
}

// TestDrainRequestEndsAtItsDeadline: a client whose deadline passes while
// the core decides gets ipc.CodeCanceled, not a refusal, and the decision goes on
// without that deadline. The server does not finish draining before it
// ends.
func TestDrainRequestEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		start, release := make(chan struct{}), make(chan struct{})
		var decided error
		drainer := &fakeDrainer{decide: func(ctx context.Context) (local.DrainDecision, error) {
			close(start)
			<-release
			decided = ctx.Err()
			return local.DrainDecision{Target: "sha256:next"}, nil
		}}
		s := newServerWith(c, newFake(c), withDrainer(drainer))
		p := connectInBubble(c.Context(), c, s)
		frame, err := json.Marshal(ipc.Request{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value("1"), Method: ipc.MethodDrain, TimeoutMS: 100})
		c.Assert(err, qt.IsNil)
		p.send(string(frame))
		<-start

		r := p.recv()
		c.Assert(code(c, r), qt.Equals, ipc.CodeCanceled)
		c.Assert(r.Error.Message, qt.Equals, "the request did not finish before its deadline")
		s.Drain()
		synctest.Wait()
		select {
		case <-s.Drained():
			c.Fatal("the server finished draining while a drain decision ran")
		default:
		}
		close(release)
		<-s.Drained()
		c.Assert(decided, qt.IsNil, qt.Commentf("the decision does not end with the request that started it"))
		c.Assert(drainer.count(), qt.Equals, 1)
	})
}

// TestDrainDecidedWhileTheServerStops: a server that begins to stop while
// the Drainer decides stops rather than hands off, whatever the decision,
// and says so: draining without a target.
func TestDrainDecidedWhileTheServerStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		decision local.DrainDecision
	}{
		{name: "honored", decision: local.DrainDecision{Target: "sha256:next"}},
		{name: "refused", decision: local.DrainDecision{Refusal: &ipc.DrainRefusal{Reason: ipc.RefusalUnchanged, Message: "unchanged"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				drainer, started, release := blockedDrainer(tc.decision)
				s := newServerWith(c, newFake(c), withDrainer(drainer))
				p := connectInBubble(c.Context(), c, s)
				p.hello()
				other := connectInBubble(c.Context(), c, s)
				other.hello()
				p.send(request(c, 1, ipc.MethodDrain, nil))
				<-started
				s.Drain()
				r := other.call(1, ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: wsID, IdempotencyKey: keyA, Title: "t"})
				c.Assert(code(c, r), qt.Equals, ipc.CodeTemporarilyUnavailable)
				c.Assert(r.Error.Message, qt.Equals, "the server is shutting down; retry with a new connection")
				close(release)

				c.Assert(result[ipc.DrainResult](c, p.recv()), qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining})
				c.Assert(s.Target(), qt.Equals, "")
				<-s.Drained()
			})
		})
	}
}

func TestHonoredDrainReportsTheTarget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		started, release := make(chan struct{}), make(chan struct{})
		fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
			close(started)
			<-release
			return application.TaskPage{}, nil
		}
		drainer := &fakeDrainer{decide: func(context.Context) (local.DrainDecision, error) {
			return local.DrainDecision{Target: "sha256:next"}, nil
		}}
		s := newServerWith(c, fake, withDrainer(drainer))
		p := connectInBubble(c.Context(), c, s)
		p.hello()
		other := connectInBubble(c.Context(), c, s)
		other.hello()
		p.send(request(c, 1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
		<-started

		want := ipc.DrainResult{State: ipc.StateDraining, Target: "sha256:next"}
		for id := 2; id <= 3; id++ {
			c.Assert(result[ipc.DrainResult](c, other.call(id, ipc.MethodDrain, nil)), qt.DeepEquals, want)
		}
		c.Assert(drainer.count(), qt.Equals, 1, qt.Commentf("a draining server answers without asking again"))
		r := other.call(4, ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: wsID, IdempotencyKey: keyA, Title: "t"})
		c.Assert(code(c, r), qt.Equals, ipc.CodeTemporarilyUnavailable)
		c.Assert(r.Error.Message, qt.Equals, "the core is restarting to run a new build; retry on a new connection")
		c.Assert(r.Error.Data.Retryable, qt.IsTrue)
		c.Assert(s.Target(), qt.Equals, "sha256:next")

		close(release)
		c.Assert(p.recv().Error, qt.IsNil, qt.Commentf("the running request finishes"))
		<-s.Drained()
	})
}

func TestFailedDrainDecisionIsInternal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	drainer := &fakeDrainer{decide: func(context.Context) (local.DrainDecision, error) {
		return local.DrainDecision{}, errors.New("write the handoff marker: disk full")
	}}
	rec := &logRecorder{}
	s := newServerWith(c, newFake(c), func(cfg *local.Config) {
		cfg.Drainer = drainer
		cfg.Logger = rec.logger()
	})
	p := connect(c, s)
	p.hello()

	r := p.call(1, ipc.MethodDrain, nil)
	c.Assert(code(c, r), qt.Equals, ipc.CodeInternal)
	c.Assert(r.Error.Message, qt.Not(qt.Contains), "disk full")
	c.Assert(result[ipc.HelloResult](c, p.call(2, ipc.MethodHello, helloParams())).State, qt.Equals, ipc.StateRunning)
}

func TestDrainParamsAreChecked(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	drainer := refusing(ipc.RefusalUnchanged, "unchanged")
	p := connect(c, newServerWith(c, newFake(c), withDrainer(drainer)))

	r := p.call(1, ipc.MethodDrain, map[string]any{"api": "1.0"})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(drainer.count(), qt.Equals, 0)
}

func TestClientSessionCannotDrainEvenWhenTheCoreWould(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	drainer := &fakeDrainer{decide: func(context.Context) (local.DrainDecision, error) {
		return local.DrainDecision{Target: "sha256:next"}, nil
	}}
	s := newServerWith(c, fake, withDrainer(drainer))
	p := connect(c, s)
	result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, clientHello("codex-personal")))

	c.Assert(code(c, p.call(2, ipc.MethodDrain, nil)), qt.Equals, ipc.CodeForbidden)
	c.Assert(drainer.count(), qt.Equals, 0)

	// A session that has not completed hello may drain: the client could
	// be of a version this core does not speak.
	early := connect(c, s)
	c.Assert(result[ipc.DrainResult](c, early.call(1, ipc.MethodDrain, nil)).State, qt.Equals, ipc.StateDraining)
	within(c, s.Drained(), realLimit, "the drain did not finish")
}
