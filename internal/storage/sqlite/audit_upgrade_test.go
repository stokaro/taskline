package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// auditShape is everything the upgrade must keep of audit_records: each
// row, each index with its definition and its columns, and the foreign
// keys.
func auditShape(c *qt.C, db *sql.DB) map[string][]string {
	c.Helper()
	return map[string][]string{
		"rows": column[string](c, db, `SELECT json_array(id, workspace_id, seq, command_type, outcome, reason, actor_id, client_kind,
		       client_id, client_name, request_id, app_version, build_id, idempotency_key, json(affected), created_at,
		       repeat_count, last_seen_at)
		  FROM audit_records ORDER BY id`),
		"indexes": column[string](c, db, `SELECT name || ': ' || sql FROM sqlite_schema
		  WHERE type = 'index' AND tbl_name = 'audit_records' AND sql IS NOT NULL ORDER BY name`),
		"index columns": column[string](c, db, `SELECT i.name || ': ' || group_concat(c.name, ', ')
		  FROM sqlite_schema AS i, pragma_index_info(i.name) AS c
		  WHERE i.type = 'index' AND i.tbl_name = 'audit_records' GROUP BY i.name ORDER BY i.name`),
		"foreign keys": column[string](c, db, `SELECT json_array("table", "from", "to", on_update, on_delete, match)
		  FROM pragma_foreign_key_list('audit_records') ORDER BY "table"`),
	}
}

