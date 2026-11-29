package application_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/testlimit"
)

// withHub gives the env a new hub with cfg, which a new service publishes
// to.
func (e *env) withHub(cfg application.HubConfig) {
	e.c.Helper()
	cfg.Store = e.store
	e.hub = application.NewHub(cfg)
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("service"), Lineage: lineage, Publisher: e.hub,
	})
	e.c.Cleanup(e.svc.Close)
}

// errStoreFailed is the failure of a transaction that does not commit.
var errStoreFailed = errors.New("the commit failed")

// subscribe subscribes the env's actor to its workspace after the
// position (epoch, after).
func (e *env) subscribe(epoch string, after int64) *application.Subscription {
	e.c.Helper()
	return e.subscribeAt(epoch, after, 0)
}

// subscribeAt subscribes after the position (epoch, after, index).
func (e *env) subscribeAt(epoch string, after int64, index int) *application.Subscription {
	e.c.Helper()
	sub, err := e.hub.Subscribe(e.c.Context(), e.actor, application.SubscribeChanges{
		Workspace: e.ws, Epoch: epoch, After: after, AfterIndex: index,
	})
	e.c.Assert(err, qt.IsNil)
	e.c.Cleanup(sub.Close)
	return sub
}

// note is a notice as the tests compare it: its sequence, whether it is a
// resync, and the IDs and revisions of its records.
type note struct {
	seq    int64
	resync bool
	refs   []string
}

func notesOf(ns []application.Notice) []note {
	out := []note{}
	for _, n := range ns {
		nt := note{seq: n.Seq, resync: n.Resync}
		for _, r := range n.Changes {
			nt.refs = append(nt.refs, r.Kind+":"+r.ID+"@"+strings.Repeat("+", int(r.Revision))+":"+string(r.Op))
		}
		out = append(out, nt)
	}
	return out
}

// ref is the form notesOf gives a change record of a task whose revision
// rev the commit made.
func ref(id domain.TaskID, rev int) string {
	return "task:" + id.String() + "@" + strings.Repeat("+", rev) + ":" + string(application.ChangeChanged)
}

func resync(seq int64) note { return note{seq: seq, resync: true} }

var noteCmp = qt.CmpEquals(cmp.AllowUnexported(note{}))

// waitReady waits, within the real-time bound, until sub has notices.
func waitReady(c *qt.C, sub *application.Subscription) {
	c.Helper()
	timer := clock.Real{}.NewTimer(2 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case <-sub.Ready():
	case <-timer.C():
		c.Fatal("no notice arrived")
	}
}

// TestAPublishFollowsTheCommit holds a command's transaction after its
// function returned and checks that its subscriber learns nothing until
// the commit, then gets the commit's records under its sequence.
func TestAPublishFollowsTheCommit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	sub := e.subscribe("", 0)
	c.Assert(sub.Head(), qt.Equals, int64(0))

	reached, release := e.store.holdCommit()
	t.Cleanup(release)
	id := e.taskID()
	done := make(chan error, 1)
	go func() {
		_, err := e.svc.CreateTask(context.WithoutCancel(t.Context()), e.actor, application.CreateTask{
			Workspace: e.ws, Key: e.key(), ID: id, Title: "Held",
		})
		done <- err
	}()
	timer := clock.Real{}.NewTimer(2 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case <-reached:
	case <-timer.C():
		c.Fatal("the command did not reach its commit")
	}
	select {
	case <-sub.Ready():
		c.Fatal("a notice came before the commit")
	default:
	}
	c.Assert(sub.Take(), qt.HasLen, 0)

	release()
	select {
	case err := <-done:
		c.Assert(err, qt.IsNil)
	case <-timer.C():
		c.Fatal("the command did not finish")
	}
	waitReady(c, sub)
	c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: 1, refs: []string{ref(id, 1)}}})
}

// spyPublisher counts the commits a service publishes and passes them on.
type spyPublisher struct {
	next  application.Publisher
	calls atomic.Int64
}

func (p *spyPublisher) Publish(c application.Commit) {
	p.calls.Add(1)
	p.next.Publish(c)
}

