package sqlite

import (
	"context"
	"database/sql"
	"errors"
)

// CompactReplica removes free pages from a credential-fenced staging file
// before it leaves the server. No database connection may still hold it.
func CompactReplica(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", fileURI(path, nil))
	if err != nil {
		return err
	}
	_, vacuumErr := db.ExecContext(ctx, "VACUUM")
	return errors.Join(vacuumErr, db.Close())
}
