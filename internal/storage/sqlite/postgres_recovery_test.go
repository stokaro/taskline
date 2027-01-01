package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/storage/postgres"
)

// Use the production pool and an independent connection in the
// disposable database. Only the test supervisor can kill a backend.
func TestPostgresSessionRecovery(t *testing.T) {
	c := qt.New(t)
	cfg := temporaryPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db, err := cfg.Pool(postgres.Writer)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	other, err := cfg.Pool(postgres.Reader)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(other.Close(), qt.IsNil) })
	_, err = db.ExecContext(ctx, `CREATE SCHEMA taskline;
        CREATE TABLE probe(id bigint PRIMARY KEY, rev bigint NOT NULL);
        INSERT INTO probe VALUES(1,1)`)
	c.Assert(err, qt.IsNil)
	stableReader(ctx, c, db, other)
	canceledStatement(ctx, c, db, other)
	interruptedCommit(ctx, c, db, other)
	var rev int
	c.Assert(db.QueryRowContext(ctx, "SELECT rev FROM probe WHERE id=1").Scan(&rev), qt.IsNil)
	c.Assert(rev, qt.Equals, 2)
	second, err := cfg.Pool(postgres.Writer)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(second.Close(), qt.IsNil) })
	c.Assert(second.PingContext(ctx), qt.ErrorIs, postgres.ErrFenced)
	_, err = db.ExecContext(ctx, "UPDATE probe SET rev=3 WHERE id=1 AND rev=2")
	c.Assert(err, qt.IsNil)
	c.Assert(other.QueryRowContext(ctx, "SELECT rev FROM probe WHERE id=1").Scan(&rev), qt.IsNil)
	c.Assert(rev, qt.Equals, 3)
}

func stableReader(ctx context.Context, c *qt.C, db, other *sql.DB) {
	c.Helper()
	tx, err := other.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	c.Assert(err, qt.IsNil)
	const query = "SELECT rev FROM probe WHERE id=1"
	var rev int
	c.Assert(tx.QueryRowContext(ctx, query).Scan(&rev), qt.IsNil)
	c.Assert(rev, qt.Equals, 1)
	_, err = db.ExecContext(ctx, "UPDATE probe SET rev=2")
	c.Assert(err, qt.IsNil)
	c.Assert(tx.QueryRowContext(ctx, query).Scan(&rev), qt.IsNil)
	c.Assert(rev, qt.Equals, 1)
	c.Assert(tx.Commit(), qt.IsNil)
	c.Assert(other.QueryRowContext(ctx, query).Scan(&rev), qt.IsNil)
	c.Assert(rev, qt.Equals, 2)
}

func canceledStatement(ctx context.Context, c *qt.C, db, other *sql.DB) {
	c.Helper()
	guard, err := other.BeginTx(ctx, nil)
	c.Assert(err, qt.IsNil)
	_, err = guard.ExecContext(ctx, "LOCK TABLE probe IN ACCESS EXCLUSIVE MODE")
	c.Assert(err, qt.IsNil)
	tx, err := db.BeginTx(ctx, nil)
	c.Assert(err, qt.IsNil)
	_, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout='100ms'")
	c.Assert(err, qt.IsNil)
	_, err = tx.ExecContext(ctx, "UPDATE probe SET rev=99")
	var code interface{ SQLState() string }
	c.Assert(errors.As(err, &code), qt.IsTrue)
	c.Assert(code.SQLState(), qt.Equals, "55P03")
	c.Assert(tx.Rollback(), qt.IsNil)
	waiting, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	_, err = db.ExecContext(waiting, "UPDATE probe SET rev=88")
	c.Assert(err, qt.IsNotNil)
	c.Assert(waiting.Err(), qt.ErrorIs, context.DeadlineExceeded)
	c.Assert(guard.Rollback(), qt.IsNil)
}

func interruptedCommit(ctx context.Context, c *qt.C, db, other *sql.DB) {
	c.Helper()
	_, err := db.ExecContext(ctx, `CREATE FUNCTION pause_commit() RETURNS trigger LANGUAGE plpgsql AS $$
       BEGIN PERFORM pg_advisory_xact_lock(9943); RETURN NEW; END $$;
       CREATE CONSTRAINT TRIGGER pause_commit AFTER UPDATE ON probe
         DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION pause_commit()`)
	c.Assert(err, qt.IsNil)
	guard, err := other.BeginTx(ctx, nil)
	c.Assert(err, qt.IsNil)
	_, err = guard.ExecContext(ctx, "SELECT pg_advisory_xact_lock(9943)")
	c.Assert(err, qt.IsNil)
	tx, err := db.BeginTx(ctx, nil)
	c.Assert(err, qt.IsNil)
	var pid int
	c.Assert(tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid), qt.IsNil)
	_, err = tx.ExecContext(ctx, "UPDATE probe SET rev=77")
	c.Assert(err, qt.IsNil)
	done := make(chan error, 1)
	go func() { done <- tx.Commit() }()
	// pg_locks proves that COMMIT reached the deferred trigger. Never
	// terminate another backend just because a wall-clock delay elapsed.
	for {
		var waiting bool
		c.Assert(other.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks
            WHERE pid=? AND locktype='advisory' AND objid=9943 AND NOT granted)`, pid).Scan(&waiting), qt.IsNil)
		if waiting {
			break
		}
		c.Assert(clock.Sleep(ctx, clock.Real{}, 10*time.Millisecond), qt.IsNil)
	}
	var stopped bool
	c.Assert(other.QueryRowContext(ctx, "SELECT pg_terminate_backend(?,5000)", pid).Scan(&stopped), qt.IsNil)
	c.Assert(stopped, qt.IsTrue)
	c.Assert(<-done, qt.IsNotNil)
	c.Assert(guard.Rollback(), qt.IsNil)
}
