package application

import (
	"context"
	"sync"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// MaxNotifiedChanges is the most change references one notification
// carries (docs/architecture.md §5). A commit that recorded more is
// announced as a resync.
const MaxNotifiedChanges = 1000

// Bounds of a subscription's queue ([HubConfig]). A notice of a commit
// counts once and its references count against DefaultQueueChanges, so a
// queue holds at most about 4,096 references whatever the commits.
const (
	DefaultQueueCommits = 64
	DefaultQueueChanges = 4096
)

// Commit is one durable commit of a workspace: the sequence it took and
// the change records it wrote, in their order.
type Commit struct {
	Workspace domain.WorkspaceID
	Seq       int64
	Changes   []ChangeRecord
}

// Publisher learns of every commit that changed something, once it is
// durable (docs/architecture.md §4, step 6). The command layer calls it
// after the transaction committed, for the commits of commands and for
// those the core makes on its own, such as [Service.ReconcileDeadlines];
// never for a command that failed, left everything unchanged or replayed
// a receipt, and never while it holds the transaction. Publish returns at
// once and cannot fail the command; it may keep c, but must not change it.
type Publisher interface {
	Publish(c Commit)
}

// publish passes the commit of an applied command to the publisher. A
// command that recorded no change took no sequence and publishes nothing.
func (s *Service) publish(c Commit) {
	if s.publisher != nil && len(c.Changes) > 0 {
		s.publisher.Publish(c)
	}
}

// Notice is one notification of a [Subscription]. A notice of a commit
// lists its change records; a resync says that commits up to Seq changed
// more than the stream lists, and the client reads the change feed from
// its own position until it has applied Seq ([Service.ListChanges]).
type Notice struct {
	Workspace domain.WorkspaceID
	Seq       int64
	// Changes are the records of the commit Seq, at most
	// [MaxNotifiedChanges]; nil for a resync.
	Changes []ChangeRecord
	Resync  bool
}

// SubscribeChanges asks for the commits of a workspace after a position,
// as [ListChanges] names one.
type SubscribeChanges struct {
	Workspace domain.WorkspaceID
	// Epoch and After are the position of the last page or notice the
	// client applied. Both zero start at the last commit, with nothing to
	// replay. A position that the feed cannot continue (another epoch, no
	// epoch with After above 0, below the floor or above the last commit)
	// starts with a resync.
	Epoch string
	After int64
	// AfterIndex is the index of a page that ended inside the commit after
	// After. Such a position starts with a resync, because a notice names
	// a whole commit.
	AfterIndex int
}

// HubConfig configures a [Hub].
type HubConfig struct {
	// Store reads the change feed a subscription replays from, and the
	// membership and MCP client that authorize it.
	Store Store
	// QueueCommits and QueueChanges bound the queue of each subscription:
	// the notices it holds and the change references in them. A commit
	// that would exceed either replaces the queue with one resync. Zero
	// means [DefaultQueueCommits] and [DefaultQueueChanges].
	QueueCommits int
	QueueChanges int
}

// Hub fans the commits of each workspace out to the subscriptions of that
// workspace. It is the [Publisher] of a core that pushes changes to its
// clients. Publishing only appends to bounded queues, so a subscriber that
// reads slowly or not at all never delays a command or another
// subscriber; it gets a resync instead of the commits it fell behind on.
type Hub struct {
	store   Store
	commits int
	changes int

	mu   sync.RWMutex
	subs map[domain.WorkspaceID]map[*Subscription]struct{}
}

var _ Publisher = (*Hub)(nil)

// NewHub returns a hub without subscriptions.
func NewHub(cfg HubConfig) *Hub {
	h := &Hub{
		store: cfg.Store, commits: cfg.QueueCommits, changes: cfg.QueueChanges, subs: map[domain.WorkspaceID]map[*Subscription]struct{}{},
	}
	if h.commits <= 0 {
		h.commits = DefaultQueueCommits
	}
	if h.changes <= 0 {
		h.changes = DefaultQueueChanges
	}
	return h
}

// Publish offers c to every subscription of its workspace.
func (h *Hub) Publish(c Commit) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for sub := range h.subs[c.Workspace] {
		sub.offer(c)
	}
}

