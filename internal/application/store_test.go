package application_test

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	gocmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// Domain values are comparable but keep their fields unexported, so cmp
// compares them with ==.
var (
	cmpDomain = cmpopts.EquateComparable(domain.Task{}, domain.TaskID{}, domain.WorkspaceID{}, domain.PrincipalID{},
		domain.IdempotencyKey{}, domain.ClientID{}, domain.ClientName{}, domain.ClientTokenHash{}, domain.AuditID{},
		domain.EffectID{}, domain.Group{}, domain.GroupID{}, domain.Organization{}, domain.OrganizationID{},
		domain.ProvenanceEdge{}, domain.FieldOverride{}, domain.SourceOrigin{}, domain.CurrentContext{}, domain.Reminder{},
		domain.ReminderID{}, domain.OccurrenceID{}, domain.EvidenceID{}, domain.ProposalID{}, domain.SourceConnectionID{},
		domain.SourceAccessProfileID{}, domain.CaptureProposal{}, domain.ChannelID{}, domain.ChannelName{}, domain.PairingCodeHash{})
	// A channel holds the organizations of its audience in a slice, so it
	// is compared by its record.
	cmpChannel = gocmp.Comparer(func(a, b domain.Channel) bool { return reflect.DeepEqual(a.Record(), b.Record()) })
	cmpState   = []gocmp.Option{gocmp.AllowUnexported(memState{}), cmpDomain, cmpChannel}
)

// memStore is an in-memory application.Store. Update runs on a copy of the
// state and swaps it in on success, which gives the rollback and
// serializability the port requires. The SQLite adapter has its own contract
// tests; this fake lets the command logic be tested without a database,
// which the architecture rules forbid here anyway.
type memStore struct {
	mu    sync.Mutex
	state memState
	// fail, when set, makes the next transaction return it after fn ran.
	fail error
	// lookup, when set, makes every Task and HasClient call fail with it.
	lookup error
	// runs and commits count the transactions that Update ran, whether
	// they committed or not, and those that committed.
	runs, commits int
	// held, when set, makes Update wait until it is closed ([memStore.hold]).
	held chan struct{}
	// committed, when set, changes the state right after the next
	// transaction commits, as another writer could ([memStore.onCommit]).
	committed func(*memState)
	// gate, when set, makes the next transaction that would commit wait
	// for it to close ([memStore.holdCommit]).
	gate *commitGate
}

// commitGate holds a transaction between the end of its function and its
// commit.
type commitGate struct {
	reached, release chan struct{}
}

type memberKey struct {
	ws domain.WorkspaceID
	p  domain.PrincipalID
}

