package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
)

//go:embed schema.sql
var schema string

//go:embed catalog.sql
var catalog string

// An engine layout migration is separate from changing the application
// schema. A different checksum requires an explicit layout upgrade.
const layout = 1

func checksum() string {
	digest := sha256.Sum256([]byte(schema))
	return hex.EncodeToString(digest[:])
}

// Install creates an isolated schema and its constraints in the data
// transaction. A pre-existing schema is never reset or silently adopted.
func Install(ctx context.Context, tx *sql.Tx, installation string) error {
	var compatible bool
	err := tx.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::integer>=160000
    AND current_setting('server_encoding')='UTF8' AND NOT pg_is_in_recovery()`).Scan(&compatible)
	if err != nil || !compatible || installation == "" {
		return errors.Join(err, errConfig)
	}
	if _, err = tx.ExecContext(ctx, "CREATE SCHEMA taskline"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	var signature string
	if readErr := tx.QueryRowContext(ctx, catalog).Scan(&signature); readErr != nil {
		return readErr
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO engine_state(singleton,layout,checksum,installation,catalog)
     VALUES(TRUE,?,?,?,?)`,
		layout, checksum(), installation, signature)
	return err
}

// Verify rejects a missing, retired or unrelated deployment even when its
// application store has the same logical identity as a backup.
func Verify(ctx context.Context, tx *sql.Tx, installation string) error {
	var signature string
	if err := tx.QueryRowContext(ctx, catalog).Scan(&signature); err != nil {
		return errors.Join(ErrFenced, err)
	}
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT layout=? AND checksum=? AND installation=? AND installation<>''
   AND catalog=?
   FROM taskline.engine_state WHERE singleton`, layout, checksum(), installation, signature).Scan(&ok)
	if err != nil || !ok {
		return errors.Join(ErrFenced, err)
	}
	return verifySearch(ctx, tx)
}

// Reject a truncated or stale search projection even when all canonical
// table digests match. Generated keys are derived from these same fields.
func verifySearch(ctx context.Context, tx *sql.Tx) error {
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (
       SELECT 1 FROM tasks t FULL JOIN search_terms s ON t.id=s.task_id
        WHERE s.task_id IS NULL OR t.id IS NULL
           OR s.title <> ' ' || taskline.search_words(t.title) || ' '
           OR s.excerpt <> ' ' || taskline.search_words(t.excerpt) || ' '
           OR s.details <> ' ' || taskline.search_words(t.details) || ' ')`).Scan(&valid)
	if err != nil || !valid {
		return errors.Join(ErrFenced, err)
	}
	return nil
}

// Retire fences this particular dataset, including across retries after
// a lost commit response. Never drop a schema or touch another installation.
func (cfg Config) Retire(ctx context.Context, id string) (err error) {
	db, err := cfg.Pool(Writer)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	result, err := db.ExecContext(ctx, `UPDATE taskline.engine_state SET installation=?
 WHERE singleton AND layout=? AND checksum=? AND installation IN (?,?)`, "retired."+id, layout, checksum(), id, "retired."+id)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if rows != 1 {
		return errors.Join(ErrFenced, err)
	}
	return err
}