// Subscribe starts a subscription to the commits of q.Workspace after the
// position of q, for an actor with the read scope in it, under the same
// rules as [Service.ListChanges]. Its first notices replay the commits
// between the position and the last commit, from the change records, or
// are one resync when there are more than one queue holds; every later
// commit follows, so the stream has no gap and no duplicate where the
// replay ends. The caller closes the subscription.
func (h *Hub) Subscribe(ctx context.Context, actor Actor, q SubscribeChanges) (*Subscription, error) {
	if err := checkSubscription(q); err != nil {
		return nil, err
	}
	sub := &Subscription{hub: h, ws: q.Workspace, ready: make(chan struct{}, 1)}
	// Registered before the feed is read, so a commit the read does not
	// see is published to the subscription; one the read sees is dropped
	// as a duplicate when it is published late.
	h.add(sub)
	var (
		feed   Feed
		replay []Commit
		from   int64
	)
	err := h.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		var err error
		if feed, err = tx.ChangeFeed(ctx, q.Workspace); err != nil {
			return err
		}
		from, replay, err = h.replay(ctx, tx, q, feed)
		return err
	})
	if err != nil {
		sub.Close()
		return nil, err
	}
	sub.start(feed, from, replay)
	return sub, nil
}

func checkSubscription(q SubscribeChanges) error {
	if q.Workspace.IsZero() {
		return domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if utf8.RuneCountInString(q.Epoch) > MaxEpochLength {
		return domain.Invalid("epoch", domain.ReasonTooLong, "the epoch must have at most 64 characters")
	}
	if q.After < 0 {
		return domain.Invalid("after_seq", domain.ReasonInvalidValue, "the position must not be negative")
	}
	if q.AfterIndex < 0 {
		return domain.Invalid("after_index", domain.ReasonInvalidValue, "the index must not be negative")
	}
	return nil
}

// replay returns the position a subscription continues from and the
// commits between it and the last commit of feed. A subscription without
// a position continues from the last commit. One whose position the feed
// cannot continue, that lies inside a commit, or that is more commits or
// change records behind than a queue holds, gets no commits and continues
// from its position as if it were valid, so it starts with a resync
// through the last commit ([Subscription.start]). The replay reads at most
// one record more than a queue holds, however many there are.
func (h *Hub) replay(ctx context.Context, tx ReadTx, q SubscribeChanges, feed Feed) (int64, []Commit, error) {
	if q.Epoch == "" && q.After == 0 && q.AfterIndex == 0 {
		return feed.Seq, nil, nil
	}
	if !feed.continues(ListChanges{Epoch: q.Epoch, After: q.After, AfterIndex: q.AfterIndex}) {
		return -1, nil, nil
	}
	if q.AfterIndex > 0 || feed.Seq-q.After > int64(h.commits) {
		return q.After, nil, nil
	}
	records, err := tx.Changes(ctx, q.Workspace, FeedPosition{Seq: q.After}, feed.Seq, h.changes+1)
	if err != nil {
		return 0, nil, err
	}
	if len(records) > h.changes {
		return q.After, nil, nil
	}
	var out []Commit
	for _, r := range records {
		if n := len(out); n > 0 && out[n-1].Seq == r.Seq {
			out[n-1].Changes = append(out[n-1].Changes, r)
			continue
		}
		out = append(out, Commit{Workspace: q.Workspace, Seq: r.Seq, Changes: []ChangeRecord{r}})
	}
	return q.After, out, nil
}

func (h *Hub) add(sub *Subscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	subs := h.subs[sub.ws]
	if subs == nil {
		subs = map[*Subscription]struct{}{}
		h.subs[sub.ws] = subs
	}
	subs[sub] = struct{}{}
}

func (h *Hub) remove(sub *Subscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs[sub.ws], sub)
	if len(h.subs[sub.ws]) == 0 {
		delete(h.subs, sub.ws)
	}
}

// Subscription is the stream of one subscriber's notices ([Hub.Subscribe]).
// The hub appends to its queue; the subscriber waits on [Subscription.Ready]
// and takes the notices. For every commit after the subscription's
// position, the notices in order hold either a notice of that commit or a
// later resync, so a client that applies them in order and reads the feed
// at each resync has every commit exactly once.
type Subscription struct {
	hub   *Hub
	ws    domain.WorkspaceID
	ready chan struct{}

	mu     sync.Mutex
	epoch  string
	head   int64
	live   bool
	closed bool
	// pos is the last sequence the queue covers.
	pos int64
	// held are the commits published while the subscription replays, up
	// to the queue bound; heldPast is the last sequence of those it
	// dropped beyond it.
	held     []Commit
	heldPast int64
	queue    []Notice
	// queued counts the change references in queue.
	queued int
}

