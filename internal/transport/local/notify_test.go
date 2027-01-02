package local_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeSub is a subscription whose notices the test pushes.
type fakeSub struct {
	epoch  string
	head   int64
	ready  chan struct{}
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	queue  []application.Notice
	// taking, when set before the first notice, runs at the start of
	// each Take.
	taking func()
	// asked records that a pump waited for the notices.
	asked atomic.Bool
}

func newFakeSub(head int64, notices ...application.Notice) *fakeSub {
	f := &fakeSub{epoch: "epoch-1", head: head, ready: make(chan struct{}, 1), closed: make(chan struct{})}
	f.push(notices...)
	return f
}

func (f *fakeSub) push(notices ...application.Notice) {
	f.mu.Lock()
	f.queue = append(f.queue, notices...)
	f.mu.Unlock()
	select {
	case f.ready <- struct{}{}:
	default:
	}
}

func (f *fakeSub) Epoch() string             { return f.epoch }
func (f *fakeSub) Head() int64               { return f.head }
func (f *fakeSub) Close()                    { f.once.Do(func() { close(f.closed) }) }
func (f *fakeSub) isClosed() <-chan struct{} { return f.closed }

func (f *fakeSub) Ready() <-chan struct{} {
	f.asked.Store(true)
	return f.ready
}

func (f *fakeSub) Take() []application.Notice {
	if f.taking != nil {
		f.taking()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.queue
	f.queue = nil
	return out
}

// subscriber is the Subscribe of a server: it records the queries and
// hands out subs in order, or fails with err. Its before hook, when set,
// runs first, without the lock.
type subscriber struct {
	before  func()
	mu      sync.Mutex
	queries []application.SubscribeChanges
	subs    []*fakeSub
	err     error
}

func (s *subscriber) subscribe(_ context.Context, _ application.Actor, q application.SubscribeChanges) (local.Subscription, error) {
	if s.before != nil {
		s.before()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, q)
	if s.err != nil {
		return nil, s.err
	}
	sub := s.subs[0]
	s.subs = s.subs[1:]
	return sub, nil
}

func withSubscriber(s *subscriber) func(*local.Config) {
	return func(cfg *local.Config) { cfg.Subscribe = s.subscribe }
}

// notification reads the next frame of p, which must be a notification.
func (p *peer) notification() ipc.Notification {
	p.c.Helper()
	p.c.Assert(p.conn.SetReadDeadline(clock.Real{}.Now().Add(p.limit)), qt.IsNil)
	frame, err := p.frames.Next()
	p.c.Assert(err, qt.IsNil)
	var n struct {
		ID jsontext.Value `json:"id"`
		ipc.Notification
	}
	p.c.Assert(json.Unmarshal(frame, &n), qt.IsNil)
	p.c.Assert(n.ID, qt.IsNil, qt.Commentf("a notification has no id: %s", frame))
	return n.Notification
}

func params[T any](c *qt.C, n ipc.Notification) T {
	c.Helper()
	var v T
	c.Assert(json.Unmarshal(n.Params, &v), qt.IsNil)
	return v
}

// committed is the notice of commit seq, which changed task keyA to
// revision 2.
func committed(c *qt.C, seq int64) application.Notice {
	return application.Notice{
		Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Seq: seq,
		Changes: []application.ChangeRecord{{Seq: seq, Kind: "task", ID: keyA, Revision: 2, Op: application.ChangeChanged}},
	}
}

func TestHelloOffersTheNotifications(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := connect(c, newServerWith(c, newFake(c), withSubscriber(&subscriber{})))
	got := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, helloParams()))
	c.Assert(got.Methods, qt.DeepEquals, slices.DeleteFunc(ipc.Methods(), func(m string) bool {
		return m == ipc.MethodStoreBackup || m == ipc.MethodStoreExport ||
			m == ipc.MethodReplicaStatus || m == ipc.MethodReplicaResolve || m == ipc.MethodAgentsManage
	}), qt.Commentf("all but the store and replica methods"))
	c.Assert(got.Features, qt.DeepEquals, []string{ipc.FeatureFeedIndex, ipc.FeatureNotifications})
}

