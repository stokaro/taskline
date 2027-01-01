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
	_, err = tx.ExecContext(ctx, `INSERT INTO engine_state(singleton,layout,checksum,installation) VALUES(TRUE,?,?,?)`,
		layout, checksum(), installation)
	return err
}

// Verify rejects a missing, retired or unrelated deployment even when its
// application store has the same logical identity as a backup.
func Verify(ctx context.Context, tx *sql.Tx, installation string) error {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT layout=? AND checksum=? AND installation=? AND installation<>''
   FROM taskline.engine_state WHERE singleton`, layout, checksum(), installation).Scan(&ok)
	if err != nil || !ok {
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
