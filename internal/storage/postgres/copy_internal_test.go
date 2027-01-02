package postgres

import (
	"context"
	"database/sql"
	"testing"

	qt "github.com/frankban/quicktest"
	_ "modernc.org/sqlite" // In-memory relational fixtures for a single transaction.
)

// Check the portable copy against both matching and deliberately different
// layouts. The PostgreSQL lane separately exercises the live server catalog.
func copyFixture(c *qt.C, ddl string) *sql.Tx {
	c.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	// Testing cancels its context before Cleanup. Keep the transaction
	// alive for the explicit rollback, while bounding each query normally.
	tx, err := db.BeginTx(context.WithoutCancel(c.Context()), nil)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(tx.Rollback(), qt.IsNil) })
	_, err = tx.ExecContext(c.Context(), ddl)
	c.Assert(err, qt.IsNil)
	return tx
}

const sequencesFixture = `
 CREATE TABLE context_changes(sequence INTEGER PRIMARY KEY AUTOINCREMENT);
 CREATE TABLE context_feedback(sequence INTEGER PRIMARY KEY AUTOINCREMENT);
 CREATE VIEW pg_sequences AS
 SELECT 'taskline' AS schemaname,'context_changes_sequence_seq' AS sequencename,42 AS last_value
 UNION ALL SELECT 'taskline','context_feedback_sequence_seq',NULL;
`

func TestCopyPreservesEdgesAndTheNextAvailableCursor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	const layoutDDL = sequencesFixture + `
 CREATE TABLE provenance_edges(task TEXT, position INTEGER, payload BLOB, PRIMARY KEY(position,task));
 CREATE TABLE labels(name TEXT,value TEXT);
 `
	tables := []string{"context_changes", "context_feedback", "provenance_edges", "labels"}
	from := copyFixture(c, layoutDDL+`
 INSERT INTO context_changes VALUES(3);
 INSERT INTO provenance_edges(rowid,task,position,payload) VALUES(91,'second',2,x'0001'),(14,'first',1,NULL);
 INSERT INTO labels VALUES('Договор','задача'),('before',NULL);
 `)
	to := copyFixture(c, layoutDDL)
	rec, err := describe(ctx, from, "provenance_edges")
	c.Assert(err, qt.IsNil)
	c.Assert(rec.order, qt.DeepEquals, []string{`"position"`, `"task"`})
	want, err := Fingerprint(ctx, from, tables, ToSQLite)
	c.Assert(err, qt.IsNil)
	c.Assert(Copy(ctx, from, to, tables, ToSQLite), qt.IsNil)
	got, err := Fingerprint(ctx, to, tables, ToPostgres)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, want)
	var id int64
	c.Assert(to.QueryRowContext(ctx, "SELECT rowid FROM provenance_edges WHERE payload=x'0001'").Scan(&id), qt.IsNil)
	c.Assert(id, qt.Equals, int64(91))
	var count int
	c.Assert(to.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_sequence WHERE name='context_feedback'").Scan(&count), qt.IsNil)
	c.Assert(count, qt.Equals, 0)
	c.Assert(to.QueryRowContext(ctx, "INSERT INTO context_changes DEFAULT VALUES RETURNING sequence").Scan(&id), qt.IsNil)
	c.Assert(id, qt.Equals, int64(43))
	_, err = to.ExecContext(ctx, "DELETE FROM context_changes WHERE sequence=43")
	c.Assert(err, qt.IsNil)
	// Deleted rows do not make a retired cursor reusable. The logical rows
	// now agree with the source, but the high-water marks must differ.
	after, err := Fingerprint(ctx, to, tables, ToPostgres)
	c.Assert(err, qt.IsNil)
	c.Assert(after, qt.Not(qt.Equals), want)
}

func TestCopyRejectsLayoutDriftAndSilentRowChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	const pair = `CREATE TABLE links(task TEXT,target TEXT, PRIMARY KEY(task,target));`
	from := copyFixture(c, sequencesFixture+pair+`INSERT INTO links VALUES ('one','two');`)
	for _, ddl := range []string{
		"CREATE TABLE links(task TEXT,other TEXT,PRIMARY KEY(task,other));",
		"CREATE TABLE links(task TEXT,target TEXT,PRIMARY KEY(target,task));",
		pair + "INSERT INTO links VALUES ('old','destination');",
		pair + `CREATE TRIGGER rewrite AFTER INSERT ON links BEGIN UPDATE links SET target='changed'; END;`,
		`CREATE TABLE tasks(id TEXT PRIMARY KEY);
  CREATE TABLE links(task TEXT REFERENCES tasks(id),target TEXT,PRIMARY KEY(task,target));`,
	} {
		to := copyFixture(c, sequencesFixture+ddl)
		c.Assert(Copy(ctx, from, to, []string{"links"}, ToSQLite), qt.ErrorIs, errMismatch)
	}
	for _, table := range []string{"missing", "not a table", "links.task"} {
		_, err := Fingerprint(ctx, from, []string{table}, ToSQLite)
		c.Assert(err, qt.ErrorIs, errMismatch)
		c.Assert(transfer(ctx, from, from, table), qt.ErrorIs, errMismatch)
	}
}
