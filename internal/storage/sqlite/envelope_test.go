package sqlite_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func (f *fixture) auditID() domain.AuditID {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.AuditIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

func (f *fixture) effect(s *sqlite.Store, dedupe string) application.Effect {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.EffectIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return application.Effect{
		ID: id, Workspace: s.Info().Workspace, Kind: "notify.task_due", DedupeKey: dedupe,
		Payload: []byte(`{"task_id":"x"}`), CreatedAt: f.clock.Now(),
	}
}

// record bumps the change sequence and records changes under it, as a
// commit does.
func record(c *qt.C, s *sqlite.Store, changes ...application.ChangeRecord) int64 {
	c.Helper()
	var seq int64
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) (err error) {
		if seq, err = tx.BumpCommitSeq(ctx, s.Info().Workspace); err != nil {
			return err
		}
		for i := range changes {
			changes[i].Seq, changes[i].Ordinal = seq, i
		}
		return tx.RecordChanges(ctx, changes)
	}), qt.IsNil)
	return seq
}

func TestChangeRecordsRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	at := time.Date(2026, 11, 26, 9, 0, 0, 123456000, time.UTC)
	a, b := f.taskID().String(), f.taskID().String()

	first := []application.ChangeRecord{
		{Workspace: ws, Kind: "task", ID: a, Revision: 1, Op: application.ChangeChanged, CommittedAt: at},
		{Workspace: ws, Kind: "task", ID: b, Revision: 7, Op: application.ChangeDerived, CommittedAt: at},
	}
	second := []application.ChangeRecord{{Workspace: ws, Kind: "task", ID: a, Revision: 2, Op: application.ChangeChanged, CommittedAt: at}}
	c.Assert(record(c, s, first...), qt.Equals, int64(1))
	c.Assert(record(c, s, second...), qt.Equals, int64(2))

	changes := func(after, through int64, limit int) []application.ChangeRecord {
		return view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.ChangeRecord, error) {
			return tx.Changes(ctx, ws, application.FeedPosition{Seq: after}, through, limit)
		})
	}
	all := append(slices.Clone(first), second...)
	c.Assert(changes(0, 2, 3), qt.CmpEquals(cmpDomain), all)
	c.Assert(changes(0, 1, 3), qt.CmpEquals(cmpDomain), first, qt.Commentf("through is inclusive"))
	c.Assert(changes(1, 2, 3), qt.CmpEquals(cmpDomain), second, qt.Commentf("after is exclusive"))
	c.Assert(changes(2, 2, 3), qt.HasLen, 0)
	c.Assert(changes(0, 2, 2), qt.CmpEquals(cmpDomain), first, qt.Commentf("the limit keeps the first records"))
	c.Assert(changes(0, 2, 1), qt.CmpEquals(cmpDomain), first[:1], qt.Commentf("the limit can end inside a commit"))
	c.Assert(changes(0, 2, 0), qt.HasLen, 0)
	feed := view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Feed, error) {
		return tx.ChangeFeed(ctx, ws)
	})
	c.Assert(feed.Epoch, qt.Matches, `[0-9a-f]{32}`)
	c.Assert(feed, qt.Equals, application.Feed{Epoch: feed.Epoch, Floor: 0, Seq: 2})
}

func TestChangeRecordsThisBuildCannotReadAreCorrupt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, column, value, msg string
	}{
		{"kind of a later build", "entity_kind", "attachment", `read a change record: unknown entity kind "attachment"`},
		{"unreadable time", "committed_at", "yesterday", "parse a stored time: .*"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			record(c, s, application.ChangeRecord{
				Workspace: s.Info().Workspace, Kind: "task", ID: f.taskID().String(), Revision: 1, Op: application.ChangeChanged,
				CommittedAt: f.clock.Now(),
			})
			_, err := f.raw().ExecContext(bounded(t), `UPDATE change_records SET `+tc.column+` = ?`, tc.value)
			c.Assert(err, qt.IsNil)

			err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
				_, err = tx.Changes(ctx, s.Info().Workspace, application.FeedPosition{}, 1, 1)
				return err
			})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

