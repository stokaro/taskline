package local

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"slices"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Subscription is a stream of the change notices of one workspace, as
// [application.Subscription] gives it.
type Subscription interface {
	// Epoch and Head are the position the notices continue.
	Epoch() string
	Head() int64
	// Ready receives a value after notices arrive; Take returns them.
	Ready() <-chan struct{}
	Take() []application.Notice
	// Close ends the stream. The session's end and its pump both close
	// it, so it must be idempotent and safe while Take runs.
	Close()
}

// SubscribeFunc starts the change notices of a workspace for actor, as
// [application.Hub.Subscribe] does.
type SubscribeFunc func(ctx context.Context, actor application.Actor, q application.SubscribeChanges) (Subscription, error)

// started is the result of a request whose effect begins once its answer
// is written: start runs then, unless the request failed.
type started struct {
	result any
	start  func()
}

// startOf splits the result of a handler into what is answered and what
// runs after the answer.
func startOf(result any) (any, func()) {
	if s, ok := result.(started); ok {
		return s.result, s.start
	}
	return result, nil
}

// handler returns the handler of a method that runs after hello, or nil
// for a method this server does not have. The session handles
// changes.subscribe itself, since it writes the notifications.
func (c *session) handler(method string) handlerFunc {
	if c.s.cfg.Replica != nil {
		return c.s.replicaMethod(method)
	}
	if method == ipc.MethodChangesSubscribe {
		if c.s.cfg.Subscribe == nil {
			return nil
		}
		return c.subscribe
	}
	return c.s.handler(method)
}

// subscribe starts the notifications of a workspace on the session. They
// begin once the answer is written, so they follow it.
func (c *session) subscribe(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SubscribeChangesParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if !c.reserve(ws) {
		return nil, errx.Classify(errors.New("the session receives the notifications of this workspace already"), domain.ErrValidation)
	}
	sub, err := c.s.cfg.Subscribe(ctx, actor, application.SubscribeChanges{
		Workspace: ws, Epoch: p.Epoch, After: p.AfterSeq, AfterIndex: p.AfterIndex,
	})
	if err != nil {
		c.release(ws)
		return nil, err
	}
	c.attach(ws, sub)
	return started{
		result: ipc.SubscribeChangesResult{Epoch: sub.Epoch(), Seq: sub.Head()},
		start:  func() { c.startPump(sub) },
	}, nil
}

// startPump runs the pump of sub, unless ServeConn no longer waits for
// the session's requests: a changes.subscribe that a drain abandoned can
// answer after that, and its subscription then closes without a pump. The
// pump starts under mu, so it is counted before finish lets ServeConn wait
// for the pumps.
func (c *session) startPump(sub Subscription) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.finished {
		sub.Close()
		return
	}
	c.pumps.Go(func() { c.pump(sub) })
}

// finish stops pumps from starting, before ServeConn waits for them.
func (c *session) finish() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.finished = true
}

// reserve records that the session subscribes to ws, unless it does
// already.
func (c *session) reserve(ws domain.WorkspaceID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.subs[ws]; ok {
		return false
	}
	if c.subs == nil {
		c.subs = map[domain.WorkspaceID]Subscription{}
	}
	c.subs[ws] = nil
	return true
}

// attach records sub as the session's subscription to ws, which end
// closes. A session that the server has ended meanwhile closes sub at
// once.
func (c *session) attach(ws domain.WorkspaceID, sub Subscription) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		sub.Close()
		return
	}
	c.subs[ws] = sub
}

func (c *session) release(ws domain.WorkspaceID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.subs, ws)
}

// pump writes the notices of sub as notifications until the reader of
// the session returns, the server ends the session or a write fails, and
// then closes sub. The drain closes the connection, which ends the reader.
// A client that reads slowly holds only its own connection: the notices
// wait in sub, which turns them into one resync when they are too many.
func (c *session) pump(sub Subscription) {
	defer sub.Close()
	for {
		select {
		case <-sub.Ready():
		case <-c.done:
			return
		}
		for _, n := range sub.Take() {
			// end closes sub, but the notices taken before it are not
			// written either.
			if c.isEnded() {
				return
			}
			method, params := ipc.NoticeOf(n)
			if !c.w.notify(method, params) {
				return
			}
		}
	}
}

// offered returns methods without those this server does not serve.
func (s *Server) offered(methods []string) []string {
	return slices.DeleteFunc(slices.Clone(methods), func(m string) bool {
		return s.unavailable(m) || m == ipc.MethodChangesSubscribe && s.cfg.Subscribe == nil ||
			(m == ipc.MethodStoreBackup || m == ipc.MethodStoreExport) && s.cfg.StoreOps == nil
	})
}

// features returns the features of hello: the feed index always, and the
// notifications when the server has a subscriber.
func (s *Server) features() []string {
	if s.cfg.Subscribe == nil {
		return []string{ipc.FeatureFeedIndex}
	}
	return []string{ipc.FeatureFeedIndex, ipc.FeatureNotifications}
}

// notify writes one notification. It reports false once the connection
// has failed, so that its sender stops.
func (w *writer) notify(method string, params any) bool {
	p, err := json.Marshal(params, json.Deterministic(true))
	if err == nil {
		var b []byte
		b, err = json.Marshal(ipc.Notification{JSONRPC: ipc.JSONRPCVersion, Method: method, Params: p}, json.Deterministic(true))
		if err == nil {
			return w.write(b)
		}
	}
	// The params are protocol types, so this is a bug; the client resyncs
	// when it reconnects.
	w.log.Error("encode a notification", slog.String("method", method), slog.String("error", err.Error()))
	w.close()
	return false
}

// write writes the frame b and reports whether the connection still works.
// A failed write closes it, as in send.
func (w *writer) write(b []byte) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dead {
		return false
	}
	var err error
	w.buf, err = AppendFrame(w.buf[:0], b, maxFrame)
	if err == nil {
		err = w.conn.SetWriteDeadline(w.clock.Now().Add(writeTimeout))
	}
	if err == nil {
		_, err = w.conn.Write(w.buf)
	}
	if err != nil {
		w.dead = true
		w.close()
		return false
	}
	return true
}