type memState struct {
	members  map[memberKey]bool
	tasks    map[domain.TaskID]domain.Task
	seq      map[domain.WorkspaceID]int64
	receipts map[application.ReceiptKey]application.Receipt
	clients  map[domain.ClientID]application.Client
	floor    map[domain.WorkspaceID]int64
	changes  []application.ChangeRecord
	audits   []application.AuditRecord
	effects  []application.Effect
	orgs     map[domain.OrganizationID]domain.Organization
	groups   map[domain.GroupID]domain.Group
	routing  memRouting
	// collection holds the records of source collection
	// (sources_store_test.go).
	collection   memCollection
	flowHeads    map[string]application.FlowHead
	flowVersions map[string]application.FlowVersion
	flowBindings map[application.FlowScope]flowBinding
	flowRuns     []application.FlowEvaluation
	// identities are only ever appended; the last decision on a proposal
	// names its candidate, and candidates holds the task of each.
	merges     []application.TaskIdentityDecision
	identities []application.ProposalIdentityDecision
	candidates map[domain.ProposalCandidateID]domain.TaskID
	analyses   map[analysisKey]application.CachedAnalysis
	// priority is what the tasks of a source ask of its cadence.
	priority application.CadenceReason
	// edges and origins are only ever appended; overrides are keyed by
	// task and field.
	edges     []domain.ProvenanceEdge
	overrides map[overrideKey]domain.FieldOverride
	origins   map[domain.SourceOriginID]domain.SourceOrigin
	// contacts, relations and links are the contacts and the task rows of
	// relations_store_test.go.
	contacts  map[domain.ContactID]domain.Contact
	relations map[domain.TaskContactID]domain.TaskContact
	links     map[domain.TaskLinkID]domain.TaskLink
	// purged is the deleted-ID ledger: the revision each purged task
	// had after its purge.
	purged map[domain.TaskID]domain.Revision
	// reminders hold each reminder as last written, and occurrences every
	// occurrence any of them had.
	reminders   map[domain.ReminderID]domain.Reminder
	occurrences map[domain.OccurrenceID]application.StoredOccurrence
	// epoch is the epoch of every workspace's change feed.
	epoch string
	// contexts are the current contexts by workspace and principal.
	contexts map[memberKey]domain.CurrentContext
	// channels are the channels with their states, and refusals the
	// updates each refused, by reason (channels_store_test.go).
	channels map[domain.ChannelID]application.StoredChannel
	refusals map[refusalKey]application.RefusalCount
	// deliveries are the deliveries of alerts through channels.
	deliveries map[application.DeliveryKey]application.ChannelDelivery
}

func newMemStore() *memStore {
	return &memStore{state: memState{
		members:      map[memberKey]bool{},
		tasks:        map[domain.TaskID]domain.Task{},
		seq:          map[domain.WorkspaceID]int64{},
		receipts:     map[application.ReceiptKey]application.Receipt{},
		clients:      map[domain.ClientID]application.Client{},
		floor:        map[domain.WorkspaceID]int64{},
		orgs:         map[domain.OrganizationID]domain.Organization{},
		groups:       map[domain.GroupID]domain.Group{},
		overrides:    map[overrideKey]domain.FieldOverride{},
		origins:      map[domain.SourceOriginID]domain.SourceOrigin{},
		contacts:     map[domain.ContactID]domain.Contact{},
		relations:    map[domain.TaskContactID]domain.TaskContact{},
		links:        map[domain.TaskLinkID]domain.TaskLink{},
		purged:       map[domain.TaskID]domain.Revision{},
		epoch:        "epoch-1",
		contexts:     map[memberKey]domain.CurrentContext{},
		channels:     map[domain.ChannelID]application.StoredChannel{},
		refusals:     map[refusalKey]application.RefusalCount{},
		flowHeads:    map[string]application.FlowHead{},
		flowVersions: map[string]application.FlowVersion{},
		flowBindings: map[application.FlowScope]flowBinding{},
		candidates:   map[domain.ProposalCandidateID]domain.TaskID{},
		analyses:     map[analysisKey]application.CachedAnalysis{},

		deliveries:  map[application.DeliveryKey]application.ChannelDelivery{},
		reminders:   map[domain.ReminderID]domain.Reminder{},
		occurrences: map[domain.OccurrenceID]application.StoredOccurrence{},
	}}
}

