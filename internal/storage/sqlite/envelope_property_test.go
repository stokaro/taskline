package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// faulty is the real store with two faults to inject into the next write
// transaction, after the command's own writes: queue an effect, and then
// fail.
type faulty struct {
	*sqlite.Store
	effect *application.Effect
	fail   error
}

func (s *faulty) Update(ctx context.Context, fn func(ctx context.Context, tx application.Tx) error) error {
	return s.Store.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		if err := fn(ctx, tx); err != nil {
			return err
		}
		if s.effect != nil {
			queued, err := tx.EnqueueEffect(ctx, *s.effect)
			if err != nil {
				return err
			}
			if !queued {
				return errors.New("the effect with a new dedupe key was not queued")
			}
		}
		return s.fail
	})
}

// rows counts what a command can write.
type rows struct {
	tasks, receipts, changes, audits, effects int
	seq                                       int64
}

func countRows(ctx context.Context, t *rapid.T, db *sql.DB) rows {
	var r rows
	err := db.QueryRowContext(ctx,
		`SELECT (SELECT count(*) FROM tasks), (SELECT count(*) FROM command_receipts), (SELECT count(*) FROM change_records),
		        (SELECT count(*) FROM audit_records), (SELECT count(*) FROM effect_outbox), (SELECT change_seq FROM workspaces)`).
		Scan(&r.tasks, &r.receipts, &r.changes, &r.audits, &r.effects, &r.seq)
	if err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	return r
}

// sentCommand is a command the machine sent and what it returned.
type sentCommand struct {
	create *application.CreateTask
	change *application.TransitionTask
	result application.MutationResult
}

// envelopeMachine runs random commands against one real store. The store
// is shared by the checks, so each check works on the tasks it creates and
// compares counts with the ones it started from.
type envelopeMachine struct {
	f     *fixture
	store *faulty
	svc   *application.Service
	db    *sql.DB
	owner application.Actor
	ws    domain.WorkspaceID
	tasks []domain.Task
	sent  []sentCommand
	start int64
	// epoch is the epoch of the store's change feed.
	epoch string
}

func (m *envelopeMachine) run(ctx context.Context, cmd sentCommand) (application.MutationResult, error) {
	if cmd.create != nil {
		return m.svc.CreateTask(ctx, m.owner, *cmd.create)
	}
	return m.svc.TransitionTask(ctx, m.owner, *cmd.change)
}

// written is what an accepted command adds besides its receipt, its audit
// record and, when applied, its change records.
type written struct {
	tasks, effects int
}

// accepted checks the rows of an accepted command, whose affected entities
// had the revisions prior before it. The change feed lists each affected
// entity whose revision changed (and the derived invalidations, which no
// task command has): with at least one, the command is applied and takes
// the next sequence; with none, it is unchanged and records nothing. Both
// write one receipt and one audit record.
func (m *envelopeMachine) accepted(ctx context.Context, t *rapid.T, before rows, res application.MutationResult,
	key domain.IdempotencyKey, more written, prior []domain.Revision,
) {
	if len(prior) != len(res.Affected) {
		t.Fatalf("%s affected %v, the machine expected %d entities", res.CommandType, res.Affected, len(prior))
	}
	var expected []application.Affected
	for i, rev := range prior {
		if a := res.Affected[i]; a.Revision != rev {
			expected = append(expected, a)
		}
	}
	outcome := map[bool]application.Outcome{true: application.OutcomeApplied, false: application.OutcomeUnchanged}[len(expected) > 0]
	if res.Outcome != outcome {
		t.Fatalf("%s changed %v and is %s, want %s", res.CommandType, expected, res.Outcome, outcome)
	}
	after := countRows(ctx, t, m.db)
	want := before
	want.receipts++
	want.audits++
	want.tasks += more.tasks
	want.effects += more.effects
	if len(expected) > 0 {
		want.seq++
		want.changes += len(expected)
	}
	if after != want || res.CommitSeq != want.seq {
		t.Fatalf("%s %s: rows %+v at seq %d, want %+v", res.CommandType, res.Outcome, after, res.CommitSeq, want)
	}
	var audit string
	err := m.db.QueryRowContext(ctx, `SELECT command_type || ' ' || outcome || ' ' || seq FROM audit_records
		WHERE idempotency_key = ?`, key.String()).Scan(&audit)
	if err != nil || audit != fmt.Sprintf("%s %s %d", res.CommandType, res.Outcome, res.CommitSeq) {
		t.Fatalf("the audit record of %s is %q (%v)", res.CommandType, audit, err)
	}
	if res.Outcome != application.OutcomeApplied {
		return
	}
	var recorded []application.Affected
	for _, r := range m.changes(ctx, t, res.CommitSeq-1, res.CommitSeq) {
		if r.Op != application.ChangeChanged {
			t.Fatalf("a task command recorded a %s change", r.Op)
		}
		recorded = append(recorded, application.Affected{Kind: r.Kind, ID: r.ID, Revision: r.Revision})
	}
	if !slices.Equal(recorded, expected) {
		t.Fatalf("commit %d recorded %v, changed %v", res.CommitSeq, recorded, expected)
	}
}