// TestUpgradeFromSchema5KeepsTheAuditRecords: the upgrade rebuilds
// audit_records to admit the system client kind. Every record of schema 5
// survives with every column: applied and unchanged ones, of the local CLI
// and of an MCP client, inside a workspace and outside, and a denial that
// repeated. Both denial indexes and the foreign keys survive, the indexes
// still serve the denial lookups, and the new rules hold on the rebuilt
// table.
func TestUpgradeFromSchema5KeepsTheAuditRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:5]
	v5, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v5.Info()
	client := f.newClient(v5, "codex-personal", 1)
	at := time.Date(2026, 11, 26, 9, 0, 0, 1000, time.UTC)
	task := f.taskID().String()
	denial := application.AuditRecord{
		ID: f.auditID(), Workspace: info.Workspace, CommandType: "tasks.delete", Outcome: application.OutcomeDenied,
		Reason: application.ReasonOwnerOnly, Actor: info.Owner, ClientKind: application.ClientMCP, Client: client.ID,
		ClientName: "codex-personal", Affected: []application.AuditEntry{{Kind: "task", ID: task}}, CreatedAt: at,
		RequestID: "0123456789ab-9", BuildID: build,
	}
	records := []application.AuditRecord{
		{
			ID: f.auditID(), Workspace: info.Workspace, CommitSeq: 1, CommandType: "tasks.complete", Outcome: application.OutcomeApplied,
			Actor: info.Owner, ClientKind: application.ClientMCP, Client: client.ID, ClientName: "codex-personal", Key: f.key(),
			Affected:  []application.AuditEntry{{Kind: "task", ID: task, Before: 1, After: 2, Fields: []string{"status", "completed_at"}}},
			RequestID: "0123456789ab-7", Version: "v0.3.0", BuildID: build, CreatedAt: at,
		},
		{
			ID: f.auditID(), Workspace: info.Workspace, CommitSeq: 1, CommandType: "tasks.update", Outcome: application.OutcomeUnchanged,
			Reason: application.ReasonUnchanged, Actor: info.Owner, ClientKind: application.ClientLocal, ClientName: "taskline",
			Key: f.key(), Affected: []application.AuditEntry{{Kind: "task", ID: task, Before: 2, After: 2}}, CreatedAt: at,
		},
		{
			ID: f.auditID(), CommandType: "clients.register", Outcome: application.OutcomeApplied, Actor: info.Owner,
			ClientKind: application.ClientLocal, Affected: []application.AuditEntry{{Kind: "mcp_client", ID: client.ID.String()}},
			CreatedAt: at,
		},
		denial,
	}
	c.Assert(write(c, v5, func(ctx context.Context, tx application.Tx) error {
		if insertErr := tx.InsertClient(ctx, client); insertErr != nil {
			return insertErr
		}
		for _, r := range records {
			if insertErr := tx.InsertAudit(ctx, r); insertErr != nil {
				return insertErr
			}
		}
		later := denial
		later.CreatedAt = at.Add(time.Second)
		id, repeated, repeatErr := tx.RepeatDenial(ctx, later, at)
		if repeatErr == nil && (!repeated || id != denial.ID) {
			c.Errorf("the denial did not repeat in its record: %v, %v", id, repeated)
		}
		return repeatErr
	}), qt.IsNil)
	c.Assert(v5.Close(), qt.IsNil)
	db := f.raw()
	before := auditShape(c, db)
	c.Assert(before["rows"], qt.HasLen, len(records))
	c.Assert(before["indexes"], qt.HasLen, 2)
	c.Assert(before["foreign keys"], qt.DeepEquals, []string{
		`["principals","actor_id","id","NO ACTION","NO ACTION","NONE"]`,
		`["workspaces","workspace_id","id","NO ACTION","NO ACTION","NONE"]`,
	})
	c.Assert(column[string](c, db, `SELECT json_array(repeat_count, last_seen_at) FROM audit_records WHERE outcome = 'denied'`),
		qt.DeepEquals, []string{`[2,"2026-11-26T09:00:01.000001Z"]`})

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	// Migration 0017 adds the index that the recent activity of a context
	// card reads, and 0018 the one of the recent contexts; everything of
	// schema 5 stays.
	want := maps.Clone(before)
	want["indexes"] = slices.Sorted(slices.Values(append(slices.Clone(before["indexes"]),
		"audit_records_by_entity: CREATE INDEX audit_records_by_entity ON audit_records "+
			"(workspace_id, json_extract(affected, '$[0].id'), created_at)\n    WHERE outcome = 'applied'",
		"audit_resumes_by_actor: CREATE INDEX audit_resumes_by_actor ON audit_records (workspace_id, actor_id, seq)\n"+
			"    WHERE command_type = 'context.resume' AND outcome = 'applied'")))
	want["index columns"] = slices.Sorted(slices.Values(append(slices.Clone(before["index columns"]),
		"audit_records_by_entity: workspace_id, created_at", "audit_resumes_by_actor: workspace_id, actor_id, seq")))
	// The migration of the client kinds rebuilds the table once more, with
	// a foreign key on the kind and on whether the record names its client
	// by ID.
	want["foreign keys"] = slices.Concat([]string{
		`["client_kinds","client_kind","kind","NO ACTION","NO ACTION","NONE"]`,
		`["client_kinds","client_identified","identified","NO ACTION","NO ACTION","NONE"]`,
	}, before["foreign keys"])
	c.Assert(auditShape(c, db), qt.DeepEquals, want)
	c.Assert(column[int](c, db, `SELECT count(*) FROM sqlite_schema WHERE name IN ('audit_records_schema5', 'audit_records_new')`),
		qt.DeepEquals, []int{0})
	c.Assert(column[int](c, db, `SELECT count(*) FROM sqlite_schema WHERE name = 'audit_records_schema5'`), qt.DeepEquals, []int{0})
	c.Assert(column[int](c, db, `SELECT count(*) FROM pragma_foreign_key_check('audit_records')`), qt.DeepEquals, []int{0})

	// The denial lookups still go through the indexes, and the store
	// still coalesces repeats into the record of schema 5.
	c.Assert(write(c, upgraded, func(ctx context.Context, tx application.Tx) error {
		later := denial
		later.CreatedAt = at.Add(2 * time.Second)
		id, repeated, err := tx.RepeatDenial(ctx, later, at)
		if err == nil && (!repeated || id != denial.ID) {
			c.Errorf("the denial of schema 5 did not repeat in its record after the upgrade: %v, %v", id, repeated)
		}
		n, countErr := tx.DenialRecords(ctx, client.ID, at)
		c.Check(n, qt.Equals, 1)
		return errors.Join(err, countErr, tx.CountDenials(ctx, denial.ID, 3, at.Add(3*time.Second)))
	}), qt.IsNil)
	c.Assert(column[string](c, db, `SELECT json_array(repeat_count, last_seen_at) FROM audit_records WHERE outcome = 'denied'`),
		qt.DeepEquals, []string{`[6,"2026-11-26T09:00:03.000001Z"]`})
	for name, query := range map[string]string{
		"audit_denials": `EXPLAIN QUERY PLAN SELECT id FROM audit_records WHERE outcome = 'denied' AND client_id = ?
		  AND command_type = 'x' AND reason = 'x' AND affected = '[]' AND build_id = 'x' AND last_seen_at >= 'x'`,
		"audit_denials_by_client": `EXPLAIN QUERY PLAN SELECT count(*) FROM audit_records WHERE outcome = 'denied'
		  AND client_id = ? AND created_at >= 'x'`,
	} {
		details := queryPlan(c, db, query, client.ID.String())
		c.Assert(details, qt.HasLen, 1, qt.Commentf("%s: %q", name, details))
		c.Assert(details[0], qt.Matches, `SEARCH audit_records USING (COVERING )?INDEX `+name+` .*`)
	}

	// The rebuilt table admits a record of the system and keeps its rules.
	system := application.AuditRecord{
		ID: f.auditID(), Workspace: info.Workspace, CommitSeq: 1, CommandType: application.CommandReconcileDeadlines,
		Outcome: application.OutcomeApplied, Reason: application.ReasonTZRulesChanged, Actor: info.Owner,
		ClientKind: application.ClientSystem, Affected: []application.AuditEntry{
			{Kind: "task", ID: task, Before: 2, After: 2, Fields: []string{application.FieldOverdueAt}},
		},
		RequestID: "0123456789ab-0", BuildID: build, CreatedAt: at,
	}
	c.Assert(write(c, upgraded, func(ctx context.Context, tx application.Tx) error { return tx.InsertAudit(ctx, system) }), qt.IsNil)
	for _, tc := range []struct {
		name   string
		change func(*application.AuditRecord)
	}{
		{"the system names no client", func(r *application.AuditRecord) { r.ClientName = "taskline" }},
		{"the system takes no key", func(r *application.AuditRecord) { r.Key = f.key() }},
		{"the system gives its reason", func(r *application.AuditRecord) { r.Reason = "" }},
		{"the system only applies", func(r *application.AuditRecord) { r.Outcome = application.OutcomeUnchanged }},
		{"a client's applied change has no reason", func(r *application.AuditRecord) { r.ClientKind = application.ClientLocal }},
		{"an unknown client kind", func(r *application.AuditRecord) { r.ClientKind = "cron" }},
	} {
		r := system
		tc.change(&r)
		r.ID = f.auditID()
		err := write(c, upgraded, func(ctx context.Context, tx application.Tx) error { return tx.InsertAudit(ctx, r) })
		c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`, qt.Commentf("%s", tc.name))
	}
	c.Assert(column[int](c, db, `SELECT count(*) FROM audit_records`), qt.DeepEquals, []int{len(records) + 1})
}
