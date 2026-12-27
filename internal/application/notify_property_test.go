package application_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// watcher is a client of a subscription as docs/api-and-mcp.md describes
// it: it applies each notice of a commit that follows its position, and at
// a resync reads the change feed from its position. It keeps the change
// records it has in applied, in order, and the sequence of the last notice
// in last, which the next one must exceed.
type watcher struct {
	sub     *application.Subscription
	epoch   string
	pos     int64
	last    int64
	applied []application.ChangeRecord
}

// latePublisher is the publisher of the machine's service. It keeps each
// commit it is given until the machine hands it to the hub, in any order,
// as commands do whose goroutines are descheduled between their commit
// and their publish. Its published field keeps every commit it was given,
// to check the publisher's contract.
type latePublisher struct {
	waiting   []application.Commit
	published []application.Commit
}

func (p *latePublisher) Publish(c application.Commit) {
	p.waiting = append(p.waiting, c)
	p.published = append(p.published, c)
}

// feedMachine runs commands and subscriptions in any order, hands their
// commits to the hub in any order, also while a subscription reads the
// feed, and checks that each subscriber's notices, plus the feed read from
// its last position, give exactly the stored change records.
type feedMachine struct {
	store    *memStore
	view     *viewHook
	pub      *latePublisher
	hub      *application.Hub
	svc      *application.Service
	ws       domain.WorkspaceID
	actor    application.Actor
	seq      *ids.Sequence
	tasks    []domain.TaskID
	titles   map[domain.TaskID]string
	revs     map[domain.TaskID]domain.Revision
	lastSent *application.CreateTask
	watchers []*watcher
}

func newFeedMachine(t *rapid.T) *feedMachine {
	m := &feedMachine{
		store: newMemStore(), pub: &latePublisher{}, seq: ids.NewSequence("feed"),
		titles: map[domain.TaskID]string{}, revs: map[domain.TaskID]domain.Revision{},
	}
	ws, err := domain.WorkspaceIDFrom(m.uuid(t))
	if err != nil {
		t.Fatal(err)
	}
	p, err := domain.PrincipalIDFrom(m.uuid(t))
	if err != nil {
		t.Fatal(err)
	}
	m.ws, m.actor = ws, application.Actor{Principal: p}
	m.store.addMember(ws, p)
	m.view = &viewHook{Store: m.store}
	// A small queue, so that subscribers that do not read overflow, and
	// that commits handed in during a read overflow what it holds.
	m.hub = application.NewHub(application.HubConfig{Store: m.view, QueueCommits: 3, QueueChanges: 4})
	clock := &stepClock{now: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)}
	m.svc = application.New(application.Config{Store: m.store, Clock: clock, IDs: ids.NewSequence("ids"), Lineage: lineage, Publisher: m.pub})
	return m
}

