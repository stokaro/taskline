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

	for _, kind := range []string{"task", "group", "organization"} {
		err = plant(kind, ws)
		c.Assert(err, qt.ErrorIs, errRollBack)
		_, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsFalse, qt.Commentf("a %s record this build reads passes: %v", kind, err))
	}

	err = plant("contact", ws)
	r, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(r.Error(), qt.Equals, `change record `+ws+`/4/2 breaks a rule of this build: read a change record: unknown entity kind "contact"`)

	err = plant("task", "not a workspace")
	r, refused = errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(r.Error(), qt.Matches, `change record not a workspace/4/2 breaks a rule of this build: read a change record: .*`)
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
				`INSERT INTO organizations (`+organizationColumns+`) VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?)`,
				org, ws, orgName, orgKey, at, owner, at, owner)
			if insertErr != nil {
				return insertErr
			}
			_, insertErr = tx.ExecContext(ctx,
				`INSERT INTO groups (`+groupColumns+`) VALUES (?, ?, 1, NULL, 1, NULL, ?, ?, 'V', ?, ?, ?, ?, ?, NULL, ?)`,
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