func (m *envelopeMachine) changes(ctx context.Context, t *rapid.T, after, through int64) []application.ChangeRecord {
	var out []application.ChangeRecord
	err := m.store.View(ctx, func(ctx context.Context, tx application.ReadTx) (err error) {
		out, err = tx.Changes(ctx, m.ws, application.FeedPosition{Seq: after}, through, math.MaxInt)
		return err
	})
	if err != nil {
		t.Fatalf("read the changes: %v", err)
	}
	return out
}

// unchangedRows checks that a command wrote nothing.
func (m *envelopeMachine) unchangedRows(ctx context.Context, t *rapid.T, before rows, what string) {
	if after := countRows(ctx, t, m.db); after != before {
		t.Fatalf("%s wrote rows: %+v, before %+v", what, after, before)
	}
}

func (m *envelopeMachine) create(ctx context.Context, t *rapid.T) {
	cmd := application.CreateTask{
		Workspace: m.ws, Key: m.f.key(), ID: m.f.taskID(), Title: "Task " + rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "title"),
	}
	before := countRows(ctx, t, m.db)
	res, err := m.svc.CreateTask(ctx, m.owner, cmd)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if res.Outcome != application.OutcomeApplied {
		t.Fatalf("create is %s", res.Outcome)
	}
	m.accepted(ctx, t, before, res, cmd.Key, written{tasks: 1}, []domain.Revision{0})
	m.tasks = append(m.tasks, res.Task())
	m.sent = append(m.sent, sentCommand{create: &cmd, result: res})
}

// transition changes a task at the revision it has plus lag: a lag of
// zero is the current revision, any other a stale one.
func (m *envelopeMachine) transition(ctx context.Context, t *rapid.T, lag domain.Revision) {
	if len(m.tasks) == 0 {
		m.create(ctx, t)
		return
	}
	i := rapid.IntRange(0, len(m.tasks)-1).Draw(t, "task")
	tr := domain.Transition{Action: rapid.SampledFrom(domain.Actions()).Draw(t, "action")}
	if tr.Action == domain.ActionSetStatus {
		tr.Status = rapid.SampledFrom(domain.ActiveStatuses()).Draw(t, "status")
	}
	cmd := application.TransitionTask{
		Workspace: m.ws, Key: m.f.key(), ID: m.tasks[i].ID(), ExpectedRevision: m.tasks[i].Revision() + lag, Transition: tr,
	}
	// The domain decides whether the transition changes the task; the
	// envelope must follow it.
	_, changed, refused := m.tasks[i].Apply(tr, m.f.clock.Now(), m.owner.Principal)
	if lag != 0 {
		refused = application.ErrRevisionConflict
	}
	before := countRows(ctx, t, m.db)
	res, err := m.svc.TransitionTask(ctx, m.owner, cmd)
	if (err == nil) != (refused == nil) || lag != 0 && !errors.Is(err, application.ErrRevisionConflict) {
		t.Fatalf("%s at lag %d got %v, want %v", tr.Action, lag, err, refused)
	}
	if err != nil {
		m.unchangedRows(ctx, t, before, "a refused "+string(tr.Action))
		return
	}
	if changed != (res.Task().Revision() != m.tasks[i].Revision()) {
		t.Fatalf("%s left revision %d of %d, the domain says changed=%t", tr.Action, res.Task().Revision(), m.tasks[i].Revision(), changed)
	}
	m.accepted(ctx, t, before, res, cmd.Key, written{}, []domain.Revision{m.tasks[i].Revision()})
	m.tasks[i] = res.Task()
	m.sent = append(m.sent, sentCommand{change: &cmd, result: res})
}

func (m *envelopeMachine) replay(ctx context.Context, t *rapid.T) {
	if len(m.sent) == 0 {
		m.create(ctx, t)
		return
	}
	cmd := rapid.SampledFrom(m.sent).Draw(t, "sent")
	before := countRows(ctx, t, m.db)
	res, err := m.run(ctx, cmd)
	if err != nil || !res.Replayed || res.Outcome != cmd.result.Outcome || res.CommitSeq != cmd.result.CommitSeq ||
		res.Task() != cmd.result.Task() {
		t.Fatalf("the replay of %s returned %+v (%v), want %+v", cmd.result.CommandType, res, err, cmd.result)
	}
	m.unchangedRows(ctx, t, before, "a replay")
}

// effect creates a task whose transaction also queues an effect and then
// fails with failure, or commits when failure is nil.
func (m *envelopeMachine) effect(ctx context.Context, t *rapid.T, failure error) {
	key := m.f.key()
	e := m.f.effect(m.store.Store, key.String())
	m.store.effect, m.store.fail = &e, failure
	defer func() { m.store.effect, m.store.fail = nil, nil }()
	cmd := application.CreateTask{Workspace: m.ws, Key: key, ID: m.f.taskID(), Title: "With an effect"}
	before := countRows(ctx, t, m.db)
	res, err := m.svc.CreateTask(ctx, m.owner, cmd)
	if !errors.Is(err, failure) {
		t.Fatalf("the command with an effect returned %v, want %v", err, failure)
	}
	if err != nil {
		m.unchangedRows(ctx, t, before, "a rolled back command")
		return
	}
	m.accepted(ctx, t, before, res, key, written{tasks: 1, effects: 1}, []domain.Revision{0})
	m.tasks = append(m.tasks, res.Task())
	m.sent = append(m.sent, sentCommand{create: &cmd, result: res})
}