func (m *feedMachine) uuid(t *rapid.T) [16]byte {
	u, err := m.seq.NewUUID()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (m *feedMachine) key(t *rapid.T) domain.IdempotencyKey {
	k, err := domain.IdempotencyKeyFrom(m.uuid(t))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (m *feedMachine) create(t *rapid.T) {
	cmd := application.CreateTask{Workspace: m.ws, Key: m.key(t), Title: "Task"}
	res, err := m.svc.CreateTask(t.Context(), m.actor, cmd)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id := res.Task().ID()
	m.tasks, m.titles[id], m.revs[id], m.lastSent = append(m.tasks, id), "Task", 1, &cmd
}

// edit sets a task's title, to a new one or to the one it has.
func (m *feedMachine) edit(t *rapid.T) {
	if len(m.tasks) == 0 {
		t.Skip("no task")
	}
	id := rapid.SampledFrom(m.tasks).Draw(t, "task")
	title := rapid.SampledFrom([]string{"Task", "Edited", "Again"}).Draw(t, "title")
	res, err := m.svc.UpdateTask(t.Context(), m.actor, application.UpdateTask{
		Workspace: m.ws, Key: m.key(t), ID: id, ExpectedRevision: m.revs[id], Patch: domain.TaskPatch{Title: domain.Set(title)},
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	m.titles[id], m.revs[id] = title, res.Task().Revision()
}

// replay sends the last create again, which publishes nothing.
func (m *feedMachine) replay(t *rapid.T) {
	if m.lastSent == nil {
		t.Skip("nothing sent")
	}
	res, err := m.svc.CreateTask(t.Context(), m.actor, *m.lastSent)
	if err != nil || !res.Replayed {
		t.Fatalf("replay: %+v, %v", res, err)
	}
}

// hand passes one waiting commit to the hub.
func (m *feedMachine) hand(t *rapid.T) {
	if len(m.pub.waiting) == 0 {
		t.Skip("no commit waits")
	}
	m.handOne(t)
}

// handOne passes a waiting commit, any of them, to the hub.
func (m *feedMachine) handOne(t *rapid.T) {
	i := rapid.IntRange(0, len(m.pub.waiting)-1).Draw(t, "commit")
	c := m.pub.waiting[i]
	m.pub.waiting = slices.Delete(m.pub.waiting, i, i+1)
	m.hub.Publish(c)
}

// handSome passes any number of waiting commits to the hub.
func (m *feedMachine) handSome(t *rapid.T, label string) {
	for n := rapid.IntRange(0, len(m.pub.waiting)).Draw(t, label); n > 0; n-- {
		m.handOne(t)
	}
}

// subscribe adds a watcher at the last commit, at a position it has
// applied, or at a position from another epoch. While the subscription
// reads the feed, commits that wait reach the hub, before the read and
// after it, and a command may commit after the read, which the read does
// not see.
func (m *feedMachine) subscribe(t *rapid.T) {
	all := m.records(t, "", 0)
	head := int64(0)
	if len(all) > 0 {
		head = all[len(all)-1].Seq
	}
	w := &watcher{}
	q := application.SubscribeChanges{Workspace: m.ws}
	switch rapid.IntRange(0, 2).Draw(t, "from") {
	case 0:
		w.applied = all
	case 1:
		w.pos = rapid.Int64Range(0, head).Draw(t, "position")
		w.applied = slices.DeleteFunc(slices.Clone(all), func(r application.ChangeRecord) bool { return r.Seq > w.pos })
		q.Epoch, q.After = m.epoch(t), w.pos
	default:
		w.pos = rapid.Int64Range(0, head+1).Draw(t, "foreign position")
		w.applied = all
		q.Epoch, q.After = "another", w.pos
	}
	m.view.before = func() { m.handSome(t, "handed before the read") }
	m.view.after = func() {
		if rapid.Bool().Draw(t, "commit after the read") {
			m.create(t)
		}
		m.handSome(t, "handed after the read")
	}
	sub, err := m.hub.Subscribe(t.Context(), m.actor, q)
	m.view.before, m.view.after = nil, nil
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(sub.Close)
	w.sub, w.epoch, w.last = sub, q.Epoch, w.pos
	if q.Epoch == "another" {
		// A position in another epoch says nothing of this one's commits.
		w.last = -1
	}
	if q.Epoch == "" {
		w.epoch, w.pos, w.last = sub.Epoch(), sub.Head(), sub.Head()
	}
	m.watchers = append(m.watchers, w)
}

// take makes a watcher apply the notices it has.
func (m *feedMachine) take(t *rapid.T) {
	if len(m.watchers) == 0 {
		t.Skip("no watcher")
	}
	m.apply(t, rapid.SampledFrom(m.watchers).Draw(t, "watcher"))
}

// apply applies the notices w has.
func (m *feedMachine) apply(t *rapid.T, w *watcher) {
	for _, n := range w.sub.Take() {
		if n.Seq <= w.last {
			t.Fatalf("notice %d after %d: the stream went back", n.Seq, w.last)
		}
		w.last = n.Seq
		switch {
		case n.Resync:
			m.catchUp(t, w, n.Seq)
		case n.Seq <= w.pos:
			// A resync before it made the watcher read past it.
		case n.Seq == w.pos+1:
			w.applied, w.pos = append(w.applied, n.Changes...), n.Seq
		default:
			t.Fatalf("notice %d after position %d: a gap", n.Seq, w.pos)
		}
	}
}

// catchUp reads the feed from the watcher's position until it has
// applied through seq, starting over when the feed resets the position.
// A page that does not advance the position ends the check, so a feed
// that claims more forever fails instead of hanging.
func (m *feedMachine) catchUp(t *rapid.T, w *watcher, seq int64) {
	reset := false
	for {
		page, err := m.svc.ListChanges(t.Context(), m.actor, application.ListChanges{Workspace: m.ws, Epoch: w.epoch, After: w.pos})
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if page.Reset {
			if reset {
				t.Fatalf("list after the reset: %+v resets again", page)
			}
			reset = true
			w.applied, w.epoch, w.pos = nil, page.Epoch, 0
			continue
		}
		if page.Next <= w.pos && (page.More || w.pos < seq) {
			t.Fatalf("list after %d: %+v does not advance", w.pos, page)
		}
		w.applied, w.epoch, w.pos = append(w.applied, page.Changes...), page.Epoch, page.Next
		if !page.More && w.pos >= seq {
			return
		}
	}
}

func (m *feedMachine) epoch(t *rapid.T) string {
	page, err := m.svc.ListChanges(t.Context(), m.actor, application.ListChanges{Workspace: m.ws})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return page.Epoch
}

// records returns the stored change records after the position.
func (m *feedMachine) records(t *rapid.T, epoch string, after int64) []application.ChangeRecord {
	var out []application.ChangeRecord
	for {
		page, err := m.svc.ListChanges(t.Context(), m.actor, application.ListChanges{Workspace: m.ws, Epoch: epoch, After: after})
		if err != nil || page.Reset {
			t.Fatalf("list after %d: %+v, %v", after, page, err)
		}
		if page.More && page.Next <= after {
			t.Fatalf("list after %d: %+v claims more but does not advance", after, page)
		}
		out, epoch, after = append(out, page.Changes...), page.Epoch, page.Next
		if !page.More {
			return out
		}
	}
}

// check compares, for each watcher, what it applied plus the feed after
// its position with the stored records. A watcher from another epoch has
// not learned that yet before its first resync, so it is skipped then. It
// also checks the publisher's contract: the service published each
// commit once, with the records stored under its sequence, and nothing
// else.
func (m *feedMachine) check(t *rapid.T) {
	all := m.records(t, "", 0)
	for i, w := range m.watchers {
		if w.epoch == "another" {
			continue
		}
		got := append(slices.Clone(w.applied), m.records(t, w.epoch, w.pos)...)
		if !sameRecords(all, got) {
			t.Fatalf("watcher %d at %d differs from the feed (-stored +watcher):\n%s", i, w.pos,
				cmp.Diff(all, got, cmpopts.EquateComparable(domain.WorkspaceID{})))
		}
	}
	var commits []application.Commit
	for _, r := range all {
		if n := len(commits); n > 0 && commits[n-1].Seq == r.Seq {
			commits[n-1].Changes = append(commits[n-1].Changes, r)
			continue
		}
		commits = append(commits, application.Commit{Workspace: m.ws, Seq: r.Seq, Changes: []application.ChangeRecord{r}})
	}
	// The machine runs one command at a time, so the service publishes in
	// the order of the sequence.
	if !slices.EqualFunc(commits, m.pub.published, func(a, b application.Commit) bool {
		return a.Workspace == b.Workspace && a.Seq == b.Seq && sameRecords(a.Changes, b.Changes)
	}) {
		t.Fatalf("the published commits differ from the stored ones (-stored +published):\n%s",
			cmp.Diff(commits, m.pub.published, cmpopts.EquateComparable(domain.WorkspaceID{})))
	}
}

// sameRecords tells whether a and b hold the same records in the same
// order. The machine compares the whole feed after every step, and
// cmp.Diff, which walks it by reflection, took most of the time of this
// package's tests, so it only describes a difference.
func sameRecords(a, b []application.ChangeRecord) bool {
	return slices.EqualFunc(a, b, func(x, y application.ChangeRecord) bool {
		at := x.CommittedAt.Equal(y.CommittedAt)
		x.CommittedAt, y.CommittedAt = time.Time{}, time.Time{}
		return at && x == y
	})
}

// settle hands every waiting commit to the hub and makes every watcher
// apply its notices. Each one then has the last commit: the notices of
// the commits after its position end with that commit's, or with a resync
// through it.
func (m *feedMachine) settle(t *rapid.T) {
	for len(m.pub.waiting) > 0 {
		m.handOne(t)
	}
	all := m.records(t, "", 0)
	head := int64(0)
	if len(all) > 0 {
		head = all[len(all)-1].Seq
	}
	epoch := m.epoch(t)
	for i, w := range m.watchers {
		m.apply(t, w)
		if w.epoch != epoch || w.pos != head {
			t.Fatalf("watcher %d stops at %q/%d, not at the last commit %q/%d", i, w.epoch, w.pos, epoch, head)
		}
	}
	m.check(t)
}

// TestNotificationsAndTheFeedAgree is the property of docs/api-and-mcp.md:
// for any order of commands, replays, subscriptions and reads, and in any
// order in which commits reach the hub, also while a subscription reads
// the feed, a subscriber's notices plus changes.list from the position it
// reached are the stored change records, with no gap and no duplicate
// where its replay ends; once every commit reached the hub, each
// subscriber has the last commit.
func TestNotificationsAndTheFeedAgree(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		m := newFeedMachine(t)
		t.Repeat(map[string]func(*rapid.T){
			"create":    m.create,
			"edit":      m.edit,
			"replay":    m.replay,
			"hand":      m.hand,
			"subscribe": m.subscribe,
			"take":      m.take,
			"":          m.check,
		})
		m.settle(t)
	})
}