// TestOnlyAppliedCommandsPublish checks that a failure, an unchanged
// result, a replay and a denial publish nothing, so a subscriber sees
// only the commits the feed lists. The publisher counts the calls
// themselves: the hub would drop an empty commit, so the subscriber alone
// cannot tell.
func TestOnlyAppliedCommandsPublish(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	spy := &spyPublisher{next: e.hub}
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("spied"), Lineage: lineage,
		Tokens: e.tokens, Random: &counterReader{}, Version: version, BuildID: buildID, Publisher: spy,
	})
	c.Cleanup(e.svc.Close)
	sub := e.subscribe("", 0)

	key, id := e.key(), e.taskID()
	cmd := application.CreateTask{Workspace: e.ws, Key: key, ID: id, Title: "Once"}
	_, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: 1, refs: []string{ref(id, 1)}}})
	c.Assert(spy.calls.Load(), qt.Equals, int64(1))

	res, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Replayed, qt.IsTrue)
	res, err = e.update(e.key(), id, 1, domain.TaskPatch{Title: domain.Set("Once")})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	_, err = e.update(e.key(), id, 7, domain.TaskPatch{Title: domain.Set("Stale")})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	e.store.fail = errStoreFailed
	_, err = e.update(e.key(), id, 1, domain.TaskPatch{Title: domain.Set("Lost")})
	c.Assert(err, qt.ErrorIs, errStoreFailed)
	_, tok := e.register("reader", domain.ScopeRead)
	_, err = e.createAs(e.login("reader", tok), "Denied")
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	// The denial's audit record is written after the reply. Close waits
	// for that write, and the service writes later denials before their
	// replies.
	e.svc.Close()

	c.Assert(spy.calls.Load(), qt.Equals, int64(1), qt.Commentf("nothing after the first commit published"))
	c.Assert(sub.Take(), qt.HasLen, 0)
	res, err = e.update(e.key(), id, 1, domain.TaskPatch{Title: domain.Set("Twice")})
	c.Assert(err, qt.IsNil)
	c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: 2, refs: []string{ref(id, 2)}}},
		qt.Commentf("the next applied command takes the next sequence"))
	c.Assert(res.CommitSeq, qt.Equals, int64(2))
	c.Assert(spy.calls.Load(), qt.Equals, int64(2))
}

// parkingPublisher holds the next commit it is given until resume is
// closed, as a command whose goroutine is descheduled between its commit
// and its publish does, and passes every commit on.
type parkingPublisher struct {
	next   application.Publisher
	park   atomic.Bool
	parked chan struct{}
	resume chan struct{}
}

func newParkingPublisher(next application.Publisher) *parkingPublisher {
	return &parkingPublisher{next: next, parked: make(chan struct{}), resume: make(chan struct{})}
}

func (p *parkingPublisher) Publish(c application.Commit) {
	if p.park.CompareAndSwap(true, false) {
		close(p.parked)
		<-p.resume
	}
	p.next.Publish(c)
}

// TestACommandAfterALatePublishLeavesItsNotice publishes a commit late,
// after a replay of the same command, and after an unchanged edit, which
// both carry the sequence of the commit that is late. The subscriber
// still gets that commit's records: neither of them publishes an empty
// commit of the same sequence, which the hub would take for it.
func TestACommandAfterALatePublishLeavesItsNotice(t *testing.T) {
	t.Parallel()
	for name, later := range map[string]func(e *env, svc *application.Service, id domain.TaskID, cmd application.CreateTask) int64{
		"a replay": func(e *env, svc *application.Service, _ domain.TaskID, cmd application.CreateTask) int64 {
			res, err := svc.CreateTask(e.c.Context(), e.actor, cmd)
			e.c.Assert(err, qt.IsNil)
			e.c.Assert(res.Replayed, qt.IsTrue)
			return res.CommitSeq
		},
		"an unchanged edit": func(e *env, svc *application.Service, id domain.TaskID, cmd application.CreateTask) int64 {
			res, err := svc.UpdateTask(e.c.Context(), e.actor, application.UpdateTask{
				Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Patch: domain.TaskPatch{Title: domain.Set(cmd.Title)},
			})
			e.c.Assert(err, qt.IsNil)
			e.c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
			return res.CommitSeq
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)
			pub := newParkingPublisher(e.hub)
			pub.park.Store(true)
			svc := application.New(application.Config{
				Store: e.store, Clock: e.clock, IDs: ids.NewSequence("parked"), Lineage: lineage, Publisher: pub,
			})
			c.Cleanup(svc.Close)
			sub := e.subscribe("", 0)

			id := e.taskID()
			cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: id, Title: "Original"}
			done := make(chan error, 1)
			go func() {
				_, err := svc.CreateTask(context.WithoutCancel(t.Context()), e.actor, cmd)
				done <- err
			}()
			timer := clock.Real{}.NewTimer(2 * time.Second * testlimit.Scale)
			defer timer.Stop()
			select {
			case <-pub.parked:
			case <-timer.C():
				c.Fatal("the create did not publish")
			}
			c.Assert(later(e, svc, id, cmd), qt.Equals, int64(1), qt.Commentf("it carries the late commit's sequence"))
			close(pub.resume)
			select {
			case err := <-done:
				c.Assert(err, qt.IsNil)
			case <-timer.C():
				c.Fatal("the create did not finish")
			}
			c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: 1, refs: []string{ref(id, 1)}}})
		})
	}
}

