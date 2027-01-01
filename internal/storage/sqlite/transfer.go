package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"maps"
	"path/filepath"
)

// PrepareTransfer verifies every canonical table before applying the
// destination-only fences. The caller provides a new staging path, and
// holds the destination's instance lock. No live database is replaced.
func PrepareTransfer(ctx context.Context, src string, opts Options, want Manifest, epoch int64) (Restored, error) {
	opts.HighWaterMark = ""
	staged, err := stageAndCheck(ctx, src, opts.Path, opts, fences{clients: keepClients})
	if err != nil {
		return Restored{}, err
	}
	if staged.Info.AuthorityEpoch != epoch || epoch < 1 || !sameSnapshot(staged.Manifest, want) {
		return Restored{}, errors.New("source epoch or canonical manifest disagrees with transfer")
	}
	// A moved database never keeps host-local client grants or channel peers.
	result, err := check(ctx, opts.Path, opts, fences{channels: true})
	if err != nil {
		return Restored{}, err
	}
	opts.staged = true
	s, err := Open(ctx, opts)
	if err != nil {
		return Restored{}, err
	}
	updateErr := s.advanceEpoch(ctx, epoch, &result)
	if err := errors.Join(updateErr, s.Close()); err != nil {
		return Restored{}, err
	}
	if err := toSingleFile(ctx, opts.uri(opts.Path, nil)); err != nil {
		return Restored{}, err
	}
	return result, errors.Join(syncPath(opts.Path), syncPath(filepath.Dir(opts.Path)))
}

func sameSnapshot(a, b Manifest) bool {
	return a.StoreID == b.StoreID && a.SchemaVersion == b.SchemaVersion &&
		maps.Equal(a.ChangeSeqs, b.ChangeSeqs) && maps.Equal(a.Tables, b.Tables)
}

func (s *Store) advanceEpoch(ctx context.Context, epoch int64, result *Restored) error {
	change, err := s.writer.ExecContext(ctx, `UPDATE store_metadata SET authority_epoch=authority_epoch+1
 WHERE singleton=1 AND authority_epoch=?`, epoch)
	if err != nil {
		return err
	}
	n, err := change.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("authority epoch changed while staging")
	}
	result.Info.AuthorityEpoch = epoch + 1
	result.Manifest, err = s.Export(ctx, io.Discard)
	return err
}

// CheckAuthority refuses a backup from an earlier authority before restore.
func CheckAuthority(ctx context.Context, path, id string, epoch int64) error {
	db, err := sql.Open("sqlite", fileURI(path, readOnly()))
	if err != nil {
		return err
	}
	var got string
	var e int64
	err = db.QueryRowContext(ctx, "SELECT store_id, authority_epoch FROM store_metadata WHERE singleton=1").Scan(&got, &e)
	if closeErr := errors.Join(err, db.Close()); closeErr != nil {
		return closeErr
	}
	if got != id || e != epoch {
		return errors.New("backup belongs to another authority")
	}
	return nil
}
