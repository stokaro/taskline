package local_test

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ends reports whether the server closes p's connection: the next read
// finds the end of the stream.
func (p *peer) ends() bool {
	p.c.Helper()
	err := p.conn.SetReadDeadline(clock.Real{}.Now().Add(p.limit))
	if errors.Is(err, io.ErrClosedPipe) {
		// net.Pipe refuses a deadline once the server closed its end.
		return true
	}
	p.c.Assert(err, qt.IsNil)
	_, err = p.frames.Next()
	return errors.Is(err, io.EOF)
}

// clientChanges are the owner's commands that end an MCP client's
// sessions, each run on the owner's session p for the client
// codex-personal.
var clientChanges = []struct {
	name   string
	method string
	params any
}{
	{"scopes", ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{Name: "codex-personal", Scopes: []ipc.Scope{"read"}}},
	{"rotate", ipc.MethodClientsRotate, ipc.ClientParams{Name: "codex-personal"}},
	{"revoke", ipc.MethodClientsRevoke, ipc.ClientParams{Name: "codex-personal"}},
}

// changeable makes fake accept every change to an MCP client, returning
// client.
func changeable(fake *fakeService, client application.Client) {
	fake.scopes = func(context.Context, string, domain.Scopes) (application.Client, error) { return client, nil }
	fake.rotate = func(context.Context, string) (application.IssuedClient, error) {
		return application.IssuedClient{Client: client, TokenFile: issuedFile}, nil
	}
	fake.revoke = func(context.Context, string) (application.Client, error) { return client, nil }
}

func TestChangingAClientEndsItsSessions(t *testing.T) {
	t.Parallel()
	for _, tc := range clientChanges {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			asClient(c, fake, domain.DefaultScopes)
			_, client := registered(c, clientA, domain.DefaultScopes)
			changeable(fake, client)
			fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
				return application.TaskPage{}, nil
			}
			s := newServer(c, fake)
			agent := connect(c, s)
			result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
			// Another client whose hello was refused keeps its session.
			stranger := connect(c, s)
			c.Assert(code(c, stranger.call(1, ipc.MethodHello, clientHello("claude-acme"))), qt.Equals, ipc.CodeUnauthenticated)
			ownerSession := connect(c, s)
			ownerSession.hello()

			c.Assert(ownerSession.call(2, tc.method, tc.params).Error, qt.IsNil)
			c.Assert(agent.ends(), qt.IsTrue, qt.Commentf("the client's session ends"))
			c.Assert(ownerSession.call(3, ipc.MethodTasksList, map[string]any{"workspace_id": wsID}).Error, qt.IsNil)
			c.Assert(stranger.call(2, ipc.MethodHello, clientHello("codex-personal")).Error, qt.IsNil,
				qt.Commentf("a session that claimed another name is not ended"))
		})
	}
}

// TestAFailedHelloKeepsNoClaim checks that the owner's change to an MCP
// client does not end a session whose first hello presented that client
// and failed: the session is not that client, and may say hello as the
// owner after.
func TestAFailedHelloKeepsNoClaim(t *testing.T) {
	t.Parallel()
	wrongToken := func(*fakeService) ipc.HelloParams {
		p := clientHello("codex-personal")
		p.Credential.Token = "tlmcp_wrong"
		return p
	}
	noWorkspaces := func(fake *fakeService) ipc.HelloParams {
		fake.wsErr = errors.New("synthetic store failure")
		return clientHello("codex-personal")
	}
	tests := []struct {
		name string
		// first prepares and returns the first hello, which fails.
		first func(*fakeService) ipc.HelloParams
		// asOwner says hello as the owner before the change.
		asOwner bool
	}{
		{"a wrong token, then the owner", wrongToken, true},
		{"a wrong token and no other hello", wrongToken, false},
		{"no workspaces, then the owner", noWorkspaces, true},
	}
	for _, tc := range tests {
		for _, change := range clientChanges {
			t.Run(tc.name+"/"+change.name, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)
				fake := newFake(c)
				asClient(c, fake, domain.DefaultScopes)
				_, client := registered(c, clientA, domain.DefaultScopes)
				changeable(fake, client)
				s := newServer(c, fake)
				p := connect(c, s)
				c.Assert(p.call(1, ipc.MethodHello, tc.first(fake)).Error, qt.IsNotNil)
				fake.wsErr = nil
				if tc.asOwner {
					h := result[ipc.HelloResult](c, p.call(2, ipc.MethodHello, helloParams()))
					c.Assert(h.Actor.Kind, qt.Equals, ipc.ActorOwner)
				}

				ownerSession := connect(c, s)
				ownerSession.hello()
				c.Assert(ownerSession.call(1, change.method, change.params).Error, qt.IsNil)
				h := result[ipc.HelloResult](c, p.call(3, ipc.MethodHello, helloParams()))
				c.Assert(h.Actor.Kind, qt.Equals, ipc.ActorOwner, qt.Commentf("the session was not ended"))
			})
		}
	}
}

func TestAnEndedSessionFinishesItsRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	_, client := registered(c, clientA, domain.DefaultScopes)
	changeable(fake, client)
	reached, release := make(chan struct{}), make(chan struct{})
	seen := make(chan error, 1)
	fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
		close(reached)
		<-release
		seen <- ctx.Err()
		return application.TaskPage{}, nil
	}
	s := newServer(c, fake)
	agent := connect(c, s)
	free := sync.OnceFunc(func() { close(release) })
	c.Cleanup(free)
	result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
	agent.send(request(c, 2, ipc.MethodTasksList, map[string]any{"workspace_id": wsID}))
	reach(c, reached, "the list request did not reach the service")

	ownerSession := connect(c, s)
	ownerSession.hello()
	c.Assert(ownerSession.call(1, ipc.MethodClientsSetScopes, clientChanges[0].params).Error, qt.IsNil)
	free()
	c.Assert(<-seen, qt.IsNil, qt.Commentf("ending a session does not cancel what it runs"))
	r := agent.recv()
	c.Assert(r.Error, qt.IsNil, qt.Commentf("the request it had read is answered"))
	c.Assert(agent.ends(), qt.IsTrue)
}

func TestAChangeEndsASessionInHello(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	actor, client := registered(c, clientA, domain.DefaultScopes)
	changeable(fake, client)
	reached, release := make(chan struct{}), make(chan struct{})
	fake.auth = func(context.Context, string, string) (application.Actor, application.Client, error) {
		close(reached)
		<-release
		return actor, client, nil
	}
	s := newServer(c, fake)
	agent := connect(c, s)
	free := sync.OnceFunc(func() { close(release) })
	c.Cleanup(free)
	agent.send(request(c, 1, ipc.MethodHello, clientHello("codex-personal")))
	reach(c, reached, "the hello did not reach the credential check")

	// The change commits while the hello holds the client as it was.
	ownerSession := connect(c, s)
	ownerSession.hello()
	c.Assert(ownerSession.call(1, ipc.MethodClientsSetScopes, clientChanges[0].params).Error, qt.IsNil)
	free()
	c.Assert(agent.recv().Error, qt.IsNil)
	c.Assert(agent.ends(), qt.IsTrue, qt.Commentf("the session that read the old client does not survive the change"))
}

func TestAFailedTokenWriteStillEndsTheSessions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	_, client := registered(c, clientA, domain.DefaultScopes)
	fake.rotate = func(context.Context, string) (application.IssuedClient, error) {
		return application.IssuedClient{}, errors.Join(errors.New("disk full"), application.ErrTokenFile)
	}
	fake.revoke = func(context.Context, string) (application.Client, error) {
		return client, errors.Join(errors.New("disk full"), application.ErrTokenFile)
	}
	for i, method := range []string{ipc.MethodClientsRotate, ipc.MethodClientsRevoke} {
		s := newServer(c, fake)
		agent := connect(c, s)
		result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
		ownerSession := connect(c, s)
		ownerSession.hello()
		ownerSession.call(i+1, method, ipc.ClientParams{Name: "codex-personal"})
		c.Assert(agent.ends(), qt.IsTrue, qt.Commentf("%s: the old token no longer works", method))
	}
}

