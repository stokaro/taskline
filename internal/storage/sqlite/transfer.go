package sqlite

import (
	"context"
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
	result, err := check(ctx, opts.Path, opts, fences{channels: true, keepFuture: formatTime(opts.Clock.Now())})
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

// RegisterServer permanently distinguishes a fresh server's backups
// from local stores. Only the core starting under the instance lock can
// perform registration, before sharing this Store with any other caller.
func (s *Store) RegisterServer(ctx context.Context) error {
	switch s.info.AuthorityEpoch {
	case 2:
		return nil
	case 1:
		_, err := s.writer.ExecContext(ctx, "UPDATE store_metadata SET authority_epoch=2 WHERE singleton=1 AND authority_epoch=1")
		if err != nil {
			return err
		}
		s.info.AuthorityEpoch = 2
		return nil
	default:
		return errors.New("unexpected server registration epoch")
	}
}