// Epoch returns the epoch of the feed the subscription follows. A client
// keeps it with the sequence of the last notice it applied.
func (s *Subscription) Epoch() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch
}

// Head returns the last commit when the subscription started: the
// position it continues from once its replay, if any, is applied.
func (s *Subscription) Head() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.head
}

// Ready receives a value when notices are waiting. One value can stand for
// several notices, and a value can come when [Subscription.Take] has taken
// them already.
func (s *Subscription) Ready() <-chan struct{} { return s.ready }

// Take returns the waiting notices in order and empties the queue.
func (s *Subscription) Take() []Notice {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.queue
	s.queue, s.queued = nil, 0
	return out
}

// Close ends the subscription. It is idempotent.
func (s *Subscription) Close() {
	s.hub.remove(s)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed, s.queue, s.held = true, nil, nil
}

// start queues the replay of the commits after from, a resync through the
// last commit of feed for what the replay does not reach, then the
// commits held while the feed was read, and makes the subscription live.
// A from of -1 stands for a position the feed cannot continue: even a
// feed without commits then starts with a resync, so the client reads the
// feed from its position and learns that it resets.
func (s *Subscription) start(feed Feed, from int64, replay []Commit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.epoch, s.head, s.pos = feed.Epoch, feed.Seq, from
	for _, c := range replay {
		s.deliver(c)
	}
	if s.pos < feed.Seq || from < 0 {
		s.push(Notice{Workspace: s.ws, Seq: feed.Seq, Resync: true})
		s.pos = feed.Seq
	}
	for _, c := range s.held {
		s.deliver(c)
	}
	if s.heldPast > s.pos {
		s.push(Notice{Workspace: s.ws, Seq: s.heldPast, Resync: true})
		s.pos = s.heldPast
	}
	s.held, s.live = nil, true
}

func (s *Subscription) offer(c Commit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.live {
		s.deliver(c)
		return
	}
	if len(s.held) < s.hub.commits {
		s.held = append(s.held, c)
		return
	}
	s.heldPast = max(s.heldPast, c.Seq)
}

// deliver queues the notice of c, unless the queue covers it already or c
// recorded nothing. A commit that does not follow the last one covered,
// because an earlier one was published later or not at all, and a commit
// with more records than a notice carries, are queued as a resync through
// c. The caller holds s.mu.
func (s *Subscription) deliver(c Commit) {
	if len(c.Changes) == 0 || c.Seq <= s.pos {
		// A commit without records is not one of the feed's: a replay or
		// an unchanged command carries the current sequence, and queuing
		// it would drop the real commit of that sequence as a duplicate.
		// The service never publishes one; the hub does not rely on that.
		return
	}
	if c.Seq > s.pos+1 || len(c.Changes) > MaxNotifiedChanges {
		s.push(Notice{Workspace: c.Workspace, Seq: c.Seq, Resync: true})
	} else {
		s.push(Notice{Workspace: c.Workspace, Seq: c.Seq, Changes: c.Changes})
	}
	s.pos = c.Seq
}

// push appends n to the queue. A resync at the end of the queue absorbs
// what follows it, since the client reads the feed through the resync's
// sequence anyway; a notice the queue has no room for replaces the queue
// with one resync. The caller holds s.mu.
func (s *Subscription) push(n Notice) {
	defer s.wake()
	last := len(s.queue) - 1
	if last >= 0 && s.queue[last].Resync {
		s.queue[last].Seq = n.Seq
		return
	}
	if len(s.queue) >= s.hub.commits || s.queued+len(n.Changes) > s.hub.changes {
		s.queue = []Notice{{Workspace: n.Workspace, Seq: n.Seq, Resync: true}}
		s.queued = 0
		return
	}
	s.queue = append(s.queue, n)
	s.queued += len(n.Changes)
}

// wake marks the queue ready for Take, unless it is marked already.
func (s *Subscription) wake() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}
