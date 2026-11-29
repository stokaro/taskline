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

// TestRestoreAllReadsRoutingRecords plants a source access profile, a
// source connection and a credential eligibility, each with its lists, in
// an open store and runs the upgrade scan directly: rows this build reads
// pass, and a row with text it would not read back stops the scan with a
// refusal that names the record.
func TestRestoreAllReadsRoutingRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	const (
		profile     = "ca1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		connection  = "da1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		eligibility = "ea1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
		at          = "2026-11-29T08:00:00.000000Z"
	)
	ws, owner := s.Info().Workspace.String(), s.Info().Owner.String()
	plant := func(host, resource, model string) error {
		ctx := boundedPlan(t)
		return s.update(ctx, func(tx *sql.Tx) error {
			for _, stmt := range []struct {
				sql  string
				args []any
			}{
				{
					`INSERT INTO source_access_profiles (workspace_id, id, revision, engine, host, source_identity, owner, created_at,
					created_by, updated_at, updated_by) VALUES (?, ?, 1, 'agent_cli', ?, 'me', 'personal', ?, ?, ?, ?)`,
					[]any{ws, profile, host, at, owner, at, owner},
				},
				{`INSERT INTO source_access_profile_capabilities VALUES (?, ?, 'full_scan')`, []any{ws, profile}},
				{
					`INSERT INTO source_connections (workspace_id, id, revision, provider, account, owner, access_profile_id,
					created_at, created_by, updated_at, updated_by) VALUES (?, ?, 1, 'gmail', 'me', 'personal', ?, ?, ?, ?, ?)`,
					[]any{ws, connection, profile, at, owner, at, owner},
				},
				{`INSERT INTO source_connection_resources VALUES (?, ?, ?)`, []any{ws, connection, resource}},
				{`INSERT INTO credential_eligibilities (workspace_id, id, revision, scope, principal_id, created_at, created_by,
					updated_at, updated_by) VALUES (?, ?, 1, 'general', ?, ?, ?, ?, ?)`, []any{ws, eligibility, owner, at, owner, at, owner}},
				{`INSERT INTO credential_models VALUES (?, ?, ?)`, []any{ws, eligibility, model}},
				{`INSERT INTO credential_endpoints VALUES (?, ?, 'https://api.example.test/v1')`, []any{ws, eligibility}},
			} {
				if _, execErr := tx.ExecContext(ctx, stmt.sql, stmt.args...); execErr != nil {
					return execErr
				}
			}
			return errors.Join(restoreAll(ctx, tx), errRollBack)
		})
	}

	err = plant("work-laptop", "INBOX", "model-a")
	c.Assert(err, qt.ErrorIs, errRollBack)
	_, refused := errors.AsType[*refusal](err)
	c.Assert(refused, qt.IsFalse, qt.Commentf("rows this build reads pass: %v", err))

	for _, tc := range []struct{ host, resource, model, rule string }{
		{"work\x01laptop", "INBOX", "model-a", `source access profile ` + profile + ` breaks a rule of this build: ` +
			`read a source access profile: restore source access profile ` + profile + `: host: the host contains a control character`},
		{"work-laptop", "IN\x02BOX", "model-a", `source connection ` + connection + ` breaks a rule of this build: ` +
			`read a source connection: restore source connection ` + connection +
			`: resources: the resources contains a control character`},
		{"work-laptop", "INBOX", "model\x7f", `credential eligibility ` + eligibility + ` breaks a rule of this build: ` +
			`read a credential eligibility: restore credential eligibility ` + eligibility +
			`: models: the models contains a control character`},
	} {
		err = plant(tc.host, tc.resource, tc.model)
		r, refused := errors.AsType[*refusal](err)
		c.Assert(refused, qt.IsTrue, qt.Commentf("%v", err))
		c.Assert(r.Error(), qt.Equals, tc.rule)
	}
}