func TestAFailedChangeKeepsTheSessions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	refused := errors.Join(errors.New("no such client"), application.ErrNotFound)
	fake.scopes = func(context.Context, string, domain.Scopes) (application.Client, error) {
		return application.Client{}, refused
	}
	fake.rotate = func(context.Context, string) (application.IssuedClient, error) {
		return application.IssuedClient{}, refused
	}
	fake.revoke = func(context.Context, string) (application.Client, error) { return application.Client{}, refused }
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		return application.TaskPage{}, nil
	}
	s := newServer(c, fake)
	agent := connect(c, s)
	result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
	ownerSession := connect(c, s)
	ownerSession.hello()
	for i, tc := range clientChanges {
		c.Assert(code(c, ownerSession.call(i+1, tc.method, tc.params)), qt.Equals, ipc.CodeNotFound)
	}
	c.Assert(agent.call(2, ipc.MethodTasksList, map[string]any{"workspace_id": wsID}).Error, qt.IsNil)
}

func TestAPeerThatLeavesCancelsItsRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	reached := make(chan struct{})
	seen := make(chan error, 1)
	fake.create = func(ctx context.Context, _ application.CreateTask) (application.MutationResult, error) {
		close(reached)
		<-ctx.Done()
		seen <- context.Cause(ctx)
		return application.MutationResult{}, ctx.Err()
	}
	client, server := net.Pipe()
	p := newPeer(c, client, realLimit)
	done := make(chan struct{})
	go func() {
		defer close(done)
		newServer(c, fake).ServeConn(c.Context(), server)
	}()
	p.hello()
	p.send(request(c, 1, ipc.MethodTasksCreate, map[string]any{"workspace_id": wsID, "idempotency_key": keyA, "title": "t"}))
	reach(c, reached, "the create request did not reach the service")
	c.Assert(client.Close(), qt.IsNil)

	within(c, done, realLimit, "the server did not end the connection")
	select {
	case err := <-seen:
		c.Assert(err, qt.ErrorMatches, "the client closed the connection", qt.Commentf("the command layer sees why"))
	default:
		c.Fatal("the running command was not canceled")
	}
}

func TestHelloRefusesANullCredential(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := connect(c, newServer(c, newFake(c)))

	r := p.call(1, ipc.MethodHello, map[string]any{
		"client": map[string]any{"name": "test"}, "api": ipc.Supported(), "credential": nil,
	})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{{
		Field: "credential", Reason: "invalid_value", Message: "the credential must be an object; leave it out to act as the owner",
	}})
	r = p.call(2, ipc.MethodTasksList, map[string]any{"workspace_id": wsID})
	c.Assert(code(c, r), qt.Equals, ipc.CodeIncompatibleVersion, qt.Commentf("the refused hello opened no session"))
}

func TestWaitReturnsWhenTheCoreEndsTheSession(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	_, client := registered(c, clientA, domain.DefaultScopes)
	changeable(fake, client)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	path, _ := serve(ctx, c, newServer(c, fake))

	cl, err := local.DialAs(bounded(c), path, ipc.ClientInfo{Name: "test"},
		ipc.Credential{Client: "codex-personal", Token: presented}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	waited := make(chan error, 1)
	go func() { waited <- cl.Wait(bounded(c)) }()

	ownerSession := dial(c, path)
	c.Assert(ownerSession.Call(bounded(c), ipc.MethodClientsRevoke, ipc.ClientParams{Name: "codex-personal"}, nil), qt.IsNil)
	err = <-waited
	c.Assert(err, qt.ErrorIs, io.EOF, qt.Commentf("Wait returns when the core ends the session, not at its deadline"))
	c.Assert(err, qt.ErrorMatches, "wait on the session: EOF")
}

func TestWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path, _ := recordingServer(c, map[string]string{ipc.MethodHello: `{}`})
	cl, err := local.Dial(bounded(c), path, ipc.ClientInfo{Name: "test"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })

	ctx, cancel := context.WithCancelCause(t.Context())
	stopped := errors.New("the bridge stops")
	cancel(stopped)
	c.Assert(cl.Wait(ctx), qt.Equals, stopped)
}

