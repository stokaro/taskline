package cli_test

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/cli"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local"
)

// watchLimit bounds every wait for the output of a watch.
const watchLimit = 2 * time.Second * testlimit.Scale

// pushed is a subscription whose notices the test pushes.
type pushed struct {
	head  int64
	ready chan struct{}
	mu    sync.Mutex
	queue []application.Notice
}

func newPushed(head int64) *pushed { return &pushed{head: head, ready: make(chan struct{}, 1)} }

func (p *pushed) push(n application.Notice) {
	p.mu.Lock()
	p.queue = append(p.queue, n)
	p.mu.Unlock()
	select {
	case p.ready <- struct{}{}:
	default:
	}
}

func (*pushed) Epoch() string            { return "e1" }
func (p *pushed) Head() int64            { return p.head }
func (p *pushed) Ready() <-chan struct{} { return p.ready }
func (*pushed) Close()                   {}

func (p *pushed) Take() []application.Notice {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.queue
	p.queue = nil
	return out
}

// lines receives each line a watch writes; the command writes a line at a
// time.
type lines chan string

func (l lines) Write(b []byte) (int, error) {
	l <- string(b)
	return len(b), nil
}

func (l lines) next(c *qt.C) string {
	c.Helper()
	timer := clock.Real{}.NewTimer(watchLimit)
	defer timer.Stop()
	select {
	case s := <-l:
		return s
	case <-timer.C():
		c.Fatalf("the watch printed nothing within %v", watchLimit)
		return ""
	}
}

func exitOf(c *qt.C, done <-chan int) int {
	c.Helper()
	timer := clock.Real{}.NewTimer(watchLimit)
	defer timer.Stop()
	select {
	case code := <-done:
		return code
	case <-timer.C():
		c.Fatalf("the watch did not end within %v", watchLimit)
		return -1
	}
}

// watchCore is a fake core whose subscriptions are subs, in order.
type watchCore struct {
	c   *qt.C
	h   *harness
	srv *local.Server

	mu      sync.Mutex
	queries []application.SubscribeChanges
}

func newWatchCore(c *qt.C, subs ...*pushed) *watchCore {
	c.Helper()
	w := &watchCore{c: c, h: newHarness(c)}
	w.srv, _ = w.h.serveWith(newFakeCore(c), func(cfg *local.Config) {
		cfg.Subscribe = func(_ context.Context, _ application.Actor, q application.SubscribeChanges) (local.Subscription, error) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.queries = append(w.queries, q)
			return subs[len(w.queries)-1], nil
		}
	})
	return w
}

// watching is a `changes watch` that runs.
type watching struct {
	out       lines
	stderr    *bytes.Buffer
	done      chan int
	interrupt context.CancelFunc
}

func (w *watchCore) watch(args ...string) *watching {
	r := &watching{out: make(lines, 8), stderr: &bytes.Buffer{}, done: make(chan int, 1)}
	env := w.h.env
	env.Stdout, env.Stderr = r.out, r.stderr
	ctx, cancel := context.WithCancel(w.c.Context())
	w.c.Cleanup(cancel)
	r.interrupt = cancel
	go func() { r.done <- cli.Main(ctx, append([]string{"changes", "watch"}, args...), env) }()
	return r
}

// ended returns the exit status and the standard error of the watch.
func (r *watching) ended(c *qt.C) (int, string) {
	c.Helper()
	code := exitOf(c, r.done)
	return code, r.stderr.String()
}

func (w *watchCore) subscribed() []application.SubscribeChanges {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.queries)
}