// forUpdate copies the maps that a transaction may change. The store
// holds its lock until commit or rollback. The append-only logs can use
// their spare capacity because rollback keeps the old lengths. A writer
// that edits existing records must first clone the log (see RepeatDenial).
func (s memState) forUpdate() memState {
	return memState{
		members:  maps.Clone(s.members),
		tasks:    maps.Clone(s.tasks),
		seq:      maps.Clone(s.seq),
		receipts: maps.Clone(s.receipts),
		clients:  maps.Clone(s.clients),
		floor:    maps.Clone(s.floor),
		changes:  s.changes,
		audits:   s.audits,
		effects:  s.effects,
		orgs:     maps.Clone(s.orgs),
		groups:   maps.Clone(s.groups),
		routing:  s.routing.clone(),

		collection:   s.collection.clone(),
		flowHeads:    maps.Clone(s.flowHeads),
		flowVersions: maps.Clone(s.flowVersions),
		flowBindings: maps.Clone(s.flowBindings),
		flowRuns:     s.flowRuns,
		merges:       slices.Clone(s.merges),
		identities:   s.identities,
		candidates:   maps.Clone(s.candidates),
		analyses:     maps.Clone(s.analyses),
		priority:     s.priority,
		edges:        s.edges,
		overrides:    maps.Clone(s.overrides),
		origins:      maps.Clone(s.origins),
		contacts:     maps.Clone(s.contacts),
		relations:    maps.Clone(s.relations),
		links:        maps.Clone(s.links),
		purged:       maps.Clone(s.purged),
		epoch:        s.epoch,
		contexts:     maps.Clone(s.contexts),
		channels:     maps.Clone(s.channels),
		refusals:     maps.Clone(s.refusals),

		deliveries: maps.Clone(s.deliveries),

		reminders:   maps.Clone(s.reminders),
		occurrences: maps.Clone(s.occurrences),
	}
}

// setEpoch changes the epoch of the change feed, as a restore from a
// backup does.
func (m *memStore) setEpoch(epoch string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.epoch = epoch
}

// setFeed sets the floor and the sequence of a workspace's change feed, as
// a store that kept no records for the commits up to the floor has them.
func (m *memStore) setFeed(ws domain.WorkspaceID, floor, seq int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.floor[ws], m.state.seq[ws] = floor, seq
}

// commit stores a commit of n derived task records, as a change of a
// group's organization makes for the tasks that inherit it. It publishes
// nothing.
func (m *memStore) commit(ws domain.WorkspaceID, n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.seq[ws]++
	seq := m.state.seq[ws]
	for i := range n {
		m.state.changes = append(m.state.changes, application.ChangeRecord{
			Workspace: ws, Seq: seq, Ordinal: i, Kind: application.KindTask,
			ID: "task-" + strconv.FormatInt(seq, 10) + "-" + strconv.Itoa(i), Revision: 1, Op: application.ChangeDerived,
		})
	}
}

func (m *memStore) addMember(ws domain.WorkspaceID, p domain.PrincipalID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.members[memberKey{ws, p}] = true
	if _, ok := m.state.seq[ws]; !ok {
		m.state.seq[ws] = 0
	}
}

func (m *memStore) put(t domain.Task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.tasks[t.ID()] = t
}

func (m *memStore) prune() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.state.receipts {
		r := m.state.receipts[k]
		r.Result = nil
		m.state.receipts[k] = r
	}
}

// setResults replaces the stored result of every receipt with the one
// change returns for it, as an edit behind the application's back would.
func (m *memStore) setResults(change func(result []byte) []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.state.receipts {
		r := m.state.receipts[k]
		r.Result = change(r.Result)
		m.state.receipts[k] = r
	}
}

func (m *memStore) snapshot() memState {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Snapshots outlive the lock and can be edited by a test.
	s := m.state.forUpdate()
	s.changes = slices.Clone(s.changes)
	s.audits = slices.Clone(s.audits)
	s.effects = slices.Clone(s.effects)
	s.flowRuns = slices.Clone(s.flowRuns)
	s.identities = slices.Clone(s.identities)
	s.edges = slices.Clone(s.edges)
	return s
}