// TestSubscribeAnswersBeforeItsNotifications subscribes with a position
// and checks that the answer comes first, then the notices the
// subscription holds, in order, then those it gets later.
func TestSubscribeAnswersBeforeItsNotifications(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	resync := application.Notice{Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Seq: 9, Resync: true}
	sub := newFakeSub(3, committed(c, 4), resync)
	subs := &subscriber{subs: []*fakeSub{sub}}
	p := connect(c, newServerWith(c, newFake(c), withSubscriber(subs)))
	p.hello()

	got := result[ipc.SubscribeChangesResult](c, p.call(2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{
		WorkspaceID: wsID, Epoch: "epoch-1", AfterSeq: 3, AfterIndex: 2,
	}))
	c.Assert(got, qt.Equals, ipc.SubscribeChangesResult{Epoch: "epoch-1", Seq: 3})
	c.Assert(subs.queries, qt.CmpEquals(cmpDomain), []application.SubscribeChanges{{
		Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Epoch: "epoch-1", After: 3, AfterIndex: 2,
	}})

	n := p.notification()
	c.Assert(n.JSONRPC, qt.Equals, "2.0")
	c.Assert(n.Method, qt.Equals, ipc.NotifyChangesCommitted)
	c.Assert(params[ipc.ChangesCommitted](c, n), qt.DeepEquals, ipc.ChangesCommitted{
		WorkspaceID: wsID, Seq: 4, Changes: []ipc.ChangeRef{{Kind: "task", ID: keyA, Revision: 2, Op: "changed"}},
	})
	n = p.notification()
	c.Assert(n.Method, qt.Equals, ipc.NotifyChangesResync)
	c.Assert(params[ipc.ChangesResync](c, n), qt.Equals, ipc.ChangesResync{WorkspaceID: wsID, Seq: 9})

	sub.push(committed(c, 10))
	c.Assert(params[ipc.ChangesCommitted](c, p.notification()).Seq, qt.Equals, int64(10))
	// Requests go on as before on the subscribed session.
	c.Assert(p.call(3, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}).Error, qt.IsNotNil)
}

// TestSubscribeOncePerWorkspace refuses a second subscription of a
// workspace on one session, and lets a session subscribe again once its
// subscription failed.
func TestSubscribeOncePerWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	subs := &subscriber{err: application.ErrForbidden}
	p := connect(c, newServerWith(c, newFake(c), withSubscriber(subs)))
	p.hello()
	q := ipc.SubscribeChangesParams{WorkspaceID: wsID}

	c.Assert(code(c, p.call(2, ipc.MethodChangesSubscribe, q)), qt.Equals, ipc.CodeForbidden)
	subs.mu.Lock()
	subs.err, subs.subs = nil, []*fakeSub{newFakeSub(0)}
	subs.mu.Unlock()
	result[ipc.SubscribeChangesResult](c, p.call(3, ipc.MethodChangesSubscribe, q))
	r := p.call(4, ipc.MethodChangesSubscribe, q)
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Message, qt.Matches, ".*the session receives the notifications of this workspace already")
	c.Assert(code(c, p.call(5, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: "not-a-uuid"})),
		qt.Equals, ipc.CodeValidationFailed)
}

// TestASubscriptionEndsWithItsSession closes the subscription when its
// client goes away, when the server ends the session, and when the
// server drains, which closes the connection.
func TestASubscriptionEndsWithItsSession(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		end  func(c *qt.C, s *local.Server, p *peer)
	}{
		{name: "the client closes", end: func(c *qt.C, _ *local.Server, p *peer) { c.Assert(p.conn.Close(), qt.IsNil) }},
		{name: "the server drains", end: func(c *qt.C, s *local.Server, p *peer) {
			s.Drain()
			c.Assert(p.ends(), qt.IsTrue, qt.Commentf("the drain closes the subscribed session"))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			sub := newFakeSub(0)
			s := newServerWith(c, newFake(c), withSubscriber(&subscriber{subs: []*fakeSub{sub}}))
			p := connect(c, s)
			p.hello()
			result[ipc.SubscribeChangesResult](c, p.call(2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}))
			tc.end(c, s, p)
			within(c, sub.isClosed(), realLimit, "the subscription was not closed")
		})
	}
}