// TestTheHubIgnoresACommitWithoutRecords hands the hub an empty commit of
// the sequence that a real commit takes next: the real one's notice
// follows, and the empty one leaves no trace.
func TestTheHubIgnoresACommitWithoutRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	sub := e.subscribe("", 0)
	e.hub.Publish(application.Commit{Workspace: e.ws, Seq: 1})
	c.Assert(sub.Take(), qt.HasLen, 0)
	id := e.create("Real").Task().ID()
	c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: 1, refs: []string{ref(id, 1)}}})
}

// TestSubscribeReplaysFromAPosition checks the replay of the commits after
// a position and the switch to live commits, and that a subscription
// without a position starts at the last commit.
func TestSubscribeReplaysFromAPosition(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.create("One")
	r2, r3 := e.create("Two"), e.create("Three")
	epoch := e.changes(0, 0).Epoch

	from1 := e.subscribe(epoch, 1)
	c.Assert(from1.Epoch(), qt.Equals, epoch)
	c.Assert(from1.Head(), qt.Equals, int64(3))
	head := e.subscribe("", 0)
	c.Assert(head.Head(), qt.Equals, int64(3))
	c.Assert(head.Take(), qt.HasLen, 0, qt.Commentf("no position replays nothing"))
	current := e.subscribe(epoch, 3)
	c.Assert(current.Take(), qt.HasLen, 0, qt.Commentf("a position at the last commit replays nothing"))
	r4 := e.create("Four")

	task := func(r application.MutationResult) string { return ref(r.Task().ID(), 1) }
	c.Assert(notesOf(from1.Take()), noteCmp, []note{
		{seq: 2, refs: []string{task(r2)}}, {seq: 3, refs: []string{task(r3)}}, {seq: 4, refs: []string{task(r4)}},
	})
	c.Assert(notesOf(head.Take()), noteCmp, []note{{seq: 4, refs: []string{task(r4)}}})
	c.Assert(notesOf(current.Take()), noteCmp, []note{{seq: 4, refs: []string{task(r4)}}})
}

// TestSubscribeResyncsWhatItCannotReplay checks that a position the feed
// cannot continue, or one more commits behind than a queue holds, starts
// with one resync through the last commit, and that live commits follow
// it.
func TestSubscribeResyncsWhatItCannotReplay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.withHub(application.HubConfig{QueueCommits: 2})
	for range 3 {
		e.create("Before")
	}
	epoch := e.changes(0, 0).Epoch
	tests := []struct {
		name  string
		epoch string
		after int64
	}{
		{"another epoch", "another", 3},
		{"no epoch", "", 2},
		{"above the last commit", epoch, 4},
		{"more behind than a queue holds", epoch, 0},
	}
	var subs []*application.Subscription
	for _, tc := range tests {
		sub := e.subscribe(tc.epoch, tc.after)
		c.Assert(notesOf(sub.Take()), noteCmp, []note{resync(3)}, qt.Commentf("%s", tc.name))
		subs = append(subs, sub)
	}
	after := e.create("After")
	for i, tc := range tests {
		c.Assert(notesOf(subs[i].Take()), noteCmp, []note{{seq: 4, refs: []string{ref(after.Task().ID(), 1)}}},
			qt.Commentf("%s", tc.name))
	}
	got := notesOf(e.subscribe(epoch, 2).Take())
	c.Assert(got, qt.HasLen, 2, qt.Commentf("as many commits as a queue holds replay"))
	c.Assert([]int64{got[0].seq, got[1].seq}, qt.DeepEquals, []int64{3, 4})
	c.Assert(got[0].resync || got[1].resync, qt.IsFalse)
}