func (m *memStore) Update(ctx context.Context, fn func(ctx context.Context, tx application.Tx) error) error {
	// A transaction does not begin under a context that has ended, as
	// with database/sql.
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	held := m.held
	m.mu.Unlock()
	if held != nil {
		<-held
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs++
	next := m.state.forUpdate()
	if err := fn(ctx, &memTx{s: &next, lookup: m.lookup}); err != nil {
		return err
	}
	if m.fail != nil {
		err := m.fail
		m.fail = nil
		return err
	}
	if g := m.gate; g != nil {
		// Every other transaction waits too, since this one holds the
		// store, as SQLite's single writer does.
		m.gate = nil
		close(g.reached)
		<-g.release
	}
	m.state = next
	m.commits++
	if f := m.committed; f != nil {
		m.committed = nil
		f(&m.state)
	}
	return nil
}

// onCommit makes f change the state right after the next transaction
// commits, before any other runs.
func (m *memStore) onCommit(f func(*memState)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.committed = f
}

// revoke revokes the client id in s, as [application.Service.RevokeClient]
// does.
func revoke(s *memState, id domain.ClientID) {
	c := s.clients[id]
	c.State = application.ClientRevoked
	s.clients[id] = c
}

// hold makes every Update wait, as a slow writer does, until the returned
// release is called.
func (m *memStore) hold() (release func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := make(chan struct{})
	m.held = held
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.held = nil
		close(held)
	}
}

// holdCommit makes the next transaction that would commit wait after its
// function returned and before its changes become visible. The channel it
// returns is closed when the transaction waits; release lets it commit.
func (m *memStore) holdCommit() (reached <-chan struct{}, release func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g := &commitGate{reached: make(chan struct{}), release: make(chan struct{})}
	m.gate = g
	return g.reached, sync.OnceFunc(func() { close(g.release) })
}

// transactions returns the number of transactions that Update ran and
// the number of those that committed.
func (m *memStore) transactions() (runs, commits int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runs, m.commits
}

func (m *memStore) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// The lock already pins one consistent view. Expose only ReadTx,
	// so even a type assertion cannot turn a read into an update.
	view := struct{ application.ReadTx }{&memTx{s: &m.state, lookup: m.lookup}}
	if err := fn(ctx, view); err != nil {
		return err
	}
	if m.fail != nil {
		err := m.fail
		m.fail = nil
		return err
	}
	return nil
}

type memTx struct {
	s      *memState
	lookup error
}

func (tx *memTx) IsMember(_ context.Context, ws domain.WorkspaceID, p domain.PrincipalID) (bool, error) {
	return tx.s.members[memberKey{ws, p}], nil
}

func (tx *memTx) Workspaces(_ context.Context, p domain.PrincipalID) ([]domain.WorkspaceID, error) {
	var out []domain.WorkspaceID
	for k := range tx.s.members {
		if k.p == p {
			out = append(out, k.ws)
		}
	}
	slices.SortFunc(out, func(a, b domain.WorkspaceID) int { return cmp.Compare(a.String(), b.String()) })
	return out, nil
}

func (tx *memTx) Task(_ context.Context, ws domain.WorkspaceID, id domain.TaskID) (domain.Task, error) {
	if tx.lookup != nil {
		return domain.Task{}, tx.lookup
	}
	t, ok := tx.s.tasks[id]
	if !ok || t.WorkspaceID() != ws {
		return domain.Task{}, application.ErrNotFound
	}
	return t, nil
}

func cursorCompare(at time.Time, id domain.TaskID, c application.Cursor) int {
	return cmp.Or(at.Compare(c.At()), cmp.Compare(id.String(), c.TaskID().String()))
}

func (tx *memTx) visibleTask(t domain.Task, ws domain.WorkspaceID, filter application.TaskFilter) bool {
	return t.WorkspaceID() == ws && t.Visibility() == filter.Visibility && tx.canonical(t.ID()) == t.ID()
}