// TestAnEndedSessionGetsNoMoreNotifications revokes the MCP client of a
// subscribed session while the session's pump holds a notice it has
// taken: the subscription is closed once the revocation is answered, so
// no later commit reaches it, and the pump writes none of the notices it
// took before the session ended.
func TestAnEndedSessionGetsNoMoreNotifications(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	_, client := registered(c, clientA, domain.DefaultScopes)
	changeable(fake, client)
	sub := newFakeSub(0)
	taken, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	sub.taking = func() {
		once.Do(func() {
			close(taken)
			<-release
		})
	}
	s := newServerWith(c, fake, withSubscriber(&subscriber{subs: []*fakeSub{sub}}))
	agent := connect(c, s)
	result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
	result[ipc.SubscribeChangesResult](c, agent.call(2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}))
	sub.push(committed(c, 1))
	within(c, taken, realLimit, "the pump did not take the notice")

	ownerSession := connect(c, s)
	ownerSession.hello()
	c.Assert(ownerSession.call(2, ipc.MethodClientsRevoke, ipc.ClientParams{Name: "codex-personal"}).Error, qt.IsNil)
	select {
	case <-sub.isClosed():
	default:
		c.Fatal("the subscription is still open after the revocation was answered")
	}
	close(release)
	c.Assert(agent.ends(), qt.IsTrue, qt.Commentf("the session ends without writing the notice it took"))
}

// TestASubscriptionAfterTheEndIsClosed revokes the MCP client while its
// session's changes.subscribe runs: the request is still answered, as the
// session's other requests are, but its subscription is closed by then.
func TestASubscriptionAfterTheEndIsClosed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	_, client := registered(c, clientA, domain.DefaultScopes)
	changeable(fake, client)
	sub := newFakeSub(0)
	subs := &subscriber{subs: []*fakeSub{sub}}
	s := newServerWith(c, fake, withSubscriber(subs))
	ownerSession := connect(c, s)
	ownerSession.hello()
	subs.before = func() {
		c.Check(ownerSession.call(2, ipc.MethodClientsRevoke, ipc.ClientParams{Name: "codex-personal"}).Error, qt.IsNil)
	}
	agent := connect(c, s)
	result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
	result[ipc.SubscribeChangesResult](c, agent.call(2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}))
	select {
	case <-sub.isClosed():
	default:
		c.Fatal("the subscription is open after the session ended")
	}
	c.Assert(agent.ends(), qt.IsTrue)
}

// TestAnAbandonedSubscribeStartsNoPump drains a server while its
// session's changes.subscribe runs past the grace. ServeConn returns
// without that request; when the subscription comes after that, it is
// closed and no pump starts for it, so none starts while ServeConn waits
// for the session's pumps or after it returned.
func TestAnAbandonedSubscribeStartsNoPump(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		sub := newFakeSub(0)
		release := make(chan struct{})
		subs := &subscriber{subs: []*fakeSub{sub}, before: func() { <-release }}
		s := newServerWith(c, newFake(c), func(cfg *local.Config) {
			withSubscriber(subs)(cfg)
			cfg.DrainGrace = time.Second
		})
		client, server := net.Pipe()
		c.Cleanup(func() { c.Check(client.Close(), qt.IsNil) })
		served := make(chan error, 1)
		go func() {
			s.ServeConn(c.Context(), server)
			served <- nil
		}()
		p := newPeer(c, client, bubbleLimit)
		p.hello()
		p.send(request(c, 2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}))
		synctest.Wait()

		s.Drain()
		c.Assert(awaitServe(c, served), qt.IsNil)
		close(release)
		synctest.Wait()
		select {
		case <-sub.isClosed():
		default:
			c.Fatal("the subscription of the abandoned request is open")
		}
		c.Assert(sub.asked.Load(), qt.IsFalse, qt.Commentf("a pump started after ServeConn returned"))
	})
}

