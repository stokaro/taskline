package sqlite

import (
	"context"
	"database/sql"
	"errors"
)

// ScanAfter runs the scan of an upgrade over the store as the statement
// leaves it, and rolls the statement back. The statement may write what the
// checks of the schema refuse, as an older schema may have let through. It
// returns the error of the scan, or nil when every record reads back. Only
// test builds have it.
func (s *Store) ScanAfter(ctx context.Context, statement string) error {
	var scanErr error
	err := s.update(ctx, func(tx *sql.Tx) error {
		for _, stmt := range []string{`PRAGMA ignore_check_constraints = 1`, `PRAGMA defer_foreign_keys = 1`, statement} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		scanErr = restoreAll(ctx, tx)
		_, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = 0`)
		return errors.Join(err, errRollBack)
	})
	if !errors.Is(err, errRollBack) {
		return err
	}
	return scanErr
}

// ReadRefusal returns the kind and the rule of the record that stopped a
// scan.
func ReadRefusal(err error) (kind, rule string, ok bool) {
	r, ok := errors.AsType[*refusal](err)
	if !ok {
		return "", "", false
	}
	return r.kind, r.rule, true
}