// TestASubscriptionInsideACommitStartsWithAResync subscribes at the
// position of a page that ended inside a commit: a notice names a whole
// commit, so the subscription starts with a resync through the last
// commit, and the live commits follow it with no gap. The client's feed
// read from its position then holds the rest of the commit. Positions
// with an index that no page gives start with a resync too.
func TestASubscriptionInsideACommitStartsWithAResync(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.store.commit(e.ws, 3)
	e.store.commit(e.ws, application.MaxPageChanges+10)
	all := e.store.snapshot().changes
	first := e.indexed(1, 0, 0)
	c.Assert(stepOf(first), qt.DeepEquals, step{Next: 1, Index: application.MaxPageChanges, More: true, Held: application.MaxPageChanges})

	tests := []struct {
		name  string
		epoch string
		after int64
		index int
	}{
		{"inside the last commit", epoch, first.Next, first.NextIndex},
		{"an index without an epoch", "", 0, 1},
		{"an index after the last commit", epoch, 2, 1},
	}
	var subs []*application.Subscription
	for _, tc := range tests {
		sub := e.subscribeAt(tc.epoch, tc.after, tc.index)
		c.Assert(sub.Head(), qt.Equals, int64(2))
		c.Assert(notesOf(sub.Take()), noteCmp, []note{resync(2)}, qt.Commentf("%s", tc.name))
		subs = append(subs, sub)
	}
	after := e.create("After")
	for i, tc := range tests {
		c.Assert(notesOf(subs[i].Take()), noteCmp, []note{{seq: 3, refs: []string{ref(after.Task().ID(), 1)}}},
			qt.Commentf("%s", tc.name))
	}
	rest := e.indexed(first.Next, first.NextIndex, 0)
	c.Assert(rest.Changes, qt.CmpEquals(cmpDomain), e.store.snapshot().changes[3+application.MaxPageChanges:])
	c.Assert(len(first.Changes)+len(rest.Changes), qt.Equals, len(all)-3+1, qt.Commentf("the rest of commit 2, then commit 3"))
}

// changesSpy is a store that records the limit of each change record read.
type changesSpy struct {
	application.Store
	limits []int
}

func (s *changesSpy) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	return s.Store.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		return fn(ctx, spiedTx{ReadTx: tx, spy: s})
	})
}

type spiedTx struct {
	application.ReadTx
	spy *changesSpy
}

func (tx spiedTx) Changes(
	ctx context.Context, ws domain.WorkspaceID, after application.FeedPosition, through int64, limit int,
) ([]application.ChangeRecord, error) {
	tx.spy.limits = append(tx.spy.limits, limit)
	return tx.ReadTx.Changes(ctx, ws, after, through, limit)
}

// TestTheReplayReadsNoMoreThanAQueueHolds checks that a replay reads one
// change record more than a queue holds at most, and none when it is more
// commits behind than a queue holds: a subscription that would overflow
// its queue starts with a resync without reading what it drops.
func TestTheReplayReadsNoMoreThanAQueueHolds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	for range 3 {
		e.create("Before")
	}
	epoch := e.changes(0, 0).Epoch
	spy := &changesSpy{Store: e.store}
	hub := application.NewHub(application.HubConfig{Store: spy, QueueCommits: 3, QueueChanges: 2})
	subscribe := func(after int64) []note {
		sub, err := hub.Subscribe(t.Context(), e.actor, application.SubscribeChanges{Workspace: e.ws, Epoch: epoch, After: after})
		c.Assert(err, qt.IsNil)
		t.Cleanup(sub.Close)
		return notesOf(sub.Take())
	}

	c.Assert(subscribe(0), noteCmp, []note{resync(3)}, qt.Commentf("three records, more than a queue holds"))
	c.Assert(spy.limits, qt.DeepEquals, []int{3})
	got := subscribe(1)
	c.Assert(got, qt.HasLen, 2, qt.Commentf("two records replay"))
	c.Assert([]int64{got[0].seq, got[1].seq}, qt.DeepEquals, []int64{2, 3})
	c.Assert(spy.limits, qt.DeepEquals, []int{3, 3})
	e.create("After")
	c.Assert(subscribe(0), noteCmp, []note{resync(4)}, qt.Commentf("four commits, more than a queue holds"))
	c.Assert(spy.limits, qt.DeepEquals, []int{3, 3}, qt.Commentf("no read for a replay that cannot fit"))
}