// TestASubscribeAbandonedWhileAPumpRunsStartsNoPump drains a session with
// one pump running and one changes.subscribe running past the grace.
// ServeConn then waits for the running pump, and the subscription that
// comes meanwhile is closed without a pump, before ServeConn returns.
func TestASubscribeAbandonedWhileAPumpRunsStartsNoPump(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		running, late := newFakeSub(0), newFakeSub(0)
		held, release := make(chan struct{}), make(chan struct{})
		free, let := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(release) })
		// A failed check leaves neither the pump nor the request blocked.
		c.Cleanup(free)
		c.Cleanup(let)
		running.taking = func() { <-held }
		var calls atomic.Int32
		subs := &subscriber{subs: []*fakeSub{running, late}, before: func() {
			if calls.Add(1) == 2 {
				<-release
			}
		}}
		s := newServerWith(c, newFake(c), func(cfg *local.Config) {
			withSubscriber(subs)(cfg)
			cfg.DrainGrace = time.Second
		})
		client, server := net.Pipe()
		c.Cleanup(func() { c.Check(client.Close(), qt.IsNil) })
		served := make(chan error, 1)
		go func() {
			s.ServeConn(c.Context(), server)
			served <- nil
		}()
		p := newPeer(c, client, bubbleLimit)
		p.hello()
		other := "0b8f3c1e-5d2a-4f6b-9c7d-1e2f3a4b5c6d"
		result[ipc.SubscribeChangesResult](c, p.call(2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: other}))
		running.push(committed(c, 1))
		p.send(request(c, 3, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}))
		synctest.Wait()

		s.Drain()
		// Past the grace, ServeConn waits for the pump held in Take.
		pastGrace := clock.Real{}.NewTimer(2 * time.Second)
		<-pastGrace.C()
		let()
		synctest.Wait()
		select {
		case err := <-served:
			c.Fatalf("ServeConn returned while a pump ran: %v", err)
		default:
		}
		select {
		case <-late.isClosed():
		default:
			c.Fatal("the subscription of the abandoned request is open")
		}
		c.Assert(late.asked.Load(), qt.IsFalse, qt.Commentf("a pump started while ServeConn waited for the pumps"))
		free()
		c.Assert(awaitServe(c, served), qt.IsNil)
	})
}

// TestAnEndedSessionDoesNotWaitOutItsPump revokes the MCP client of a
// subscribed session while the session's pump writes a notification
// that the client does not read. ServeConn closes the connection, which
// ends the write, instead of waiting until the write times out.
func TestAnEndedSessionDoesNotWaitOutItsPump(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		fake := newFake(c)
		asClient(c, fake, domain.DefaultScopes)
		_, client := registered(c, clientA, domain.DefaultScopes)
		changeable(fake, client)
		sub := newFakeSub(0)
		s := newServerWith(c, fake, withSubscriber(&subscriber{subs: []*fakeSub{sub}}))
		agentConn, server := net.Pipe()
		c.Cleanup(func() { c.Check(agentConn.Close(), qt.IsNil) })
		served := make(chan error, 1)
		go func() {
			s.ServeConn(c.Context(), server)
			served <- nil
		}()
		agent := newPeer(c, agentConn, bubbleLimit)
		result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
		result[ipc.SubscribeChangesResult](c, agent.call(2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}))
		sub.push(committed(c, 1))
		synctest.Wait()

		ownerSession := connectInBubble(c.Context(), c, s)
		ownerSession.hello()
		start := clock.Real{}.Now()
		c.Assert(ownerSession.call(2, ipc.MethodClientsRevoke, ipc.ClientParams{Name: "codex-personal"}).Error, qt.IsNil)
		c.Assert(awaitServe(c, served), qt.IsNil)
		c.Assert(clock.Real{}.Now().Sub(start), qt.Equals, time.Duration(0),
			qt.Commentf("ServeConn waited for the write of the notification"))
	})
}

// connectSocket serves one connection over a Unix socket in a real-time
// test. A socket buffers what its peer has not read yet, as a client's
// does, where a write to [net.Pipe] waits for every byte to be read.
func connectSocket(c *qt.C, s *local.Server) *peer {
	c.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(c.Context(), "unix", socketPath(c))
	c.Assert(err, qt.IsNil)
	var d net.Dialer
	client, err := d.DialContext(c.Context(), "unix", l.Addr().String())
	c.Assert(err, qt.IsNil)
	server, err := l.Accept()
	c.Assert(err, qt.IsNil)
	c.Assert(l.Close(), qt.IsNil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ServeConn(c.Context(), server)
	}()
	c.Cleanup(func() {
		c.Check(client.Close(), qt.IsNil)
		within(c, done, realLimit, "the server did not end the connection after the peer closed it")
	})
	return newPeer(c, client, realLimit)
}

// wide is the notice of commit seq with the most records a notification
// carries, each a change of task keyA.
func wide(c *qt.C, seq int64) application.Notice {
	n := committed(c, seq)
	n.Changes = make([]application.ChangeRecord, ipc.MaxNotifiedChanges)
	for i := range n.Changes {
		n.Changes[i] = application.ChangeRecord{Seq: seq, Ordinal: i, Kind: "task", ID: keyA, Revision: 2, Op: application.ChangeChanged}
	}
	return n
}