func TestWaitRefusesAnUnaskedFrame(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path := socketPath(c)
	var lc net.ListenConfig
	l, err := lc.Listen(c.Context(), "unix", path)
	c.Assert(err, qt.IsNil)
	served := make(chan struct{})
	// Registered first, so it runs after the client has closed.
	c.Cleanup(func() {
		c.Check(l.Close(), qt.IsNil)
		within(c, served, realLimit, "the server did not stop")
	})
	go func() {
		defer close(served)
		conn, acceptErr := l.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { c.Check(conn.Close(), qt.IsNil) }()
		frames := local.NewFrameReader(conn, ipc.MaxFrameSize)
		if _, readErr := frames.Next(); readErr != nil {
			return
		}
		answers := `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n" + `{"jsonrpc":"2.0","id":9,"result":{}}` + "\n"
		if _, writeErr := io.WriteString(conn, answers); writeErr != nil {
			return
		}
		_, readErr := frames.Next()
		c.Check(readErr, qt.ErrorIs, io.EOF, qt.Commentf("the client closes after the unasked frame"))
	}()
	cl, err := local.Dial(bounded(c), path, ipc.ClientInfo{Name: "test"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	c.Assert(cl.Wait(bounded(c)), qt.ErrorMatches, "the core sent a frame that answers no request")
}

func TestDialAsRefusesACoreThatIgnoresTheCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		actor string
	}{
		{"owner", `{"kind":"owner","scopes":["read","write"]}`},
		{"another client", `{"kind":"mcp_client","client":{"id":"` + clientB + `","name":"claude-acme"},"scopes":["read"]}`},
		{"no client", `{"kind":"mcp_client","scopes":["read"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			path, _ := recordingServer(c, map[string]string{ipc.MethodHello: `{"actor":` + tc.actor + `}`})
			_, err := local.DialAs(bounded(c), path, ipc.ClientInfo{Name: "test"},
				ipc.Credential{Client: "codex-personal", Token: presented}, clock.Real{})
			c.Assert(err, qt.ErrorIs, local.ErrClientsUnsupported)
			c.Assert(err, qt.ErrorMatches, "the running core did not accept the session as MCP client codex-personal; "+
				"it does not support MCP clients: restart it")
		})
	}
}

// lateConn ignores a read deadline in the past, as a read that was
// already waiting does when a frame arrives before it runs again.
type lateConn struct{ net.Conn }

func (l lateConn) SetReadDeadline(t time.Time) error {
	if !t.IsZero() && t.Before(clock.Real{}.Now()) {
		return nil
	}
	return l.Conn.SetReadDeadline(t)
}

// TestAnEndedSessionAnswersNoLaterFrame sends a request after the owner
// changed the client, on a connection whose read still returns it: the
// server does not run it and closes the connection.
func TestAnEndedSessionAnswersNoLaterFrame(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	_, client := registered(c, clientA, domain.DefaultScopes)
	changeable(fake, client)
	listed := make(chan struct{}, 1)
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		listed <- struct{}{}
		return application.TaskPage{}, nil
	}
	s := newServer(c, fake)
	clientEnd, serverEnd := net.Pipe()
	agent := newPeer(c, clientEnd, realLimit)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.ServeConn(c.Context(), lateConn{serverEnd})
	}()
	c.Cleanup(func() {
		c.Check(clientEnd.Close(), qt.IsNil)
		within(c, done, realLimit, "the server did not end the connection")
	})
	result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))

	ownerSession := connect(c, s)
	ownerSession.hello()
	c.Assert(ownerSession.call(1, ipc.MethodClientsSetScopes, clientChanges[0].params).Error, qt.IsNil)
	agent.send(request(c, 2, ipc.MethodTasksList, map[string]any{"workspace_id": wsID}))
	within(c, done, realLimit, "the ended session kept reading")
	c.Assert(agent.ends(), qt.IsTrue)
	select {
	case <-listed:
		c.Fatal("the ended session ran a request it read after the end")
	default:
	}
}
