package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// TestRestoreAllReadsChangeRecords is a white-box test: the scan runs only
// in an upgrade to the newest built-in migration, and 0004, which creates
// the change records, is the newest one, so no upgrade through Open finds
// a change record to read yet. The test plants records in an open store
// and runs the scan directly.
func TestRestoreAllReadsChangeRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	ws := s.Info().Workspace.String()
	plant := func(kind, workspace string) error {
		ctx := boundedPlan(t)
		return s.update(ctx, func(tx *sql.Tx) (err error) {
			if _, err = tx.ExecContext(ctx, `DELETE FROM change_records`); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = 1`); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx,
				`INSERT INTO change_records (`+changeColumns+`)
				 VALUES (?, 4, 2, ?, '6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b', 1, 'changed', '2026-11-26T08:00:00.000000Z')`,
				workspace, kind)
			if err != nil {
				return err
			}
			scanErr := restoreAll(ctx, tx)
			// Roll the planted row back, so the store stays consistent.
			return errors.Join(scanErr, errRollBack)
		})
	}

	for _, kind := range []string{"task", "group", "organization", "contact", "reminder"} {
		err = plant(kind, ws)
		c.Assert(err, qt.ErrorIs, errRollBack)
		_, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsFalse, qt.Commentf("a %s record this build reads passes: %v", kind, err))
	}

	err = plant("attachment", ws)
	r, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(r.Error(), qt.Equals,
		`change record `+ws+`/4/2 breaks a rule of this build: read a change record: unknown entity kind "attachment"`)

	err = plant("task", "not a workspace")
	r, refused = errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(r.Error(), qt.Matches, `change record not a workspace/4/2 breaks a rule of this build: read a change record: .*`)
}

// TestRestoreAllReadsReminders is white-box for the reason of
// [TestRestoreAllReadsChangeRecords]. The scan reads every reminder with
// its latest occurrence, and every occurrence, a superseded one included,
// as a later read would, so an upgrade refuses a row this build could not
// read and names it.
func TestRestoreAllReadsReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	const (
		task     = "ca1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		reminder = "da1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		first    = "ea1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		second   = "fa1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		at       = "2026-11-26T08:00:00.000000Z"
		later    = "2026-11-27T08:00:00.000000Z"
	)
	ws, owner := s.Info().Workspace.String(), s.Info().Owner.String()
	plant := func(remindAt, firstDue string) error {
		ctx := boundedPlan(t)
		return s.update(ctx, func(tx *sql.Tx) error {
			for _, stmt := range []struct {
				sql  string
				args []any
			}{
				{
					`INSERT INTO tasks (workspace_id, id, revision, title, status, urgency, created_at, created_by, updated_at,
					updated_by, activation_seq, pinned, deadline_kind, sort_key, organization_assignment)
					VALUES (?, ?, 1, 'Kept', 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', 'V', 'inherited')`,
					[]any{ws, task, at, owner, at, owner},
				},
				{
					`INSERT INTO reminders (workspace_id, id, task_id, recipient_id, remind_at, state, generation, by_snooze,
					revision, created_at, created_by, updated_at) VALUES (?, ?, ?, ?, ?, 'active', 2, 0, 2, ?, ?, ?)`,
					[]any{ws, reminder, task, owner, remindAt, at, owner, at},
				},
				{`INSERT INTO reminder_occurrences (workspace_id, id, reminder_id, generation, activation_seq, due_at, state)
					VALUES (?, ?, ?, 1, 1, ?, 'superseded')`, []any{ws, first, reminder, firstDue}},
				{`INSERT INTO reminder_occurrences (workspace_id, id, reminder_id, generation, activation_seq, due_at, state)
					VALUES (?, ?, ?, 2, 1, ?, 'pending')`, []any{ws, second, reminder, later}},
			} {
				if _, execErr := tx.ExecContext(ctx, stmt.sql, stmt.args...); execErr != nil {
					return execErr
				}
			}
			return errors.Join(restoreAll(ctx, tx), errRollBack)
		})
	}

	err = plant(later, at)
	c.Assert(err, qt.ErrorIs, errRollBack)
	_, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsFalse, qt.Commentf("rows this build reads pass: %v", err))

	// The reminder's own read joins only its latest occurrence, so only
	// the scan of every occurrence finds the superseded one.
	for _, tc := range []struct{ remindAt, firstDue, rule string }{
		{"soon", at, `reminder ` + reminder + ` breaks a rule of this build: read reminder ` + reminder + `: .*`},
		{later, "soon", `occurrence ` + first + ` breaks a rule of this build: read occurrence ` + first + `: .*`},
	} {
		err = plant(tc.remindAt, tc.firstDue)
		r, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
		c.Assert(r.Error(), qt.Matches, tc.rule)
	}
}