// TestAReplayKeepsTheRecordsOfACommitTogether checks that the records a
// replay reads under one sequence become one notice, in their order, as
// for a command that changes two entities.
func TestAReplayKeepsTheRecordsOfACommitTogether(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	first, second := e.create("First").Task().ID(), e.create("Second").Task().ID()
	epoch := e.changes(0, 0).Epoch
	hub := application.NewHub(application.HubConfig{Store: twinStore{Store: e.store}})
	sub, err := hub.Subscribe(t.Context(), e.actor, application.SubscribeChanges{Workspace: e.ws, Epoch: epoch, After: 0})
	c.Assert(err, qt.IsNil)
	t.Cleanup(sub.Close)
	twin := func(id domain.TaskID) string {
		return "task:" + id.String() + "/twin@+:" + string(application.ChangeChanged)
	}
	c.Assert(notesOf(sub.Take()), noteCmp, []note{
		{seq: 1, refs: []string{ref(first, 1), twin(first)}},
		{seq: 2, refs: []string{ref(second, 1), twin(second)}},
	})
}

// twinStore is a store whose feed holds, after each change record, a
// second one of a made-up entity under the same sequence. It returns at
// most limit records, as a store does.
type twinStore struct {
	application.Store
}

func (s twinStore) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	return s.Store.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		return fn(ctx, twinTx{ReadTx: tx})
	})
}

type twinTx struct {
	application.ReadTx
}

func (tx twinTx) Changes(
	ctx context.Context, ws domain.WorkspaceID, after application.FeedPosition, through int64, limit int,
) ([]application.ChangeRecord, error) {
	records, err := tx.ReadTx.Changes(ctx, ws, after, through, limit)
	var out []application.ChangeRecord
	for _, r := range records {
		twin := r
		twin.ID, twin.Ordinal = r.ID+"/twin", r.Ordinal+1
		out = append(out, r, twin)
	}
	return out[:min(len(out), limit)], err
}

// TestCommitsPublishedDuringTheReplayFollowIt publishes commits while a
// subscription reads the feed, as concurrent commands do: one the read
// sees, which is dropped, the next ones, which follow the replay, and
// more than a queue holds, which end in a resync.
func TestCommitsPublishedDuringTheReplayFollowIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.create("Seen by the read")
	view := &viewHook{Store: e.store}
	hub := application.NewHub(application.HubConfig{Store: view, QueueCommits: 3})
	commit := func(seq int64) application.Commit {
		return application.Commit{Workspace: e.ws, Seq: seq, Changes: []application.ChangeRecord{{
			Workspace: e.ws, Seq: seq, Kind: application.KindTask, ID: e.taskID().String(), Revision: 1, Op: application.ChangeChanged,
		}}}
	}
	subscribe := func(seqs ...int64) []note {
		view.before = func() {
			for _, s := range seqs {
				hub.Publish(commit(s))
			}
		}
		sub, err := hub.Subscribe(t.Context(), e.actor, application.SubscribeChanges{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		t.Cleanup(sub.Close)
		c.Assert(sub.Head(), qt.Equals, int64(1))
		return notesOf(sub.Take())
	}

	got := subscribe(1, 2, 3)
	c.Assert(got, qt.HasLen, 2)
	c.Assert([]int64{got[0].seq, got[1].seq}, qt.DeepEquals, []int64{2, 3}, qt.Commentf("the read covers 1"))
	c.Assert(got[0].resync || got[1].resync, qt.IsFalse)
	c.Assert(subscribe(2, 3, 4, 5, 6), noteCmp, []note{resync(6)}, qt.Commentf("held beyond the bound"))
	held := subscribe(1, 2, 3, 4)
	for i := range held {
		held[i].refs = nil
	}
	c.Assert(held, noteCmp, []note{{seq: 2}, {seq: 3}, resync(4)},
		qt.Commentf("three are held, the read covers 1, and 4 is past the bound"))
	c.Assert(subscribe(3), noteCmp, []note{resync(3)}, qt.Commentf("a gap after the read"))
}

// viewHook is a store that runs before ahead of each read transaction and
// after once it ends, when they are set.
type viewHook struct {
	application.Store
	before, after func()
}

func (v *viewHook) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	if v.before != nil {
		v.before()
	}
	err := v.Store.View(ctx, fn)
	if v.after != nil {
		v.after()
	}
	return err
}

