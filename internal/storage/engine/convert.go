package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// Command runs only after the caller has acquired the workspace lock and
// verified the server's signed authority receipt.
type Command struct {
	Options sqlite.Options
	Server  string
	Store   string
	Epoch   int64
	Config  string
}

func (c Command) dir() string { return filepath.Dir(c.Options.Path) }

// Run returns the last durable step, so an interrupted switch can be
// retried without selecting a writer by looking at file dates.
func (c Command) Run(ctx context.Context, action string) (Report, error) {
	if c.Server == "" || c.Store == "" || c.Epoch < 2 || !filepath.IsAbs(c.Options.Path) {
		return Report{}, errState
	}
	s, err := load(c.dir())
	if err != nil {
		return Report{}, err
	}
	if s.Phase != local && (s.Server != c.Server || s.Store != c.Store || s.Epoch != c.Epoch) {
		return Report{}, errState
	}
	if action != "status" {
		if stepErr := c.step(ctx, action, s); stepErr != nil {
			return Report{}, stepErr
		}
		s, err = load(c.dir())
		if err != nil {
			return Report{}, err
		}
	}
	report := Report{Phase: s.Phase}
	if s.Phase != local {
		report.Backup = filepath.Join(c.dir(), s.backup())
	}
	return report, nil
}

func (c Command) step(ctx context.Context, action string, s state) error {
	switch action {
	case "prepare":
		if s.Phase != local || !filepath.IsAbs(c.Config) {
			return errState
		}
		return c.prepare(ctx, newState(c.Server, c.Store, c.Epoch, c.Config))
	case "activate":
		if s.Phase == active {
			return nil
		}
		if s.Phase == prepared || s.Phase == switching {
			return c.activate(ctx, s)
		}
	case "abort":
		if s.Phase == prepared {
			if !s.unchanged(c.Options.Path) {
				return errState
			}
			if err := s.retire(ctx); err != nil {
				return err
			}
			return privfile.Remove(c.dir(), journal)
		}
	case "sqlite":
		if s.Phase == active || s.Phase == returning {
			return c.reverse(ctx, s)
		}
	}
	return errState
}

func (c Command) prepare(ctx context.Context, s state) error {
	cfg, err := s.credentials()
	if err != nil {
		return err
	}
	db, err := sqlite.Open(ctx, c.Options)
	if err != nil {
		return err
	}
	if stepErr := c.backup(ctx, db, s); stepErr != nil {
		return errors.Join(stepErr, db.Close())
	}
	s.Data, err = db.ConversionDigest(ctx)
	if err != nil {
		return errors.Join(err, db.Close())
	}
	if stageErr := db.StagePostgres(ctx, cfg, s.ID); stageErr != nil {
		return errors.Join(errTarget, db.Close())
	}
	if closeErr := db.Close(); closeErr != nil {
		return closeErr
	}
	if guardErr := sidecars(c.Options.Path); guardErr != nil {
		return guardErr
	}
	s.Hash, err = digest(c.Options.Path)
	if err != nil {
		return err
	}
	return s.save(c.dir())
}

func (c Command) backup(ctx context.Context, db *sqlite.Store, s state) error {
	if !s.matches(db.Info()) {
		return errState
	}
	dst := filepath.Join(c.dir(), s.backup())
	if _, err := db.Backup(ctx, dst); err != nil {
		return err
	}
	want, err := db.Export(ctx, io.Discard)
	if err != nil {
		return err
	}
	got, err := sqlite.VerifyRestore(ctx, dst, c.dir(), c.Options)
	if err != nil {
		return err
	}
	if want.StoreID != got.StoreID || !maps.Equal(want.Tables, got.Tables) || !maps.Equal(want.ChangeSeqs, got.ChangeSeqs) {
		return errInvalid
	}
	return nil
}

func (s state) unchanged(path string) bool {
	hash, err := digest(path)
	return err == nil && hash == s.Hash && sidecars(path) == nil
}

func sidecars(path string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
			return errState
		}
	}
	return nil
}

func (c Command) activate(ctx context.Context, s state) (err error) {
	db, err := s.database(ctx, c.Options)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	sum, err := db.ConversionDigest(ctx)
	if err != nil || sum != s.Data {
		return errTarget
	}
	if e := c.fence(s); e != nil {
		return e
	}
	s.Phase = active
	return s.save(c.dir())
}

func (c Command) fence(s state) error {
	path := c.Options.Path
	if isFence(path) {
		if s.Phase != switching {
			return errState
		}
		return nil
	}
	if !s.unchanged(path) {
		return errState
	}
	s.Phase = switching
	if err := s.save(c.dir()); err != nil {
		return err
	}
	return publish(c.dir(), filepath.Base(path), fence())
}

func (s state) retire(ctx context.Context) error {
	cfg, err := s.credentials()
	if err != nil || cfg.Retire(ctx, s.ID) != nil {
		return errTarget
	}
	return nil
}

func (c Command) reverse(ctx context.Context, s state) error {
	if s.Phase == active {
		if err := c.snapshot(ctx, &s); err != nil {
			return err
		}
	}
	path := c.Options.Path
	if isFence(path) {
		if err := c.restoreImage(ctx, s); err != nil {
			return err
		}
	} else if !s.unchanged(path) {
		return errState
	}
	return privfile.Remove(c.dir(), journal)
}

func (c Command) snapshot(ctx context.Context, s *state) error {
	if !isFence(c.Options.Path) {
		return errState
	}
	db, err := s.database(ctx, c.Options)
	if err != nil {
		return err
	}
	// A crash before publishing the digest cannot strand the next attempt.
	s.Recovery = rand.Text()
	image := filepath.Join(c.dir(), s.image())
	if e := errors.Join(db.ReturnImage(ctx, image), db.Close()); e != nil {
		return e
	}
	s.Hash, err = digest(image)
	if err != nil {
		return err
	}
	s.Phase = returning
	return s.save(c.dir())
}

func (c Command) restoreImage(ctx context.Context, s state) error {
	image := filepath.Join(c.dir(), s.image())
	if !s.unchanged(image) || sidecars(c.Options.Path) != nil {
		return errState
	}
	if err := s.retire(ctx); err != nil {
		return err
	}
	return os.Rename(image, c.Options.Path)
}