var errRollBack = errors.New("roll back")

// TestRestoreAllChecksAuditRecords is white-box for the reason of
// [TestRestoreAllReadsChangeRecords]: the scan runs only in an upgrade to
// the newest migration. The store's constraints admit any reason of the
// right characters; the scan refuses one this build does not give the
// outcome and the client kind of its record, so a build cannot keep
// records it cannot explain.
func TestRestoreAllChecksAuditRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	const id = "7a1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	plant := func(kind, outcome, reason string) error {
		ctx := boundedPlan(t)
		return s.update(ctx, func(tx *sql.Tx) error {
			_, insertErr := tx.ExecContext(ctx,
				`INSERT INTO audit_records (id, workspace_id, seq, command_type, outcome, reason, actor_id, client_kind, affected,
				                            created_at, last_seen_at)
				 VALUES (?, ?, 1, 'tasks.reconcile_deadlines', ?, ?, ?, ?, '[]', '2026-11-26T08:00:00.000000Z',
				         '2026-11-26T08:00:00.000000Z')`,
				id, s.Info().Workspace.String(), outcome, reason, s.Info().Owner.String(), kind)
			if insertErr != nil {
				return insertErr
			}
			return errors.Join(restoreAll(ctx, tx), errRollBack)
		})
	}

	err = plant("system", "applied", "tz_rules_changed")
	c.Assert(err, qt.ErrorIs, errRollBack)
	_, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsFalse, qt.Commentf("a record this build explains passes: %v", err))

	for _, tc := range []struct{ kind, outcome, reason, rule string }{
		{
			"system", "applied", "leap_second_added",
			`the reason "leap_second_added" does not go with the outcome applied and the client kind system`,
		},
		{
			"local", "unchanged", "already_done",
			`the reason "already_done" does not go with the outcome unchanged and the client kind local`,
		},
	} {
		err = plant(tc.kind, tc.outcome, tc.reason)
		r, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
		c.Assert(r.Error(), qt.Equals, "audit record "+id+" breaks a rule of this build: "+tc.rule)
	}
}

// TestRestoreAllReadsOrganizationsAndGroups is white-box for the reason of
// [TestRestoreAllReadsChangeRecords]. The scan reads every organization
// and group as a later read would, so an upgrade refuses a row this build
// could not read, deleted groups included, and names it.
func TestRestoreAllReadsOrganizationsAndGroups(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	const (
		org   = "7a1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		group = "8a1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		at    = "2026-11-26T08:00:00.000000Z"
	)
	ws, owner := s.Info().Workspace.String(), s.Info().Owner.String()
	plant := func(orgName, orgKey, groupName, groupKey, deletedAt string) error {
		ctx := boundedPlan(t)
		return s.update(ctx, func(tx *sql.Tx) error {
			_, insertErr := tx.ExecContext(ctx,
				`INSERT INTO organizations (`+organizationColumns+`) VALUES (?, ?, 1, ?, ?, 0, ?, ?, ?, ?)`,
				org, ws, orgName, orgKey, at, owner, at, owner)
			if insertErr != nil {
				return insertErr
			}
			_, insertErr = tx.ExecContext(ctx,
				`INSERT INTO groups (`+groupColumns+`) VALUES (?, ?, 1, NULL, 1, NULL, ?, ?, 'V', ?, ?, ?, ?, ?, NULL, ?, NULL, NULL)`,
				group, ws, groupName, groupKey, org, at, owner, at, owner, nullable(deletedAt))
			if insertErr != nil {
				return insertErr
			}
			return errors.Join(restoreAll(ctx, tx), errRollBack)
		})
	}

	err = plant("Acme", "acme", "Work", "work", "")
	c.Assert(err, qt.ErrorIs, errRollBack)
	_, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsFalse, qt.Commentf("rows this build reads pass: %v", err))

	// A stored key that this build would compute differently is read as
	// stored: the scan applies no rule that reads the Unicode tables.
	for _, keys := range []struct{ orgKey, groupKey, deletedAt string }{
		{"xcme", "work", ""}, {"acme", "wOrk", ""}, {"acme", "xork", at},
	} {
		err = plant("Acme", keys.orgKey, "Work", keys.groupKey, keys.deletedAt)
		c.Assert(err, qt.ErrorIs, errRollBack, qt.Commentf("%+v", keys))
		_, refused = errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsFalse, qt.Commentf("%+v: %v", keys, err))
	}

	// A rule that no Unicode version changes still refuses a row, a
	// deleted group's included.
	for _, tc := range []struct{ orgName, orgKey, groupName, groupKey, deletedAt, rule string }{
		{"Ac\x01me", "ac\x01me", "Work", "work", "", `organization ` + org + ` breaks a rule of this build: read an organization: ` +
			`restore organization ` + org + `: name: the name contains a control character`},
		{"Acme", "acme", "Wo\x7fk", "wo\x7fk", at, `group ` + group + ` breaks a rule of this build: read a group: ` +
			`restore group ` + group + `: name: the name contains a control character`},
	} {
		err = plant(tc.orgName, tc.orgKey, tc.groupName, tc.groupKey, tc.deletedAt)
		r, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
		c.Assert(r.Error(), qt.Equals, tc.rule)
	}
}