// TestAnEmptyFeedResyncsAnUnknownPosition checks that a position from
// another epoch on a feed without commits still starts with a resync, so
// the client reads the feed and learns that its position resets.
func TestAnEmptyFeedResyncsAnUnknownPosition(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	c.Assert(notesOf(e.subscribe("another", 0).Take()), noteCmp, []note{resync(0)})
	c.Assert(e.subscribe(e.changes(0, 0).Epoch, 0).Take(), qt.HasLen, 0, qt.Commentf("the start of this epoch is valid"))
}

// TestAQueueThatOverflowsBecomesOneResync checks that a subscriber that
// does not take its notices costs the commands nothing: every command
// applies, and the subscriber finds one resync through the last commit,
// after which the commits follow again.
func TestAQueueThatOverflowsBecomesOneResync(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  application.HubConfig
		ok   int
	}{
		{"commits", application.HubConfig{QueueCommits: 3}, 3},
		{"references", application.HubConfig{QueueChanges: 2}, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)
			e.withHub(tc.cfg)
			slow, full := e.subscribe("", 0), e.subscribe("", 0)
			for range tc.ok {
				e.create("Fits")
			}
			c.Assert(full.Take(), qt.HasLen, tc.ok, qt.Commentf("a full queue holds every notice"))
			e.create("Overflows by one")
			c.Assert(notesOf(slow.Take()), noteCmp, []note{resync(int64(tc.ok) + 1)}, qt.Commentf("one notice past a full queue"))
			for range 50 {
				e.create("Overflows")
			}
			c.Assert(notesOf(slow.Take()), noteCmp, []note{resync(int64(tc.ok) + 51)})
			c.Assert(notesOf(full.Take()), noteCmp, []note{resync(int64(tc.ok) + 51)})
			next := e.create("Again")
			c.Assert(notesOf(slow.Take()), noteCmp, []note{
				{seq: int64(tc.ok) + 52, refs: []string{ref(next.Task().ID(), 1)}},
			})
		})
	}
}

// TestPublishCoalescesWhatANoticeCannotCarry publishes commits that no
// command makes yet: one with more records than a notice carries, and
// commits out of order or with a gap. Each becomes a resync, a late
// commit the queue covers is dropped, and a resync absorbs the commits
// queued behind it.
func TestPublishCoalescesWhatANoticeCannotCarry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	sub := e.subscribe("", 0)
	commit := func(seq int64, n int) application.Commit {
		out := application.Commit{Workspace: e.ws, Seq: seq}
		for i := range n {
			out.Changes = append(out.Changes, application.ChangeRecord{
				Workspace: e.ws, Seq: seq, Ordinal: i, Kind: application.KindTask, ID: e.taskID().String(), Revision: 1,
				Op: application.ChangeChanged,
			})
		}
		return out
	}

	e.hub.Publish(commit(1, application.MaxNotifiedChanges))
	c.Assert(sub.Take()[0].Changes, qt.HasLen, application.MaxNotifiedChanges, qt.Commentf("the most a notice carries"))
	e.hub.Publish(commit(2, application.MaxNotifiedChanges+1))
	c.Assert(notesOf(sub.Take()), noteCmp, []note{resync(2)})
	e.hub.Publish(commit(4, 1))
	e.hub.Publish(commit(3, 1))
	e.hub.Publish(commit(5, 1))
	c.Assert(notesOf(sub.Take()), noteCmp, []note{resync(5)},
		qt.Commentf("a gap resyncs, the late commit is covered, and the resync absorbs what follows"))
	e.hub.Publish(commit(5, 1))
	e.hub.Publish(commit(6, 1))
	got := notesOf(sub.Take())
	c.Assert(got, qt.HasLen, 1)
	c.Assert(got[0].seq, qt.Equals, int64(6))
	c.Assert(got[0].resync, qt.IsFalse)
}

