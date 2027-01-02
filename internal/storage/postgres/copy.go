package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"hash"
	"regexp"
	"slices"
	"strings"

	"github.com/go-extras/errx"
)

var (
	errMismatch = errors.New("logical conversion failed verification")
	identifier  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Direction selects which engine supplies the stable source snapshot.
type Direction uint8

// Transfer directions for the two layouts.
const (
	ToPostgres Direction = iota
	ToSQLite
)

// Copy streams layout 1 in primary key order and reads the destination
// back. Both transactions belong to the caller. It must keep the original
// authoritative until the verified transaction commits. Unlike a public
// export the stream retains credential hashes and the restore generation.
func Copy(ctx context.Context, from, to *sql.Tx, tables []string, direction Direction) (err error) {
	deferred, check := "PRAGMA defer_foreign_keys=ON", "PRAGMA foreign_key_check"
	if direction == ToPostgres {
		deferred, check = "SET CONSTRAINTS ALL DEFERRED", "SET CONSTRAINTS ALL IMMEDIATE"
	}
	if _, stepErr := to.ExecContext(ctx, deferred); stepErr != nil {
		return stepErr
	}
	for _, table := range tables {
		if stepErr := transfer(ctx, from, to, table); stepErr != nil {
			return errx.Wrap("verify "+table, stepErr)
		}
	}
	if stepErr := sequences(ctx, from, to, direction); stepErr != nil {
		return stepErr
	}
	if direction == ToPostgres {
		_, checkErr := to.ExecContext(ctx, check)
		return checkErr
	}
	rows, err := to.QueryContext(ctx, check)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	if rows.Next() {
		err = errMismatch
	}
	return errors.Join(err, rows.Err())
}

type record struct {
	columns []string
	order   []string
}

func describe(ctx context.Context, tx *sql.Tx, table string) (rec record, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT name,pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return rec, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var name string
		var pk int
		if e := rows.Scan(&name, &pk); e != nil {
			return rec, e
		}
		if !identifier.MatchString(name) || pk < 0 || pk > 1024 {
			return rec, errMismatch
		}
		quoted := `"` + name + `"`
		rec.columns = append(rec.columns, quoted)
		if pk > 0 {
			for len(rec.order) < pk {
				rec.order = append(rec.order, "")
			}
			rec.order[pk-1] = quoted
		}
	}
	if len(rec.order) == 0 {
		rec.order = rec.columns
	}
	if len(rec.columns) == 0 || slices.Contains(rec.order, "") {
		return rec, errMismatch
	}
	if table == "provenance_edges" {
		// Preserve the historical tie-break for edges of one output revision.
		rec.columns = append(rec.columns, "rowid")
	}
	return rec, rows.Err()
}

func transfer(ctx context.Context, from, to *sql.Tx, table string) (err error) {
	if !identifier.MatchString(table) {
		return errMismatch
	}
	source, err := describe(ctx, from, table)
	if err != nil {
		return err
	}
	dest, err := describe(ctx, to, table)
	if err != nil {
		return err
	}
	if !slices.Equal(source.columns, dest.columns) || !slices.Equal(source.order, dest.order) {
		return errMismatch
	}
	cols := strings.Join(source.columns, ",")
	selection := source.selection(table)
	// #nosec G202 -- only checked identifiers, quoted above, and one placeholder per column
	insert := `INSERT INTO "` + table + `" (` + cols + `) VALUES (?` + strings.Repeat(",?", len(source.columns)-1) + ")"
	stmt, err := to.PrepareContext(ctx, insert)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stmt.Close()) }()
	want, err := stream(ctx, from, selection, stmt)
	if err != nil {
		return err
	}
	got, err := stream(ctx, to, selection, nil)
	if err != nil {
		return err
	}
	if want != got {
		return errMismatch
	}
	return nil
}

type digest struct {
	count int64
	sum   string
}