func TestChangeRecordsKeepTheirConstraints(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	valid := application.ChangeRecord{
		Workspace: ws, Seq: 1, Kind: "task", ID: f.taskID().String(), Revision: 1, Op: application.ChangeChanged,
		CommittedAt: f.clock.Now(),
	}
	for _, tc := range []struct {
		name   string
		change func(*application.ChangeRecord)
	}{
		{"empty kind", func(r *application.ChangeRecord) { r.Kind = "" }},
		{"kind with a capital", func(r *application.ChangeRecord) { r.Kind = "Task" }},
		{"kind with a dot", func(r *application.ChangeRecord) { r.Kind = "task.note" }},
		{"kind too long", func(r *application.ChangeRecord) { r.Kind = strings.Repeat("k", 65) }},
		{"malformed ID", func(r *application.ChangeRecord) { r.ID = "x" }},
		{"revision zero", func(r *application.ChangeRecord) { r.Revision = 0 }},
		{"unknown operation", func(r *application.ChangeRecord) { r.Op = "moved" }},
		{"sequence zero", func(r *application.ChangeRecord) { r.Seq = 0 }},
	} {
		r := valid
		tc.change(&r)
		err := write(c, s, func(ctx context.Context, tx application.Tx) error {
			return tx.RecordChanges(ctx, []application.ChangeRecord{r})
		})
		c.Assert(err, qt.ErrorMatches, `(?s)record the change of .*CHECK constraint failed.*`, qt.Commentf("%s", tc.name))
	}
	err := write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.RecordChanges(ctx, []application.ChangeRecord{valid, valid})
	})
	c.Assert(err, qt.ErrorMatches, `(?s)record the change of .*UNIQUE constraint failed.*`, qt.Commentf("one record per ordinal"))
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM change_records`), qt.DeepEquals, []int{0})
}

func TestAuditRecordsAreStored(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	client := f.newClient(s, "codex-personal", 1)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, client) }), qt.IsNil)
	at := time.Date(2026, 11, 26, 9, 0, 0, 1000, time.UTC)
	task, key := f.taskID().String(), f.key()

	records := []application.AuditRecord{
		{
			ID: f.auditID(), Workspace: s.Info().Workspace, CommitSeq: 3, CommandType: "tasks.complete", Outcome: application.OutcomeApplied,
			Actor: s.Info().Owner, ClientKind: application.ClientMCP, Client: client.ID, ClientName: "codex-personal", Key: key,
			Affected:  []application.AuditEntry{{Kind: "task", ID: task, Before: 1, After: 2, Fields: []string{"status", "completed_at"}}},
			RequestID: "0123456789ab-7", Version: "v0.3.0", BuildID: "sha256:synthetic-build", CreatedAt: at,
		},
		{
			ID: f.auditID(), CommandType: "clients.rotate", Outcome: application.OutcomeUnchanged, Reason: application.ReasonUnchanged,
			Actor: s.Info().Owner, ClientKind: application.ClientLocal,
			Affected: []application.AuditEntry{{Kind: "mcp_client", ID: client.ID.String()}}, CreatedAt: at,
		},
	}
	for _, r := range records {
		c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertAudit(ctx, r) }), qt.IsNil)
	}
	rows := column[string](c, f.raw(), `SELECT json_array(id, ifnull(workspace_id, '-'), ifnull(seq, -1), command_type, outcome,
	       ifnull(reason, '-'), actor_id, client_kind, ifnull(client_id, '-'), ifnull(client_name, '-'), ifnull(idempotency_key, '-'),
	       json(affected), ifnull(request_id, '-'), ifnull(app_version, '-'), ifnull(build_id, '-'), created_at, repeat_count,
	       last_seen_at)
	  FROM audit_records ORDER BY command_type DESC`)
	c.Assert(rows, qt.DeepEquals, []string{
		`["` + records[0].ID.String() + `","` + s.Info().Workspace.String() + `",3,"tasks.complete","applied","-","` +
			s.Info().Owner.String() + `","mcp_client","` + client.ID.String() + `","codex-personal","` + key.String() + `",` +
			`[{"kind":"task","id":"` + task + `","before":1,"after":2,"fields":["status","completed_at"]}],` +
			`"0123456789ab-7","v0.3.0","sha256:synthetic-build","2026-11-26T09:00:00.000001Z",1,"2026-11-26T09:00:00.000001Z"]`,
		`["` + records[1].ID.String() + `","-",-1,"clients.rotate","unchanged","unchanged","` + s.Info().Owner.String() +
			`","local","-","-","-",[{"kind":"mcp_client","id":"` + client.ID.String() + `"}],"-","-","-",` +
			`"2026-11-26T09:00:00.000001Z",1,"2026-11-26T09:00:00.000001Z"]`,
	})

	dup := records[1]
	err := write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertAudit(ctx, dup) })
	c.Assert(err, qt.ErrorMatches, `(?s)insert the audit record of clients.rotate: .*UNIQUE constraint failed.*`)
	denial := application.AuditRecord{
		Workspace: s.Info().Workspace, CommitSeq: 3, CommandType: "tasks.delete", Outcome: application.OutcomeDenied,
		Reason: application.ReasonOwnerOnly, Actor: s.Info().Owner, ClientKind: application.ClientMCP, Client: client.ID,
		ClientName: "codex-personal", Affected: []application.AuditEntry{{Kind: "task", ID: task}}, CreatedAt: at,
	}
	for _, tc := range []struct {
		name   string
		change func(*application.AuditRecord)
	}{
		{"an MCP client is always named", func(r *application.AuditRecord) { *r = records[0]; r.ClientName = "" }},
		{"a reason of free text", func(r *application.AuditRecord) { r.Reason = "the client lacks write" }},
		{"a denial without a reason", func(r *application.AuditRecord) { r.Reason = "" }},
		{"a denial of the local CLI", func(r *application.AuditRecord) {
			r.ClientKind, r.Client, r.ClientName = application.ClientLocal, domain.ClientID{}, ""
		}},
		{"a denial outside a workspace", func(r *application.AuditRecord) { r.Workspace = domain.WorkspaceID{} }},
		{"a denial with a key", func(r *application.AuditRecord) { r.Key = key }},
		{"a denial with revisions", func(r *application.AuditRecord) { r.Affected = records[0].Affected }},
		{"a denial with two targets", func(r *application.AuditRecord) {
			r.Affected = append(slices.Clone(r.Affected), application.AuditEntry{Kind: "task", ID: f.taskID().String()})
		}},
		{"a target without an ID", func(r *application.AuditRecord) { r.Affected = []application.AuditEntry{{Kind: "task"}} }},
		{"a target of no kind", func(r *application.AuditRecord) { r.Affected = []application.AuditEntry{{ID: task}} }},
		{"a target of a kind in capitals", func(r *application.AuditRecord) {
			r.Affected = []application.AuditEntry{{Kind: "Task", ID: task}}
		}},
		{"a target ID too long", func(r *application.AuditRecord) {
			r.Affected = []application.AuditEntry{{Kind: "mcp_client_name", ID: strings.Repeat("n", 65)}}
		}},
		{"a request ID too long", func(r *application.AuditRecord) { r.RequestID = strings.Repeat("r", 101) }},
	} {
		r := denial
		tc.change(&r)
		r.ID = f.auditID()
		err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertAudit(ctx, r) })
		c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`, qt.Commentf("%s", tc.name))
	}
	denial.ID = f.auditID()
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertAudit(ctx, denial) }), qt.IsNil)
	untargeted := denial
	untargeted.ID, untargeted.CommandType, untargeted.Affected = f.auditID(), "clients.list", nil
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertAudit(ctx, untargeted) }), qt.IsNil)
	c.Assert(column[string](c, f.raw(), `SELECT json_array(command_type, ifnull(workspace_id, '-'), ifnull(seq, -1), json(affected))
	  FROM audit_records WHERE outcome = 'denied' ORDER BY command_type`), qt.DeepEquals, []string{
		`["clients.list","` + s.Info().Workspace.String() + `",-1,[]]`,
		`["tasks.delete","` + s.Info().Workspace.String() + `",-1,[{"kind":"task","id":"` + task + `"}]]`,
	}, qt.Commentf("a denial keeps its workspace and target and never a sequence, since nothing committed"))
	_, err = f.raw().ExecContext(bounded(t), `UPDATE audit_records SET seq = 3 WHERE outcome = 'denied'`)
	c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`, qt.Commentf("a denial takes no sequence"))
	_, err = f.raw().ExecContext(bounded(t),
		`UPDATE audit_records SET affected = json_array(json_object('kind', 'task', 'id', 7)) WHERE outcome = 'denied'`)
	c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`, qt.Commentf("a target ID is text"))
	_, err = f.raw().ExecContext(bounded(t), `UPDATE audit_records SET repeat_count = 2 WHERE outcome <> 'denied'`)
	c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`, qt.Commentf("only a denial repeats"))
	_, err = f.raw().ExecContext(bounded(t), `UPDATE audit_records SET last_seen_at = '2026-11-26T09:01:00.000000Z' WHERE outcome <> 'denied'`)
	c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`, qt.Commentf("only a denial is seen again"))
}

// TestRepeatedDenialsCoalesce records denials of an MCP client the way the
// command layer does, inserting one that repeats no run, and checks that
// one repeating the latest denial of the same client, command type,
// reason, build and target since the given time counts in that record,
// and that any other is a record of its own.
func TestRepeatedDenialsCoalesce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	agent, other := f.newClient(s, "codex-personal", 1), f.newClient(s, "claude-personal", 2)
	for _, cl := range []application.Client{agent, other} {
		c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, cl) }), qt.IsNil)
	}
	t0 := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	window := time.Minute
	record := func(client application.Client, command string, reason application.AuditReason, at time.Time, request, buildID string,
		target ...application.AuditEntry,
	) {
		c.Helper()
		r := application.AuditRecord{
			ID: f.auditID(), Workspace: s.Info().Workspace, CommandType: command, Outcome: application.OutcomeDenied,
			Reason: reason, Actor: s.Info().Owner, ClientKind: application.ClientMCP, Client: client.ID,
			ClientName: client.Name.String(), RequestID: request, BuildID: buildID, Affected: target, CreatedAt: at,
		}
		c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
			_, repeated, err := tx.RepeatDenial(ctx, r, at.Add(-window))
			if err != nil || repeated {
				return err
			}
			return tx.InsertAudit(ctx, r)
		}), qt.IsNil)
	}
	deny := func(client application.Client, command string, reason application.AuditReason, at time.Time, request string,
		target ...application.AuditEntry,
	) {
		c.Helper()
		record(client, command, reason, at, request, build, target...)
	}
	deny(agent, "tasks.create", application.ReasonMissingScope, t0, "b-1")
	deny(agent, "tasks.create", application.ReasonMissingScope, t0.Add(30*time.Second), "b-2")
	deny(agent, "tasks.create", application.ReasonMissingScope, t0.Add(90*time.Second), "b-3")
	deny(agent, "tasks.create", application.ReasonMissingScope, t0.Add(151*time.Second), "b-4")
	first, second := application.AuditEntry{Kind: "task", ID: "task-1"}, application.AuditEntry{Kind: "task", ID: "task-2"}
	deny(agent, "tasks.archive", application.ReasonOwnerOnly, t0.Add(152*time.Second), "b-5", first)
	deny(agent, "tasks.archive", application.ReasonOwnerOnly, t0.Add(152*time.Second+500*time.Millisecond), "b-5a", second)
	deny(agent, "tasks.archive", application.ReasonOwnerOnly, t0.Add(152*time.Second+700*time.Millisecond), "b-5b", first)
	deny(agent, "tasks.create", application.ReasonOwnerOnly, t0.Add(153*time.Second), "b-6")
	deny(other, "tasks.create", application.ReasonMissingScope, t0.Add(154*time.Second), "b-7")

	c.Assert(column[string](c, f.raw(), `SELECT client_name || ' ' || command_type || ' ' || reason || ' ' || request_id || ' ' ||
	       repeat_count || ' ' || created_at || ' ' || last_seen_at || ' ' || ifnull(affected ->> '$[0].id', '-')
	  FROM audit_records ORDER BY created_at`), qt.DeepEquals, []string{
		"codex-personal tasks.create missing_scope b-1 3 2026-11-26T09:00:00.000000Z 2026-11-26T09:01:30.000000Z -",
		"codex-personal tasks.create missing_scope b-4 1 2026-11-26T09:02:31.000000Z 2026-11-26T09:02:31.000000Z -",
		"codex-personal tasks.archive owner_only b-5 2 2026-11-26T09:02:32.000000Z 2026-11-26T09:02:32.700000Z task-1",
		"codex-personal tasks.archive owner_only b-5a 1 2026-11-26T09:02:32.500000Z 2026-11-26T09:02:32.500000Z task-2",
		"codex-personal tasks.create owner_only b-6 1 2026-11-26T09:02:33.000000Z 2026-11-26T09:02:33.000000Z -",
		"claude-personal tasks.create missing_scope b-7 1 2026-11-26T09:02:34.000000Z 2026-11-26T09:02:34.000000Z -",
	}, qt.Commentf("a denial within a minute of the last one of its target joins its run; one of another target, "+
		"or a minute and a second later, starts a new one"))

	// A denial exactly a minute after the last one still joins it. After
	// the clock steps back, so that two runs were last seen in the window,
	// a denial joins the latest of them and leaves its last-seen time,
	// which is later than the denial. Another build, after a handoff,
	// starts a run of its own; so does a build without an ID, whose runs
	// repeat as any other.
	deny(agent, "tasks.create", application.ReasonMissingScope, t0.Add(211*time.Second), "b-8")
	deny(agent, "tasks.create", application.ReasonMissingScope, t0.Add(120*time.Second), "b-8a")
	record(agent, "tasks.create", application.ReasonMissingScope, t0.Add(212*time.Second), "b-8b", "sha256:next-build")
	record(agent, "tasks.create", application.ReasonMissingScope, t0.Add(213*time.Second), "b-8c", "")
	record(agent, "tasks.create", application.ReasonMissingScope, t0.Add(214*time.Second), "b-8d", "")
	c.Assert(column[string](c, f.raw(), `SELECT request_id || ' ' || repeat_count || ' ' || last_seen_at || ' ' || ifnull(build_id, '-')
	  FROM audit_records WHERE client_name = 'codex-personal' AND command_type = 'tasks.create' AND reason = 'missing_scope'
	  ORDER BY created_at`),
		qt.DeepEquals, []string{
			"b-1 3 2026-11-26T09:01:30.000000Z " + build,
			"b-4 3 2026-11-26T09:03:31.000000Z " + build,
			"b-8b 1 2026-11-26T09:03:32.000000Z sha256:next-build",
			"b-8c 2 2026-11-26T09:03:34.000000Z -",
		})

	// A denial that cannot be counted fails with its command and leaves
	// the records as they were.
	before := column[string](c, f.raw(), `SELECT request_id || ' ' || repeat_count FROM audit_records ORDER BY created_at`)
	err := write(c, s, func(ctx context.Context, tx application.Tx) error {
		gone, cancel := context.WithCancel(ctx)
		cancel()
		_, _, err := tx.RepeatDenial(gone, application.AuditRecord{
			ID: f.auditID(), Workspace: s.Info().Workspace, CommandType: "tasks.create", Outcome: application.OutcomeDenied,
			Reason: application.ReasonMissingScope, Actor: s.Info().Owner, ClientKind: application.ClientMCP, Client: agent.ID,
			ClientName: agent.Name.String(), RequestID: "b-9", CreatedAt: t0.Add(215 * time.Second),
		}, t0)
		return err
	})
	c.Assert(err, qt.ErrorMatches, "count a repeated denial of tasks.create: context canceled")
	c.Assert(column[string](c, f.raw(), `SELECT request_id || ' ' || repeat_count FROM audit_records ORDER BY created_at`),
		qt.DeepEquals, before)
}

func TestEnqueueEffect(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	enqueue := func(e application.Effect) (queued bool, err error) {
		err = write(c, s, func(ctx context.Context, tx application.Tx) (err error) {
			queued, err = tx.EnqueueEffect(ctx, e)
			return err
		})
		return queued, err
	}
	effects := func() int { return column[int](c, f.raw(), `SELECT count(*) FROM effect_outbox`)[0] }

	now := f.effect(s, "now")
	later := f.effect(s, "later")
	later.NotBefore = later.CreatedAt.Add(time.Hour)
	for _, e := range []application.Effect{now, later} {
		queued, err := enqueue(e)
		c.Assert(err, qt.IsNil)
		c.Assert(queued, qt.IsTrue, qt.Commentf("%s", e.DedupeKey))
	}
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000Z") }
	row := func(e application.Effect, notBefore time.Time) string {
		return `["` + e.ID.String() + `","` + s.Info().Workspace.String() + `","notify.task_due","` + e.DedupeKey +
			`",{"task_id":"x"},"pending",0,"` + stamp(notBefore) + `","-","-","-","` + stamp(e.CreatedAt) + `","` + stamp(e.CreatedAt) + `"]`
	}
	rows := `SELECT json_array(id, workspace_id, kind, dedupe_key, json(payload), state, attempts,
	       not_before, ifnull(lease_owner, '-'), ifnull(lease_until, '-'), ifnull(last_error, '-'), created_at, updated_at)
	  FROM effect_outbox ORDER BY created_at`
	stored := []string{row(now, now.CreatedAt), row(later, later.NotBefore)}
	c.Assert(column[string](c, f.raw(), rows), qt.DeepEquals, stored,
		qt.Commentf("a pending effect without a time to wait for runs at once"))

	again := f.effect(s, "now")
	again.Payload = []byte(`{"task_id":"y"}`)
	queued, err := enqueue(again)
	c.Assert(err, qt.IsNil, qt.Commentf("an effect the workspace has queued is not an error"))
	c.Assert(queued, qt.IsFalse)
	c.Assert(column[string](c, f.raw(), rows), qt.DeepEquals, stored, qt.Commentf("and the queued one stays as it was"))

	taken := f.effect(s, "taken")
	taken.ID = now.ID
	queued, err = enqueue(taken)
	c.Assert(err, qt.ErrorMatches, `(?s)queue effect notify.task_due: .*UNIQUE constraint failed: effect_outbox.id.*`)
	c.Assert(err, qt.Not(qt.ErrorIs), application.ErrDuplicate, qt.Commentf("an effect ID in use is a fault, not a repeat"))
	c.Assert(queued, qt.IsFalse)

	invalid := f.effect(s, "invalid")
	invalid.Kind = "Notify"
	_, err = enqueue(invalid)
	c.Assert(err, qt.ErrorMatches, `invalid effect: the kind "Notify" .*`)
	stranger := f.effect(s, "elsewhere")
	stranger.Workspace = mustWorkspace(c, "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b")
	_, err = enqueue(stranger)
	c.Assert(err, qt.ErrorMatches, `(?s)queue effect notify.task_due: .*FOREIGN KEY constraint failed.*`)
	c.Assert(err, qt.Not(qt.ErrorIs), application.ErrDuplicate)
	c.Assert(effects(), qt.Equals, 2)
}