// TestRestoreAllReadsProvenance is white-box for the reason of
// [TestRestoreAllReadsChangeRecords]. The scan reads every source origin,
// provenance edge and field override as a later read would, so an upgrade
// refuses a row this build could not read and names it.
func TestRestoreAllReadsProvenance(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	const (
		task   = "9a1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		origin = "aa1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		edge   = "ba1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		at     = "2026-11-26T08:00:00.000000Z"
	)
	ws, owner := s.Info().Workspace.String(), s.Info().Owner.String()
	plant := func(sourceRef, runRef, clientName string) error {
		ctx := boundedPlan(t)
		return s.update(ctx, func(tx *sql.Tx) error {
			for _, stmt := range []struct {
				sql  string
				args []any
			}{
				{
					`INSERT INTO tasks (workspace_id, id, revision, title, status, urgency, created_at, created_by, updated_at,
					updated_by, activation_seq, pinned, deadline_kind, sort_key, organization_assignment)
					VALUES (?, ?, 1, 'Kept', 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', 'V', 'inherited')`,
					[]any{ws, task, at, owner, at, owner},
				},
				{`INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope)
					VALUES (?, ?, 'connector', ?, ?, 'unknown')`, []any{ws, origin, sourceRef, at}},
				{
					`INSERT INTO provenance_edges (workspace_id, id, task_id, field, relation, source_origin_id, actor_id,
					client_kind, run_ref, input_revision, output_revision, created_at)
					VALUES (?, ?, ?, 'details', 'summarized', ?, ?, 'system', ?, 1, 1, ?)`,
					[]any{ws, edge, task, origin, owner, runRef, at},
				},
				{`INSERT INTO field_overrides (workspace_id, task_id, field, actor_id, client_kind, client_name, revision,
					created_at) VALUES (?, ?, 'title', ?, 'local', ?, 1, ?)`, []any{ws, task, owner, clientName, at}},
			} {
				if _, execErr := tx.ExecContext(ctx, stmt.sql, stmt.args...); execErr != nil {
					return execErr
				}
			}
			return errors.Join(restoreAll(ctx, tx), errRollBack)
		})
	}

	err = plant("slack:acme/C042", "run-7", "taskline-cli")
	c.Assert(err, qt.ErrorIs, errRollBack)
	_, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsFalse, qt.Commentf("rows this build reads pass: %v", err))

	for _, tc := range []struct{ sourceRef, runRef, clientName, rule string }{
		{"slack:\x01", "run-7", "taskline-cli", `source origin ` + origin + ` breaks a rule of this build: read a source origin: ` +
			`restore source origin ` + origin + `: source_ref: the source_ref contains a control character`},
		{"slack:acme/C042", "run\t7", "taskline-cli", `provenance edge ` + edge + ` breaks a rule of this build: ` +
			`read a provenance edge: restore provenance edge ` + edge + `: run_ref: the run_ref contains a control character`},
		{"slack:acme/C042", "run-7", "cli\x7f", `field override ` + task + `/title breaks a rule of this build: ` +
			`read a field override: restore the title override of task ` + task +
			`: client_name: the client_name contains a control character`},
	} {
		err = plant(tc.sourceRef, tc.runRef, tc.clientName)
		r, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
		c.Assert(r.Error(), qt.Equals, tc.rule)
	}
}