func stream(ctx context.Context, tx *sql.Tx, query string, write *sql.Stmt) (d digest, err error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return d, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	names, err := rows.Columns()
	if err != nil {
		return d, err
	}
	values := make([]any, len(names))
	refs := make([]any, len(names))
	for i := range refs {
		refs[i] = &values[i]
	}
	h := sha256.New()
	for rows.Next() {
		if stepErr := rows.Scan(refs...); stepErr != nil {
			return d, stepErr
		}
		if stepErr := hashRow(h, values); stepErr != nil {
			return d, stepErr
		}
		if write != nil {
			if _, err = write.ExecContext(ctx, values...); err != nil {
				return d, err
			}
		}
		d.count++
	}
	d.sum = string(h.Sum(nil))
	return d, rows.Err()
}

func hashRow(h hash.Hash, values []any) error {
	// A binary value uses a separate domain from a string containing its base64.
	for _, v := range values {
		if _, ok := v.([]byte); ok {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	return json.MarshalWrite(h, values)
}

// Identity sequence state can exceed max(sequence) after a purge. Preserve
// the higher value to keep a cursor from ever being reused.
func sequences(ctx context.Context, from, to *sql.Tx, direction Direction) error {
	for _, table := range []string{"context_changes", "context_feedback"} {
		high, err := sequenceAt(ctx, from, table, direction)
		if err != nil {
			return err
		}
		if high == 0 {
			continue
		}
		if direction == ToPostgres {
			if _, stepErr := to.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence(?, 'sequence'), ?, true)`, table, high); stepErr != nil {
				return stepErr
			}
			continue
		}
		if _, stepErr := to.ExecContext(ctx, `DELETE FROM sqlite_sequence WHERE name=?`, table); stepErr != nil {
			return stepErr
		}
		if _, stepErr := to.ExecContext(ctx, `INSERT INTO sqlite_sequence(name,seq) VALUES (?,?)`, table, high); stepErr != nil {
			return stepErr
		}
	}
	if direction == ToPostgres {
		_, err := to.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence('provenance_edges','rowid'),
   greatest(1,coalesce(max(rowid),0)), count(*)>0) FROM provenance_edges`)
		return err
	}
	return nil
}

func sequenceAt(ctx context.Context, tx *sql.Tx, table string, direction Direction) (int64, error) {
	var high int64
	read := `SELECT coalesce((SELECT seq FROM sqlite_sequence WHERE name=?),0)`
	if direction == ToSQLite {
		read = `SELECT coalesce(last_value,0) FROM pg_sequences WHERE schemaname='taskline' AND sequencename=?||'_sequence_seq'`
	}
	err := tx.QueryRowContext(ctx, read, table).Scan(&high)
	return high, err
}

// Fingerprint also covers columns withheld by the public export. A staging
// database must still match this digest when the operator activates it.
func Fingerprint(ctx context.Context, tx *sql.Tx, tables []string, direction Direction) (string, error) {
	h := sha256.New()
	for _, table := range tables {
		if !identifier.MatchString(table) {
			return "", errMismatch
		}
		rec, err := describe(ctx, tx, table)
		if err != nil {
			return "", err
		}
		d, err := stream(ctx, tx, rec.selection(table), nil)
		if err != nil {
			return "", err
		}
		if err := hashRow(h, []any{table, d.count, []byte(d.sum)}); err != nil {
			return "", err
		}
	}
	for _, table := range []string{"context_changes", "context_feedback"} {
		high, err := sequenceAt(ctx, tx, table, direction)
		if err != nil {
			return "", err
		}
		if writeErr := hashRow(h, []any{table, high}); writeErr != nil {
			return "", writeErr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (rec record) selection(table string) string {
	// #nosec G202 -- the table and all column names passed the identifier check
	return `SELECT ` + strings.Join(rec.columns, ",") + ` FROM "` + table + `" ORDER BY ` +
		strings.Join(rec.order, " NULLS FIRST,") + " NULLS FIRST"
}
