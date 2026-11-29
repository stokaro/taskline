package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// TestRestoreAllReadsContacts checks that the upgrade scan reads every
// contact, contact method, task contact and task link through the domain.
// It is a white-box test, as its neighbors are: the tables are new in
// schema 12, so no upgrade through the exported API can reach the scan
// with rows in them yet.
func TestRestoreAllReadsContacts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	const (
		task     = "9a1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		contact  = "ca1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		method   = "da1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		relation = "ea1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		link     = "fa1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		at       = "2026-11-26T08:00:00.000000Z"
	)
	ws, owner := s.Info().Workspace.String(), s.Info().Owner.String()
	plant := func(name, value, role, label string) error {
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
					`INSERT INTO contacts (` + contactColumns + `) VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?)`,
					[]any{contact, ws, name, nil, nil, at, owner, at, owner},
				},
				{
					`INSERT INTO contact_methods (` + methodColumns + `) VALUES (?, ?, ?, 0, 'email', ?)`,
					[]any{method, ws, contact, value},
				},
				{
					`INSERT INTO task_contacts (` + taskContactColumns + `) VALUES (?, ?, ?, ?, ?, 'V', ?, 'local', ?, ?, ?)`,
					[]any{relation, ws, task, contact, role, owner, nil, nil, at},
				},
				{
					`INSERT INTO task_links (` + linkColumns + `)
					VALUES (?, ?, ?, 'external_url', 'https://example.test', ?, ?, 'V', ?, 'local', ?, ?, ?, ?)`,
					[]any{link, ws, task, label, nil, owner, nil, nil, at, at},
				},
			} {
				if _, execErr := tx.ExecContext(ctx, stmt.sql, stmt.args...); execErr != nil {
					return execErr
				}
			}
			return errors.Join(restoreAll(ctx, tx), errRollBack)
		})
	}

	err = plant("Ada", "ada@example.test", "external", "Brief")
	c.Assert(err, qt.ErrorIs, errRollBack)
	_, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsFalse, qt.Commentf("rows this build reads pass: %v", err))

	for _, tc := range []struct{ name, value, role, label, refused string }{
		{"Ada", "ada\x01", "external", "Brief", "contact " + contact},
		{"Ada\x01", "ada@example.test", "external", "Brief", "contact " + contact},
		{"Ada", "ada@example.test", "external", "Brief\x7f", "task link " + link},
	} {
		err = plant(tc.name, tc.value, tc.role, tc.label)
		r, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
		c.Assert(strings.HasPrefix(r.Error(), tc.refused+" breaks a rule of this build: "), qt.IsTrue, qt.Commentf("%v", r))
	}
}