func mustWorkspace(c *qt.C, s string) domain.WorkspaceID {
	c.Helper()
	ws, err := domain.ParseWorkspaceID(s)
	c.Assert(err, qt.IsNil)
	return ws
}

// listChanges returns the epoch of the feed of ws and a function that
// reads one page of the feed from a position in that epoch.
func listChanges(c *qt.C, svc *application.Service, actor application.Actor,
	ws domain.WorkspaceID,
) (string, func(after int64) application.ChangePage) {
	c.Helper()
	first, err := svc.ListChanges(bounded(c), actor, application.ListChanges{Workspace: ws, Limit: 1})
	c.Assert(err, qt.IsNil)
	c.Assert(first.Epoch, qt.Matches, `[0-9a-f]{32}`)
	return first.Epoch, func(after int64) application.ChangePage {
		c.Helper()
		page, err := svc.ListChanges(bounded(c), actor, application.ListChanges{Workspace: ws, Epoch: first.Epoch, After: after})
		c.Assert(err, qt.IsNil)
		return page
	}
}

// TestTheFeedFloorResetsOldPositions sets the floor of a store that kept
// records for some commits only and pages its feed.
func TestTheFeedFloorResetsOldPositions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	for range 3 {
		f.insert(s, f.newTask(s, "Before the feed"))
	}
	f.exec(`UPDATE workspaces SET change_seq = 3, change_feed_floor = 3`)
	created, err := svc.CreateTask(bounded(t), owner, application.CreateTask{
		Workspace: s.Info().Workspace, Key: f.key(), Title: "In the feed",
	})
	c.Assert(err, qt.IsNil)
	c.Assert(created.CommitSeq, qt.Equals, int64(4))

	epoch, list := listChanges(c, svc, owner, s.Info().Workspace)
	for _, after := range []int64{0, 2, 5} {
		c.Assert(list(after), qt.DeepEquals, application.ChangePage{Epoch: epoch, Next: 4, Reset: true}, qt.Commentf("after %d", after))
	}
	page := list(3)
	c.Assert(page.Reset, qt.IsFalse)
	c.Assert(page.Changes, qt.HasLen, 1)
	c.Assert([]any{page.Changes[0].Seq, page.Changes[0].ID, page.Next}, qt.DeepEquals, []any{int64(4), created.Task().ID().String(), int64(4)})

	_, err = f.raw().ExecContext(bounded(t), `UPDATE workspaces SET change_feed_floor = 5`)
	c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`, qt.Commentf("the floor is at most the sequence"))
}

// TestUpgradeFromSchema3 upgrades a store at schema 3 that holds tasks and
// the receipts of the commands that made them. The feed starts at the
// store's sequence, so a client at an older position resets; the old
// commands still replay and write nothing; and the next command is the
// first the feed and the audit trail record.
func TestUpgradeFromSchema3(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:3]
	v3, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v3.Info()
	c.Assert(v3.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 3)

	// This build writes the tables of 0004 with every command, so the
	// commands run on an upgraded copy and their rows go back into the
	// store at schema 3.
	staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staging.sqlite"), clock: f.clock, ids: f.ids}
	c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `VACUUM INTO ?`, staging.path)
	c.Assert(err, qt.IsNil)
	copied := staging.open()
	svc := staging.service(copied)
	owner := application.Actor{Principal: info.Owner}
	var sent []application.CreateTask
	var results []application.MutationResult
	for _, title := range []string{"One", "Two", "Three"} {
		cmd := application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: f.taskID(), Title: title}
		res, createErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(createErr, qt.IsNil)
		sent, results = append(sent, cmd), append(results, res)
	}
	c.Assert(copied.Close(), qt.IsNil)
	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	unstage(c, conn, staging.path, "tasks", "command_receipts")
	c.Assert(conn.Close(), qt.IsNil)

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	c.Assert(upgraded.Info().Backup, qt.Matches, `.*/backups/pre-migration-3-to-`+strconv.Itoa(newest(c))+`-.*\.sqlite`)
	c.Assert(column[string](c, f.raw(), `SELECT change_seq || '/' || change_feed_floor FROM workspaces`), qt.DeepEquals, []string{"3/3"})
	svc = f.service(upgraded)

	epoch, list := listChanges(c, svc, owner, info.Workspace)
	c.Assert(list(0), qt.DeepEquals, application.ChangePage{Epoch: epoch, Next: 3, Reset: true},
		qt.Commentf("the feed has no records of the commits before the upgrade"))
	c.Assert(list(3), qt.DeepEquals, application.ChangePage{Epoch: epoch, Next: 3})

	for i, cmd := range sent {
		again, replayErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(replayErr, qt.IsNil)
		c.Assert(again.Replayed, qt.IsTrue)
		// A result stored before schema 8 has no sort key.
		c.Assert(again.Task(), qt.CmpEquals(cmpDomain), withKey(c, results[i].Task(), ""),
			qt.Commentf("command %d replays its schema 3 result", i))
	}
	c.Assert(column[int](c, f.raw(), `SELECT (SELECT count(*) FROM change_records) + (SELECT count(*) FROM audit_records)`),
		qt.DeepEquals, []int{0}, qt.Commentf("a replay records nothing"))

	next, err := svc.CreateTask(bounded(t), owner, application.CreateTask{Workspace: info.Workspace, Key: f.key(), Title: "Four"})
	c.Assert(err, qt.IsNil)
	c.Assert(next.CommitSeq, qt.Equals, int64(4))
	page := list(3)
	c.Assert(page.Changes, qt.HasLen, 1)
	c.Assert([]any{page.Changes[0].Seq, page.Changes[0].ID, page.Next, page.Reset}, qt.DeepEquals,
		[]any{int64(4), next.Task().ID().String(), int64(4), false})
	c.Assert(column[string](c, f.raw(), `SELECT command_type || ' ' || seq FROM audit_records`), qt.DeepEquals, []string{"tasks.create 4"})
}

// memTokens keeps token files in memory, for the client commands.
type memTokens struct {
	mu    sync.Mutex
	files map[string]string
}

func (m *memTokens) Stage(name domain.ClientName, token domain.ClientToken) (application.StagedToken, error) {
	return staged{m: m, name: name.String(), token: token.Reveal()}, nil
}

func (m *memTokens) Remove(name domain.ClientName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, name.String())
	return nil
}

func (*memTokens) Path(name domain.ClientName) string { return "/clients/" + name.String() + ".token" }

type staged struct {
	m           *memTokens
	name, token string
}

func (s staged) Publish() error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.files[s.name] = s.token
	return nil
}

func (staged) Discard() error { return nil }

// denialEnv is a command layer over the real store, with an MCP client
// that the policy refuses archive, delete and every client command.
type denialEnv struct {
	f      *fixture
	store  *sqlite.Store
	svc    *application.Service
	owner  application.Actor
	agent  application.Actor
	client domain.ClientID
	ws     domain.WorkspaceID
}

// newDenialEnv returns a denialEnv whose service is closed. A closed
// service writes each denial before its reply, so the tests read what the
// store keeps of every single denial.
func newDenialEnv(c *qt.C) *denialEnv {
	c.Helper()
	e := newBurstEnv(c)
	e.svc.Close()
	return e
}

// newBurstEnv returns a denialEnv whose service counts the bursts of
// denials in memory. The fixture's timers never fire, so a burst ends
// when the service closes.
func newBurstEnv(c *qt.C) *denialEnv {
	c.Helper()
	f := newFixture(c)
	s := f.open()
	tokens := &memTokens{files: map[string]string{}}
	svc := application.New(application.Config{
		Store: s, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage, Tokens: tokens,
		Random: bytes.NewReader(bytes.Repeat([]byte("denial-entropy-"), 64)), Version: "v0.0.0-test", BuildID: build,
	})
	c.Cleanup(svc.Close)
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	registered, err := svc.RegisterClient(bounded(c), owner, application.RegisterClient{Name: "codex-personal"})
	c.Assert(err, qt.IsNil)
	agent, _, err := svc.AuthenticateClient(bounded(c), "codex-personal", tokens.files["codex-personal"])
	c.Assert(err, qt.IsNil)
	return &denialEnv{
		f: f, store: s, svc: svc, owner: owner, agent: agent, client: registered.Client.ID, ws: s.Info().Workspace,
	}
}

func (e *denialEnv) create(c *qt.C, title string) domain.Task {
	c.Helper()
	res, err := e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), Title: title})
	c.Assert(err, qt.IsNil)
	return res.Task()
}

// remove has the agent try tasks.delete on the task as request.
func (e *denialEnv) remove(ctx context.Context, c *qt.C, id domain.TaskID, request string) {
	c.Helper()
	_, err := e.svc.TransitionTask(application.WithRequestID(ctx, request), e.agent, application.TransitionTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: 1,
		Transition: domain.Transition{Action: domain.ActionDelete},
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("request %s", request))
}

// rotate has the agent try clients.rotate on the name as request.
func (e *denialEnv) rotate(ctx context.Context, c *qt.C, name, request string) {
	c.Helper()
	_, err := e.svc.RotateClient(application.WithRequestID(ctx, request), e.agent, name)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("request %s", request))
}

// TestADeniedDeleteRecordsItsTarget has an MCP client try tasks.delete
// and clients.rotate on the real store, and checks that the denial's
// audit record names the workspace the client is bound to and the target
// when it exists, with no sequence and no key, while the tasks, the
// sequence, the receipts and the change records stay as they were. A
// deleted task and a revoked client's name exist; a task ID or a name
// that the store does not have is not recorded. A second try on the same
// task counts in its record. A denial whose request was canceled before
// it is recorded all the same.
func TestADeniedDeleteRecordsItsTarget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDenialEnv(c)
	tasks := []domain.Task{e.create(c, "Keep"), e.create(c, "Keep too"), e.create(c, "Deleted")}
	_, err := e.svc.TransitionTask(bounded(t), e.owner, application.TransitionTask{
		Workspace: e.ws, Key: e.f.key(), ID: tasks[2].ID(), ExpectedRevision: 1,
		Transition: domain.Transition{Action: domain.ActionDelete},
	})
	c.Assert(err, qt.IsNil)
	for _, name := range []string{"claude-personal", "old-client"} {
		_, err = e.svc.RegisterClient(bounded(t), e.owner, application.RegisterClient{Name: name})
		c.Assert(err, qt.IsNil)
	}
	_, err = e.svc.RevokeClient(bounded(t), e.owner, "old-client")
	c.Assert(err, qt.IsNil)
	const state = `SELECT json_array((SELECT change_seq FROM workspaces), (SELECT count(*) FROM command_receipts),
	       (SELECT count(*) FROM change_records),
	       (SELECT group_concat(revision || ' ' || status || ' ' || ifnull(deleted_at, '-'), ', ') FROM tasks))`
	before := column[string](c, e.f.raw(), state)
	start := column[int](c, e.f.raw(), `SELECT count(*) FROM audit_records`)[0]

	e.remove(bounded(t), c, tasks[0].ID(), "b-1")
	e.remove(bounded(t), c, tasks[0].ID(), "b-2")
	e.remove(bounded(t), c, tasks[1].ID(), "b-3")
	e.remove(bounded(t), c, tasks[2].ID(), "b-3a")
	e.remove(bounded(t), c, e.f.taskID(), "b-3b")
	e.rotate(bounded(t), c, "claude-personal", "b-4")
	e.rotate(bounded(t), c, "old-client", "b-4a")
	e.rotate(bounded(t), c, "never-registered", "b-4b")
	canceled, cancel := context.WithCancel(bounded(t))
	cancel()
	e.rotate(canceled, c, "codex-personal", "b-5")

	row := func(command, target, request string, repeats int) string {
		return `["` + e.ws.String() + `",-1,"` + command + `","denied","owner_only","mcp_client","` + e.client.String() +
			`","codex-personal","-",` + target + `,"` + request + `",` + strconv.Itoa(repeats) + `]`
	}
	taskTarget := func(task domain.Task) string { return `[{"kind":"task","id":"` + task.ID().String() + `"}]` }
	nameTarget := func(name string) string { return `[{"kind":"mcp_client_name","id":"` + name + `"}]` }
	c.Assert(column[string](c, e.f.raw(), `SELECT json_array(ifnull(workspace_id, '-'), ifnull(seq, -1), command_type, outcome, reason,
	       client_kind, client_id, client_name, ifnull(idempotency_key, '-'), json(affected), request_id, repeat_count)
	  FROM audit_records WHERE outcome = 'denied' ORDER BY created_at`), qt.DeepEquals, []string{
		row("tasks.delete", taskTarget(tasks[0]), "b-1", 2),
		row("tasks.delete", taskTarget(tasks[1]), "b-3", 1),
		row("tasks.delete", taskTarget(tasks[2]), "b-3a", 1),
		row("tasks.delete", `[]`, "b-3b", 1),
		row("clients.rotate", nameTarget("claude-personal"), "b-4", 1),
		row("clients.rotate", nameTarget("old-client"), "b-4a", 1),
		row("clients.rotate", `[]`, "b-4b", 1),
		row("clients.rotate", nameTarget("codex-personal"), "b-5", 1),
	})
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM audit_records`)[0], qt.Equals, start+8)
	c.Assert(column[string](c, e.f.raw(), state), qt.DeepEquals, before,
		qt.Commentf("a denial deletes nothing, takes no sequence and stores no receipt or change"))
}

// TestABurstOfDenialsCountsByTarget has an MCP client try tasks.delete
// on the real store four times on one task and twice on another, in a
// row, and clients.rotate once, and checks that once the service closes,
// the record of the first delete counts the tries on its task and was
// last seen at the last of them, the tries on the other task count in a
// record without a target that the first of them started, and the other
// command has a record of its own.
func TestABurstOfDenialsCountsByTarget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newBurstEnv(c)
	task := e.create(c, "Keep")
	other := e.create(c, "Other")

	for i := range 4 {
		e.remove(bounded(t), c, task.ID(), "b-"+strconv.Itoa(i))
	}
	for i := range 2 {
		e.remove(bounded(t), c, other.ID(), "b-"+strconv.Itoa(i+4))
	}
	e.rotate(bounded(t), c, "codex-personal", "r-1")
	e.svc.Close()
	c.Assert(column[string](c, e.f.raw(), `SELECT command_type || ' ' || request_id || ' ' || repeat_count || ' ' ||
	       ifnull(affected ->> '$[0].id', '-') || ' ' || (last_seen_at > created_at)
	  FROM audit_records WHERE outcome = 'denied' ORDER BY command_type, created_at`), qt.DeepEquals, []string{
		"clients.rotate r-1 1 codex-personal 0",
		"tasks.delete b-0 4 " + task.ID().String() + " 1",
		"tasks.delete b-4 2 - 1",
	})
}

// TestDenialCountsAddToTheirRecord checks the store's side of a burst:
// RepeatDenial returns the ID of the record it counted in, and
// CountDenials adds a burst's count to that record and keeps the latest
// time it was seen, which an earlier time does not move back. Neither
// finds a record that is not a denial, or none.
func TestDenialCountsAddToTheirRecord(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDenialEnv(c)
	task := e.create(c, "Keep")
	e.remove(bounded(t), c, task.ID(), "b-1")
	const denied = `SELECT id || ' ' || repeat_count || ' ' || last_seen_at FROM audit_records WHERE outcome = 'denied'`
	row := column[string](c, e.f.raw(), denied)
	c.Assert(row, qt.HasLen, 1)
	id, err := domain.ParseAuditID(strings.Fields(row[0])[0])
	c.Assert(err, qt.IsNil)
	accepted, err := domain.ParseAuditID(column[string](c, e.f.raw(),
		`SELECT id FROM audit_records WHERE outcome = 'applied' ORDER BY created_at LIMIT 1`)[0])
	c.Assert(err, qt.IsNil)
	rec := application.AuditRecord{
		Client: e.client, CommandType: "tasks.delete", Reason: application.ReasonOwnerOnly, BuildID: build,
		Affected: []application.AuditEntry{{Kind: application.KindTask, ID: task.ID().String()}},
	}
	now := e.f.clock.Now()
	rec.CreatedAt = now
	later := now.Add(time.Hour)
	want := []string{id.String() + " 7 " + later.UTC().Format("2006-01-02T15:04:05.000000Z")}
	repeat := func(command string) (domain.AuditID, bool) {
		c.Helper()
		r := rec
		r.CommandType = command
		var got domain.AuditID
		var found bool
		c.Assert(e.store.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
			var repeatErr error
			got, found, repeatErr = tx.RepeatDenial(ctx, r, now.Add(-time.Minute))
			return repeatErr
		}), qt.IsNil)
		return got, found
	}
	count := func(ctx context.Context, id domain.AuditID, n int, last time.Time) error {
		return e.store.Update(ctx, func(ctx context.Context, tx application.Tx) error { return tx.CountDenials(ctx, id, n, last) })
	}

	got, found := repeat("tasks.delete")
	c.Assert(got, qt.Equals, id)
	c.Assert(found, qt.IsTrue)
	got, found = repeat("tasks.archive")
	c.Assert(got.IsZero(), qt.IsTrue)
	c.Assert(found, qt.IsFalse)
	c.Assert(count(bounded(t), id, 3, later), qt.IsNil)
	c.Assert(count(bounded(t), id, 2, now), qt.IsNil)
	c.Assert(column[string](c, e.f.raw(), denied), qt.DeepEquals, want)

	for _, missing := range []domain.AuditID{accepted, e.f.auditID()} {
		c.Assert(count(bounded(t), missing, 1, later), qt.ErrorIs, application.ErrNotFound, qt.Commentf("%s", missing))
	}
	err = e.store.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
		gone, cancel := context.WithCancel(ctx)
		cancel()
		return tx.CountDenials(gone, id, 1, later)
	})
	c.Assert(err, qt.ErrorMatches, "count the repeated denials of audit record "+id.String()+": context canceled")
	c.Assert(column[string](c, e.f.raw(), denied), qt.DeepEquals, want)

	// A record whose ID this build cannot read is corrupt, and its
	// count does not change.
	e.f.exec(`PRAGMA ignore_check_constraints = ON; UPDATE audit_records SET id = 'not-an-id' WHERE outcome = 'denied'`)
	err = e.store.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
		_, _, repeatErr := tx.RepeatDenial(ctx, rec, now.Add(-time.Minute))
		return repeatErr
	})
	assertCorrupt(c, err)
	c.Assert(err, qt.ErrorMatches, "count a repeated denial of tasks.delete: .*")
	c.Assert(column[string](c, e.f.raw(), denied), qt.DeepEquals, []string{"not-an-id 7 " + later.UTC().Format("2006-01-02T15:04:05.000000Z")})
}

// TestADeniedClientNameIsScopedToItsPrincipal has an MCP client try
// clients.rotate on names that only another principal registered, an
// active and a revoked one, and on its own name, and checks that only its
// own name is recorded: another principal's clients do not exist for it.
func TestADeniedClientNameIsScopedToItsPrincipal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDenialEnv(c)
	const (
		other = "7d3c1f0a-5b2e-4c8d-9a6f-0e1b2c3d4e5f"
		at    = "2026-11-26T08:00:00.000000Z"
		hash  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	e.f.exec(`INSERT INTO principals (id, kind, display_name, created_at) VALUES ('` + other + `', 'local_owner', 'Other', '` + at + `')`)
	for _, r := range []struct{ name, state, hash, revoked any }{
		{"other-agent", "active", hash, nil},
		{"other-old", "revoked", nil, at},
	} {
		_, err := e.f.raw().ExecContext(bounded(t),
			`INSERT INTO mcp_clients (id, principal_id, name, scopes, state, token_hash, created_at, token_issued_at, revoked_at)
			 VALUES (?, ?, ?, 'read', ?, ?, ?, ?, ?)`,
			e.f.clientID().String(), other, r.name, r.state, r.hash, at, at, r.revoked)
		c.Assert(err, qt.IsNil)
	}

	e.rotate(bounded(t), c, "other-agent", "p-1")
	e.rotate(bounded(t), c, "other-old", "p-2")
	e.rotate(bounded(t), c, "codex-personal", "p-3")
	c.Assert(column[string](c, e.f.raw(), `SELECT json(affected) || ' ' || request_id || ' ' || repeat_count
	  FROM audit_records WHERE outcome = 'denied' ORDER BY created_at`), qt.DeepEquals, []string{
		`[] p-1 2`,
		`[{"kind":"mcp_client_name","id":"codex-personal"}] p-3 1`,
	})
}

// TestDeniedTargetsAreCapped has an MCP client try tasks.delete on 40
// tasks, each followed by a task ID the store does not have, and checks
// that the denials add at most 32 records in the minute: the first 31
// tasks, and one record without a target that counts every ID the store
// does not have and every task past the cap.
func TestDeniedTargetsAreCapped(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDenialEnv(c)
	var tasks []domain.Task
	for i := range 40 {
		tasks = append(tasks, e.create(c, "Task "+strconv.Itoa(i)))
	}
	for i, task := range tasks {
		e.remove(bounded(t), c, task.ID(), "t-"+strconv.Itoa(i))
		e.remove(bounded(t), c, e.f.taskID(), "r-"+strconv.Itoa(i))
	}

	var want []string
	for i, task := range tasks[:31] {
		want = append(want, "t-"+strconv.Itoa(i)+" 1 "+task.ID().String())
	}
	want = slices.Insert(want, 1, "r-0 49 -")
	c.Assert(column[string](c, e.f.raw(), `SELECT request_id || ' ' || repeat_count || ' ' || ifnull(affected ->> '$[0].id', '-')
	  FROM audit_records WHERE outcome = 'denied' ORDER BY created_at`), qt.DeepEquals, want)
	c.Assert(column[int](c, e.f.raw(), `SELECT sum(repeat_count) FROM audit_records WHERE outcome = 'denied'`), qt.DeepEquals, []int{80})
}

// TestAuditRecordsHoldNoValues runs task and client commands whose text
// and tokens carry canaries, and checks that the audit records name the
// changed fields without any of their values, and hold no token or token
// hash. The canaries are in the tasks and the hashes in the clients, so
// the check looks in the right place.
func TestAuditRecordsHoldNoValues(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	tokens := &memTokens{files: map[string]string{}}
	svc := application.New(application.Config{
		Store: s, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage, Tokens: tokens,
		Random: bytes.NewReader(bytes.Repeat([]byte("canary-entropy-"), 64)), Version: "v0.0.0-test", BuildID: build,
	})
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace

	const canary = "CANARY-7f3a"
	created, err := svc.CreateTask(bounded(t), owner, application.CreateTask{
		Workspace: ws, Key: f.key(), Title: "Title " + canary, Excerpt: "Excerpt " + canary, Details: "Details " + canary,
		Urgency: domain.UrgencyHigh,
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.TransitionTask(bounded(t), owner, application.TransitionTask{
		Workspace: ws, Key: f.key(), ID: created.Task().ID(), ExpectedRevision: 1,
		Transition: domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting},
	})
	c.Assert(err, qt.IsNil)

	// Every token the client has held, the one it was registered with
	// and each rotated one.
	var issued []string
	held := func() {
		c.Helper()
		tok := tokens.files["codex-personal"]
		c.Assert(tok, qt.Matches, `tlmcp_.+`)
		issued = append(issued, tok)
	}
	_, err = svc.RegisterClient(bounded(t), owner, application.RegisterClient{Name: "codex-personal", Scopes: domain.ScopeRead})
	c.Assert(err, qt.IsNil)
	held()
	for range 2 {
		_, err = svc.RotateClient(bounded(t), owner, "codex-personal")
		c.Assert(err, qt.IsNil)
		held()
	}
	agent, _, err := svc.AuthenticateClient(bounded(t), "codex-personal", issued[len(issued)-1])
	c.Assert(err, qt.IsNil)
	_, err = svc.CreateTask(bounded(t), agent, application.CreateTask{Workspace: ws, Key: f.key(), Title: "Denied " + canary})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("a denial is audited without its arguments"))
	// The denial's record is written after the reply; Close waits for it.
	svc.Close()
	var secrets []string
	for _, tok := range issued {
		parsed, parseErr := domain.ParseClientToken(tok)
		c.Assert(parseErr, qt.IsNil)
		secrets = append(secrets, tok, tok[len("tlmcp_"):], parsed.Hash().String())
	}
	c.Assert(slices.Compact(slices.Sorted(slices.Values(secrets))), qt.HasLen, 3*len(issued), qt.Commentf("every token differs"))

	audit := func() string {
		c.Helper()
		return strings.Join(column[string](c, f.raw(), `SELECT json_array(id, ifnull(workspace_id, ''), ifnull(seq, ''), command_type,
		       outcome, ifnull(reason, ''), actor_id, client_kind, ifnull(client_id, ''), ifnull(client_name, ''),
		       ifnull(idempotency_key, ''), json(affected), ifnull(request_id, ''), ifnull(app_version, ''), ifnull(build_id, ''),
		       created_at, repeat_count, last_seen_at) FROM audit_records`), "\n")
	}
	check := func(records int) {
		c.Helper()
		trail := audit()
		c.Assert(strings.Count(trail, "\n")+1, qt.Equals, records, qt.Commentf("one record per command:\n%s", trail))
		for _, secret := range append([]string{
			canary, "Title", "Excerpt", "Details", "Denied", string(domain.UrgencyHigh), string(domain.StatusWaiting), "tlmcp_",
		}, secrets...) {
			c.Assert(strings.Contains(trail, secret), qt.IsFalse, qt.Commentf("the audit trail holds %q:\n%s", secret, trail))
		}
	}
	check(6)
	_, err = svc.RevokeClient(bounded(t), owner, "codex-personal")
	c.Assert(err, qt.IsNil)
	check(7)
	trail := audit()
	for _, field := range []string{`"title"`, `"excerpt"`, `"details"`, `"urgency"`, `"status"`, `"token"`, `"scopes"`, `"denied"`} {
		c.Assert(strings.Contains(trail, field), qt.IsTrue, qt.Commentf("the audit trail lacks the field name %s", field))
	}
	var stored sql.NullString
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT title FROM tasks`).Scan(&stored), qt.IsNil)
	c.Assert(stored.String, qt.Contains, canary, qt.Commentf("the canary is in the store"))
}
