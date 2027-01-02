package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
)

// CompactReplica removes free pages from a credential-fenced staging file
// before it leaves the server. No database connection may still hold it.
func CompactReplica(ctx context.Context, path string) error {
	// A lost staging file must not turn into an empty database.
	db, err := sql.Open("sqlite", fileURI(path, url.Values{"mode": {"rw"}}))
	if err != nil {
		return err
	}
	_, vacuumErr := db.ExecContext(ctx, "VACUUM")
	return errors.Join(vacuumErr, db.Close())
}