// pages reads the feed from where the check started, a page of random
// size at a time, and checks that the pages hold every record of every
// commit once, in order.
func (m *envelopeMachine) pages(ctx context.Context, t *rapid.T) {
	end := countRows(ctx, t, m.db).seq
	got := m.readFeed(ctx, t, end)
	want := m.changes(ctx, t, m.start, end)
	if len(got) != len(want) {
		t.Fatalf("the pages hold %d records, the store %d", len(got), len(want))
	}
	next := m.start + 1
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("record %d is %+v, want %+v", i, got[i], want[i])
		}
		if got[i].Seq == next {
			next++
		}
	}
	if next != end+1 {
		t.Fatalf("the commits up to %d have records, the sequence is %d", next-1, end)
	}
	m.fences(ctx, t, end)
}

// fences checks that the feed at sequence end resets every position it
// cannot continue from and starts a reader without an epoch at 0.
func (m *envelopeMachine) fences(ctx context.Context, t *rapid.T, end int64) {
	resets := []application.ListChanges{
		{Workspace: m.ws, Epoch: m.epoch, After: end + 1},
		{Workspace: m.ws, Epoch: m.epoch + "0", After: end},
	}
	// Position 0 without an epoch is the start of the feed; any later
	// position needs its epoch.
	if end > 0 {
		resets = append(resets, application.ListChanges{Workspace: m.ws, After: end})
	}
	for _, q := range resets {
		page, err := m.svc.ListChanges(ctx, m.owner, q)
		if err != nil || len(page.Changes) != 0 || page.Next != end || page.More || !page.Reset || page.Epoch != m.epoch {
			t.Fatalf("the position %d of epoch %q got %+v (%v)", q.After, q.Epoch, page, err)
		}
	}
	page, err := m.svc.ListChanges(ctx, m.owner, application.ListChanges{Workspace: m.ws, Limit: 1})
	if err != nil || page.Reset || page.Epoch != m.epoch || page.Next != min(end, 1) || page.More != (end > 1) {
		t.Fatalf("the start of the feed got %+v (%v), the sequence is %d", page, err, end)
	}
}

// readFeed pages through the feed from the start of the check until it
// says there is no more, which must be at end.
func (m *envelopeMachine) readFeed(ctx context.Context, t *rapid.T, end int64) []application.ChangeRecord {
	var got []application.ChangeRecord
	for after := m.start; ; {
		page, err := m.svc.ListChanges(ctx, m.owner, application.ListChanges{
			Workspace: m.ws, Epoch: m.epoch, After: after, Limit: rapid.IntRange(1, 4).Draw(t, "limit"),
		})
		if err != nil || page.Reset || page.Epoch != m.epoch || page.Next <= after && page.More {
			t.Fatalf("the page after %d is %+v (%v)", after, page, err)
		}
		got = append(got, page.Changes...)
		after = page.Next
		if page.More {
			continue
		}
		if after != end {
			t.Fatalf("the feed ended at %d, the sequence is %d", after, end)
		}
		return got
	}
}

// TestEnvelopeProperties runs random task commands, replays, refusals and
// injected failures against the real store and checks the commit envelope
// after each: a command whose affected set has an entity at a new revision
// is applied and takes the next sequence with one change record per such
// entity and one audit record; one that changed no revision is unchanged
// and writes its receipt and audit record and nothing else; a replay, a
// refusal or a failure after the writes leaves every table as it was; an
// effect commits with the change it belongs to; and the feed pages through
// every commit without a gap or a duplicate.
func TestEnvelopeProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	store := &faulty{Store: s}
	m := &envelopeMachine{
		f: f, store: store, db: f.raw(),
		svc:   application.New(application.Config{Store: store, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage}),
		owner: application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		ws:    s.Info().Workspace,
	}
	first, err := m.svc.ListChanges(bounded(t), m.owner, application.ListChanges{Workspace: m.ws, Limit: 1})
	c.Assert(err, qt.IsNil)
	m.epoch = first.Epoch
	injected := errors.New("injected after the writes")
	checkStore(t, func(ctx context.Context, rt *rapid.T) {
		m.tasks, m.sent, m.start = nil, nil, countRows(ctx, rt, m.db).seq
		for range rapid.IntRange(1, 12).Draw(rt, "commands") {
			switch rapid.IntRange(0, 5).Draw(rt, "command") {
			case 0:
				m.create(ctx, rt)
			case 1:
				m.transition(ctx, rt, 0)
			case 2:
				m.transition(ctx, rt, 1)
			case 3:
				m.replay(ctx, rt)
			case 4:
				m.effect(ctx, rt, nil)
			default:
				m.effect(ctx, rt, injected)
			}
		}
		m.pages(ctx, rt)
	})
}