func (tx *memTx) Tasks(
	ctx context.Context, ws domain.WorkspaceID, filter application.TaskFilter, after application.Cursor, limit int,
) ([]domain.Task, error) {
	var out []domain.Task
	for id := range tx.s.tasks {
		t := tx.s.tasks[id]
		if !tx.visibleTask(t, ws, filter) {
			continue
		}
		if len(filter.Statuses) > 0 && !slices.Contains(filter.Statuses, t.Status()) || !inFilter(filter, t) {
			continue
		}
		if !tx.matchesSnoozeFilter(ctx, t, filter) {
			continue
		}
		manual := filter.Order == application.OrderManual
		if !after.IsZero() && manual &&
			cmp.Or(cmp.Compare(t.SortKey(), after.Key()), cmp.Compare(t.ID().String(), after.TaskID().String())) <= 0 {
			continue
		}
		if !after.IsZero() && !manual && cursorCompare(t.Record().CreatedAt, t.ID(), after) <= 0 {
			continue
		}
		out = append(out, t)
	}
	slices.SortFunc(out, taskCompare(filter.Order))
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (tx *memTx) matchesSnoozeFilter(ctx context.Context, t domain.Task, filter application.TaskFilter) bool {
	if filter.SnoozedBy.IsZero() {
		return true
	}
	reminders, err := tx.Reminders(ctx, t.WorkspaceID(), t.ID(), filter.SnoozedBy)
	return err == nil && !(application.TaskEntity{Task: t, Reminders: reminders}).SnoozedUntil(filter.SnoozedAt).IsZero()
}

// taskCompare returns the comparison of the tasks of a list in order; the
// zero order is the order of creation.
func taskCompare(order application.ListOrder) func(a, b domain.Task) int {
	switch order {
	case application.OrderManual:
		return orderCompare
	case application.OrderNext:
		return nextCompare
	case application.OrderCreated:
	}
	return func(a, b domain.Task) int {
		return cursorCompare(a.Record().CreatedAt, a.ID(), application.ListTasks{}.CursorAfter(b))
	}
}

func (tx *memTx) DateDeadlineTasks(
	_ context.Context, ws domain.WorkspaceID, after domain.TaskID, limit int,
) ([]domain.Task, error) {
	var out []domain.Task
	for id := range tx.s.tasks {
		t := tx.s.tasks[id]
		if t.WorkspaceID() == ws && t.Deadline().Kind() == domain.DeadlineDate && id.String() > after.String() {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b domain.Task) int { return cmp.Compare(a.ID().String(), b.ID().String()) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (tx *memTx) Receipt(_ context.Context, key application.ReceiptKey) (application.Receipt, bool, error) {
	r, ok := tx.s.receipts[key]
	r.Affected = slices.Clone(r.Affected)
	r.Result = slices.Clone(r.Result)
	return r, ok, nil
}

func (tx *memTx) CommitSeq(_ context.Context, ws domain.WorkspaceID) (int64, error) {
	return tx.s.seq[ws], nil
}

func (tx *memTx) ChangeFeed(_ context.Context, ws domain.WorkspaceID) (application.Feed, error) {
	return application.Feed{Epoch: tx.s.epoch, Floor: tx.s.floor[ws], Seq: tx.s.seq[ws]}, nil
}

func (tx *memTx) Changes(
	_ context.Context, ws domain.WorkspaceID, after application.FeedPosition, through int64, limit int,
) ([]application.ChangeRecord, error) {
	var out []application.ChangeRecord
	for _, r := range tx.s.changes {
		if len(out) == limit {
			break
		}
		skipped := r.Seq == after.Seq+1 && r.Ordinal < after.Index
		if r.Workspace == ws && r.Seq > after.Seq && r.Seq <= through && !skipped {
			out = append(out, r)
		}
	}
	return out, nil
}

func (tx *memTx) RecordChanges(_ context.Context, records []application.ChangeRecord) error {
	tx.s.changes = append(tx.s.changes, records...)
	return nil
}

func (tx *memTx) InsertAudit(_ context.Context, r application.AuditRecord) error {
	if slices.ContainsFunc(tx.s.audits, func(a application.AuditRecord) bool { return a.ID == r.ID }) {
		return application.ErrDuplicate
	}
	r.RepeatCount, r.LastSeenAt = 1, r.CreatedAt
	tx.s.audits = append(tx.s.audits, r)
	return nil
}

// RepeatDenial changes the record in place, so it replaces the slice
// first: a cloned state shares the old one.
func (tx *memTx) RepeatDenial(_ context.Context, r application.AuditRecord, since time.Time) (domain.AuditID, bool, error) {
	latest := -1
	for i := range tx.s.audits {
		a := &tx.s.audits[i]
		if sameDenial(a, &r) && !a.LastSeenAt.Before(since) && (latest < 0 || a.LastSeenAt.After(tx.s.audits[latest].LastSeenAt)) {
			latest = i
		}
	}
	if latest < 0 {
		return domain.AuditID{}, false, nil
	}
	tx.s.audits = slices.Clone(tx.s.audits)
	a := &tx.s.audits[latest]
	a.RepeatCount++
	if r.CreatedAt.After(a.LastSeenAt) {
		a.LastSeenAt = r.CreatedAt
	}
	return a.ID, true, nil
}

// CountDenials changes the record in place, as RepeatDenial does.
func (tx *memTx) CountDenials(_ context.Context, id domain.AuditID, n int, last time.Time) error {
	i := slices.IndexFunc(tx.s.audits, func(a application.AuditRecord) bool {
		return a.ID == id && a.Outcome == application.OutcomeDenied
	})
	if i < 0 {
		return application.ErrNotFound
	}
	tx.s.audits = slices.Clone(tx.s.audits)
	a := &tx.s.audits[i]
	a.RepeatCount += n
	if last.After(a.LastSeenAt) {
		a.LastSeenAt = last
	}
	return nil
}

// sameDenial reports whether a is a denial with the client, command
// type, reason, build ID and target of r.
func sameDenial(a, r *application.AuditRecord) bool {
	return a.Outcome == application.OutcomeDenied && a.Client == r.Client && a.CommandType == r.CommandType &&
		a.Reason == r.Reason && a.BuildID == r.BuildID &&
		slices.EqualFunc(a.Affected, r.Affected, func(x, y application.AuditEntry) bool {
			return x.Kind == y.Kind && x.ID == y.ID && x.Before == y.Before && x.After == y.After && slices.Equal(x.Fields, y.Fields)
		})
}

func (tx *memTx) DenialRecords(_ context.Context, client domain.ClientID, since time.Time) (int, error) {
	n := 0
	for i := range tx.s.audits {
		if a := &tx.s.audits[i]; a.Outcome == application.OutcomeDenied && a.Client == client && !a.CreatedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

func (tx *memTx) EnqueueEffect(_ context.Context, e application.Effect) (bool, error) {
	if err := e.Validate(); err != nil {
		return false, err
	}
	if slices.ContainsFunc(tx.s.effects, func(q application.Effect) bool { return q.ID == e.ID }) {
		return false, errors.New("the effect ID is in use")
	}
	if slices.ContainsFunc(tx.s.effects, func(q application.Effect) bool { return q.Workspace == e.Workspace && q.DedupeKey == e.DedupeKey }) {
		return false, nil
	}
	tx.s.effects = append(tx.s.effects, e)
	return true, nil
}

func (tx *memTx) InsertTask(_ context.Context, t domain.Task) error {
	if _, ok := tx.s.purged[t.ID()]; ok {
		return application.ErrPurged
	}
	if _, ok := tx.s.tasks[t.ID()]; ok {
		return application.ErrDuplicate
	}
	tx.s.tasks[t.ID()] = t
	return nil
}

func (tx *memTx) UpdateTask(_ context.Context, t domain.Task, expected domain.Revision) error {
	cur, ok := tx.s.tasks[t.ID()]
	if !ok || cur.Revision() != expected {
		return application.ErrRevisionConflict
	}
	// A command that changed nothing writes nothing; the real store would
	// accept the write, so the fake refuses it to make the waste visible.
	if t == cur {
		return errors.New("memstore: an unchanged task is written")
	}
	tx.s.tasks[t.ID()] = t
	return nil
}

func (tx *memTx) BumpCommitSeq(_ context.Context, ws domain.WorkspaceID) (int64, error) {
	tx.s.seq[ws]++
	return tx.s.seq[ws], nil
}

func (tx *memTx) SaveReceipt(_ context.Context, r application.Receipt) error {
	if _, ok := tx.s.receipts[r.Key]; ok {
		return application.ErrDuplicate
	}
	r.Affected = slices.Clone(r.Affected)
	r.Result = slices.Clone(r.Result)
	tx.s.receipts[r.Key] = r
	return nil
}

func (tx *memTx) Client(_ context.Context, id domain.ClientID) (application.Client, error) {
	c, ok := tx.s.clients[id]
	if !ok {
		return application.Client{}, application.ErrNotFound
	}
	return c, nil
}

func (tx *memTx) ActiveClient(_ context.Context, name domain.ClientName) (application.Client, bool, error) {
	for id := range tx.s.clients {
		if c := tx.s.clients[id]; c.Name == name && c.State == application.ClientActive {
			return c, true, nil
		}
	}
	return application.Client{}, false, nil
}

func (tx *memTx) HasClient(_ context.Context, p domain.PrincipalID, name domain.ClientName) (bool, error) {
	if tx.lookup != nil {
		return false, tx.lookup
	}
	for id := range tx.s.clients {
		if c := tx.s.clients[id]; c.Principal == p && c.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func (tx *memTx) Clients(_ context.Context, p domain.PrincipalID) ([]application.Client, error) {
	var out []application.Client
	for id := range tx.s.clients {
		if c := tx.s.clients[id]; c.Principal == p && c.State == application.ClientActive {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b application.Client) int { return cmp.Compare(a.Name.String(), b.Name.String()) })
	return out, nil
}

func (tx *memTx) InsertClient(ctx context.Context, c application.Client) error {
	if _, ok := tx.s.clients[c.ID]; ok {
		return application.ErrDuplicate
	}
	_, found, err := tx.ActiveClient(ctx, c.Name)
	if err != nil {
		return err
	}
	if found && c.State == application.ClientActive {
		return application.ErrDuplicate
	}
	tx.s.clients[c.ID] = c
	return nil
}

func (tx *memTx) UpdateClient(_ context.Context, c application.Client) error {
	if _, ok := tx.s.clients[c.ID]; !ok {
		return application.ErrNotFound
	}
	tx.s.clients[c.ID] = c
	return nil
}

// stepClock returns a synthetic time that moves forward by one millisecond
// on every call while it is not held, and fires its timers once the time
// reaches theirs.
type stepClock struct {
	mu     sync.Mutex
	now    time.Time
	held   bool
	timers []*stepTimer
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.held {
		c.now = c.now.Add(time.Millisecond)
	}
	c.fire()
	return c.now
}

// hold stops the steps of Now, or lets them go on; advance still moves
// the clock.
func (c *stepClock) hold(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held = on
}

// advance moves the clock on by d.
func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.fire()
}

func (c *stepClock) NewTimer(d time.Duration) clock.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &stepTimer{c: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	c.fire()
	return t
}

// fire sends the time on every timer that is due. The caller holds c.mu.
func (c *stepClock) fire() {
	c.timers = slices.DeleteFunc(c.timers, func(t *stepTimer) bool {
		if t.at.After(c.now) {
			return false
		}
		t.ch <- c.now
		return true
	})
}

type stepTimer struct {
	c  *stepClock
	at time.Time
	ch chan time.Time
}

func (t *stepTimer) C() <-chan time.Time { return t.ch }

func (t *stepTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	n := len(t.c.timers)
	t.c.timers = slices.DeleteFunc(t.c.timers, func(x *stepTimer) bool { return x == t })
	return len(t.c.timers) < n
}