// TestASubscriberThatDoesNotReadHoldsOnlyItsSession gives a subscribed
// session on a Unix socket more notifications than the socket buffers on
// Linux or macOS, about 85 KB each, and checks that another session is
// answered while the session's pump waits to write them. Once the client
// reads, every notification arrives whole and in order.
func TestASubscriberThatDoesNotReadHoldsOnlyItsSession(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	sub := newFakeSub(0)
	fake := newFake(c)
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		return application.TaskPage{}, nil
	}
	s := newServerWith(c, fake, withSubscriber(&subscriber{subs: []*fakeSub{sub}}))
	slow := connectSocket(c, s)
	slow.hello()
	result[ipc.SubscribeChangesResult](c, slow.call(2, ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}))
	const notices = 20
	for i := range notices {
		sub.push(wide(c, int64(i+1)))
	}

	other := connect(c, s)
	other.hello()
	c.Assert(other.call(2, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}).Error, qt.IsNil)

	for i := range notices {
		n := params[ipc.ChangesCommitted](c, slow.notification())
		c.Assert(n.Seq, qt.Equals, int64(i+1))
		c.Assert(n.Changes, qt.HasLen, ipc.MaxNotifiedChanges)
	}
}

// awaitNote returns the next notification a client's handler sent on ch.
func awaitNote(c *qt.C, ch <-chan ipc.Notification) ipc.Notification {
	c.Helper()
	timer := clock.Real{}.NewTimer(realLimit)
	defer timer.Stop()
	select {
	case n := <-ch:
		return n
	case <-timer.C():
		c.Fatalf("no notification within %v", realLimit)
		return ipc.Notification{}
	}
}

// TestACallHandsOnTheNotificationsBeforeItsAnswer has a server write two
// notifications before each answer. A call returns its result, and the
// client's handler gets the notifications in order; before a handler is
// set, as during the hello of Dial, they are dropped.
func TestACallHandsOnTheNotificationsBeforeItsAnswer(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	notes := `{"jsonrpc":"2.0","method":"changes.committed","params":{"seq":1}}` + "\n" +
		`{"jsonrpc":"2.0","method":"changes.resync","params":{"seq":5}}` + "\n"
	path, _ := scriptedServer(c, func(req ipc.Request) string {
		return notes + `{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"tasks":[]}}`
	})
	cl, err := local.Dial(bounded(c), path, ipc.ClientInfo{Name: "test"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })

	var got []ipc.Notification
	cl.OnNotification(func(n ipc.Notification) { got = append(got, n) })
	var page ipc.ListTasksResult
	c.Assert(cl.Call(bounded(c), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, &page), qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 0)
	c.Assert(got, qt.DeepEquals, []ipc.Notification{
		{JSONRPC: "2.0", Method: ipc.NotifyChangesCommitted, Params: jsontext.Value(`{"seq":1}`)},
		{JSONRPC: "2.0", Method: ipc.NotifyChangesResync, Params: jsontext.Value(`{"seq":5}`)},
	})
}

// TestWaitHandsOnNotificationsUntilTheSessionEnds subscribes over a
// socket and waits: the notifications reach the handler while Wait runs,
// and Wait returns once the drain closes the session.
func TestWaitHandsOnNotificationsUntilTheSessionEnds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	sub := newFakeSub(0)
	s := newServerWith(c, newFake(c), withSubscriber(&subscriber{subs: []*fakeSub{sub}}))
	path, _ := serve(t.Context(), c, s)
	cl := dial(c, path)
	notes := make(chan ipc.Notification, 4)
	cl.OnNotification(func(n ipc.Notification) { notes <- n })
	var res ipc.SubscribeChangesResult
	c.Assert(cl.Call(bounded(c), ipc.MethodChangesSubscribe, ipc.SubscribeChangesParams{WorkspaceID: wsID}, &res), qt.IsNil)
	c.Assert(res, qt.Equals, ipc.SubscribeChangesResult{Epoch: "epoch-1", Seq: 0})

	waited := make(chan error, 1)
	go func() { waited <- cl.Wait(bounded(c)) }()
	sub.push(committed(c, 1), committed(c, 2))
	for _, seq := range []int64{1, 2} {
		c.Assert(params[ipc.ChangesCommitted](c, awaitNote(c, notes)).Seq, qt.Equals, seq)
	}
	s.Drain()
	// Wait's context ends at realLimit, so this receive is bounded.
	c.Assert(<-waited, qt.ErrorIs, io.EOF)
	within(c, sub.isClosed(), realLimit, "the drain did not close the subscription")
}