// TestChangesWatch runs `changes watch` twice on one core: the first
// ends with its interrupt and exits 0; the second, from a position, ends
// when the core drains, exits 1 and names the position of the last
// notification it printed.
func TestChangesWatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws := must(c, wsID, domain.ParseWorkspaceID)
	task := "7a1c0000-0000-4000-8000-0000000000aa"
	subs := []*pushed{newPushed(3), newPushed(5)}
	core := newWatchCore(c, subs...)

	r := core.watch()
	c.Assert(r.out.next(c), qt.Equals, `{"epoch":"e1","seq":3}`+"\n")
	subs[0].push(application.Notice{Workspace: ws, Seq: 4, Changes: []application.ChangeRecord{
		{Workspace: ws, Seq: 4, Kind: "task", ID: task, Revision: 2, Op: application.ChangeChanged},
	}})
	c.Assert(r.out.next(c), qt.Equals, `{"jsonrpc":"2.0","method":"changes.committed","params":{"workspace_id":"`+wsID+
		`","seq":4,"changes":[{"kind":"task","id":"`+task+`","revision":2,"op":"changed"}]}}`+"\n")
	r.interrupt()
	code, errOut := r.ended(c)
	c.Assert([]any{code, errOut}, qt.DeepEquals, []any{0, ""}, qt.Commentf("an interrupt is how the owner ends a watch"))

	r = core.watch("--epoch", "e1", "--after", "3")
	c.Assert(r.out.next(c), qt.Equals, `{"epoch":"e1","seq":5}`+"\n")
	subs[1].push(application.Notice{Workspace: ws, Seq: 9, Resync: true})
	c.Assert(r.out.next(c), qt.Equals, `{"jsonrpc":"2.0","method":"changes.resync","params":{"workspace_id":"`+wsID+`","seq":9}}`+"\n")
	subs[1].push(application.Notice{Workspace: ws, Seq: 10, Changes: []application.ChangeRecord{
		{Workspace: ws, Seq: 10, Kind: "task", ID: task, Revision: 3, Op: application.ChangeChanged},
	}})
	c.Assert(r.out.next(c), qt.Equals, `{"jsonrpc":"2.0","method":"changes.committed","params":{"workspace_id":"`+wsID+
		`","seq":10,"changes":[{"kind":"task","id":"`+task+`","revision":3,"op":"changed"}]}}`+"\n")
	core.srv.Drain()
	code, errOut = r.ended(c)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals, "taskline: the core ended the watch; continue it with --epoch e1 --after 10: wait on the session: EOF\n")

	c.Assert(core.subscribed(), qt.CmpEquals(cmpopts.EquateComparable(domain.WorkspaceID{})), []application.SubscribeChanges{
		{Workspace: ws},
		{Workspace: ws, Epoch: "e1", After: 3},
	})
}

// TestChangesWatchEndsBeforeItsReplay ends a watch from a position before
// it printed a notification: the commits up to the head may not have come,
// so the watch continues from the position it was given, in its epoch.
func TestChangesWatchEndsBeforeItsReplay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newWatchCore(c, newPushed(5))
	r := core.watch("--epoch", "e0", "--after", "2")
	c.Assert(r.out.next(c), qt.Equals, `{"epoch":"e1","seq":5}`+"\n")
	core.srv.Drain()
	code, errOut := r.ended(c)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals, "taskline: the core ended the watch; continue it with --epoch e0 --after 2: wait on the session: EOF\n")
}

// TestChangesWatchContinuesAfterItsLastNotification drains a watch after
// a commit and a resync, in either order: the position it names is the
// sequence of the last one.
func TestChangesWatchContinuesAfterItsLastNotification(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		resync []bool
	}{
		{name: "a resync last", resync: []bool{false, true}},
		{name: "a commit last", resync: []bool{true, false}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			ws := must(c, wsID, domain.ParseWorkspaceID)
			sub := newPushed(5)
			core := newWatchCore(c, sub)
			r := core.watch("--epoch", "e1", "--after", "5")
			c.Assert(r.out.next(c), qt.Equals, `{"epoch":"e1","seq":5}`+"\n")
			for i, resync := range tc.resync {
				seq := int64(6 + i)
				n, method := application.Notice{Workspace: ws, Seq: seq, Resync: true}, "changes.resync"
				if !resync {
					n, method = application.Notice{Workspace: ws, Seq: seq, Changes: []application.ChangeRecord{{
						Workspace: ws, Seq: seq, Kind: "task", ID: "7a1c0000-0000-4000-8000-0000000000aa", Revision: 1,
						Op: application.ChangeChanged,
					}}}, "changes.committed"
				}
				sub.push(n)
				c.Assert(r.out.next(c), qt.Contains, `"method":"`+method+`"`)
			}
			core.srv.Drain()
			code, errOut := r.ended(c)
			c.Assert(code, qt.Equals, 1)
			c.Assert(errOut, qt.Equals, "taskline: the core ended the watch; continue it with --epoch e1 --after 7: wait on the session: EOF\n")
		})
	}
}

func TestChangesWatchNeedsTheEpochWithAPosition(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	c.Assert(h.fails("changes", "watch", "--after", "3"), qt.Equals,
		"taskline: if any flags in the group [epoch after] are set they must all be set; missing [epoch]\n")
}

// TestChangesWatchRefusesAnEmptyEpoch refuses --epoch "" before it
// connects: without an epoch the core cannot continue the position, and
// the watch would start at the head.
func TestChangesWatchRefusesAnEmptyEpoch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	c.Assert(h.fails("changes", "watch", "--epoch", "", "--after", "3"), qt.Equals,
		"taskline: --epoch: the epoch must not be empty\n")
}