// TestASubscriptionSeesOnlyItsWorkspace checks that commits of another
// workspace do not reach a subscription, and that a closed subscription
// gets nothing more.
func TestASubscriptionSeesOnlyItsWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	sub := e.subscribe("", 0)
	elsewhere, err := e.hub.Subscribe(t.Context(), e.actor, application.SubscribeChanges{Workspace: other})
	c.Assert(err, qt.IsNil)
	t.Cleanup(elsewhere.Close)

	_, err = e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: other, Key: e.key(), Title: "Other"})
	c.Assert(err, qt.IsNil)
	c.Assert(sub.Take(), qt.HasLen, 0)
	c.Assert(elsewhere.Take(), qt.HasLen, 1)

	sub.Close()
	sub.Close()
	e.create("After the close")
	c.Assert(sub.Take(), qt.HasLen, 0)
}

// TestSubscribeIsAuthorized applies the rules of changes.list: a stranger
// does not learn that the workspace exists, an MCP client with the read
// scope subscribes, and a revoked one is refused.
func TestSubscribeIsAuthorized(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	q := application.SubscribeChanges{Workspace: e.ws}

	_, err := e.hub.Subscribe(t.Context(), application.Actor{Principal: e.principal()}, q)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.hub.Subscribe(t.Context(), e.actor, application.SubscribeChanges{Workspace: e.workspace()})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a workspace that does not exist"))
	c.Assert(e.hub.Subscribers(), qt.Equals, 0, qt.Commentf("a refused subscription is not kept"))
	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)
	sub, err := e.hub.Subscribe(t.Context(), reader, q)
	c.Assert(err, qt.IsNil)
	t.Cleanup(sub.Close)
	e.create("Seen")
	c.Assert(sub.Take(), qt.HasLen, 1, qt.Commentf("the read scope subscribes"))

	_, err = e.svc.RevokeClient(t.Context(), e.actor, "reader")
	c.Assert(err, qt.IsNil)
	_, err = e.hub.Subscribe(t.Context(), reader, q)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
	c.Assert(e.hub.Subscribers(), qt.Equals, 1)
	sub.Close()
	c.Assert(e.hub.Subscribers(), qt.Equals, 0, qt.Commentf("a closed subscription is not kept"))
	sub.Close()
	e.create("After the close")
	c.Assert(sub.Take(), qt.HasLen, 0)
}

func TestSubscribeValidates(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	tests := []struct {
		name  string
		q     application.SubscribeChanges
		field string
	}{
		{"no workspace", application.SubscribeChanges{}, "workspace_id"},
		{"long epoch", application.SubscribeChanges{Workspace: e.ws, Epoch: strings.Repeat("ж", application.MaxEpochLength+1)}, "epoch"},
		{"negative position", application.SubscribeChanges{Workspace: e.ws, After: -1}, "after_seq"},
		{"negative index", application.SubscribeChanges{Workspace: e.ws, AfterIndex: -1}, "after_index"},
	}
	for _, tc := range tests {
		_, err := e.hub.Subscribe(t.Context(), e.actor, tc.q)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		fe, ok := errors.AsType[*domain.FieldError](err)
		c.Assert(ok, qt.IsTrue)
		c.Assert(fe.Field, qt.Equals, tc.field, qt.Commentf("%s", tc.name))
	}
	c.Assert(e.hub.Subscribers(), qt.Equals, 0)
	sub, err := e.hub.Subscribe(t.Context(), e.actor, application.SubscribeChanges{
		Workspace: e.ws, Epoch: strings.Repeat("ж", application.MaxEpochLength),
	})
	c.Assert(err, qt.IsNil, qt.Commentf("the longest epoch is accepted"))
	sub.Close()
}
