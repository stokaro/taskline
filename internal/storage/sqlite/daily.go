package sqlite

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-extras/errx"
)

// The daily automatic backup (docs/migrations-and-sync.md §4): the next
// one is made when the newest is dailyEveryDays old, and one is pruned
// when it is older than dailyKeptDays. The name of each starts with
// dailyPrefix and goes on with the time it was made.
const (
	dailyEveryDays = 1
	dailyKeptDays  = 7
	dailyPrefix    = "daily-"
	// VerifiedRecord names the file in the backups directory that records
	// the last backup a restore check passed.
	VerifiedRecord = "last-verified-restore.json"
	// The temporary file a new record is written to starts with
	// recordTempPrefix.
	recordTempPrefix  = ".last-verified-restore.json-"
	recordTempPattern = ".last-verified-restore.json-*"
)

// DailyBackup is what [Store.DailyBackup] did.
type DailyBackup struct {
	// Path is the backup it made, or "" when a recent one exists.
	Path string
	// Verified is the record of the restore check the backup passed.
	Verified VerifiedRestore
	// Pruned names the daily backups it removed.
	Pruned []string
	// SearchRebuilt names the findings for which the backup rebuilt the
	// search index of its copy ([BackedUp.SearchRebuilt]), or is "".
	SearchRebuilt string
}

// VerifiedRestore records a backup that a restore check passed: the file
// name of the backup in its directory, when the check ended and the
// manifest of the data it restored.
type VerifiedRestore struct {
	Backup     string   `json:"backup"`
	VerifiedAt string   `json:"verified_at"`
	Manifest   Manifest `json:"manifest"`
}

// DailyBackup makes the store's daily automatic backup in dir when the
// newest daily backup there is a day old or older, or there is none. A
// backup dated after the current time does not count, so a clock that
// moved back does not stop the backups. The backup is written and checked
// as [Store.Backup] does, then restored in isolation with every check of
// [Restore] ([VerifyRestore]), with opts giving the build, clock and IDs
// to open the copy with. Only a backup that passes is recorded, in
// dir/last-verified-restore.json, which it replaces, and only then are the
// daily backups older than seven days removed: the latest verified backup
// stays until its replacement has passed. A backup that fails the check
// is removed.
//
// Writes wait while the copy runs, as for [Store.Backup]; the restore
// check reads only the copy.
func (s *Store) DailyBackup(ctx context.Context, dir string, opts Options) (DailyBackup, error) {
	now := s.clock.Now().UTC()
	day := 24 * time.Hour
	every, kept := dailyEveryDays*day, dailyKeptDays*day
	daily, err := dailyBackups(dir)
	if err != nil {
		return DailyBackup{}, err
	}
	err = removeTemporary(dir)
	if err != nil {
		return DailyBackup{}, err
	}
	for _, d := range daily {
		if !d.at.After(now) && now.Sub(d.at) < every {
			return DailyBackup{}, nil
		}
	}
	name := dailyPrefix + now.Format(backupTimeLayout) + ".sqlite"
	path := filepath.Join(dir, name)
	b, err := s.Backup(ctx, path)
	if err != nil {
		return DailyBackup{}, errx.Wrap("make the daily backup", err)
	}
	m, err := VerifyRestore(ctx, path, dir, opts)
	if err != nil {
		return DailyBackup{}, errors.Join(err, errx.Wrap("remove the daily backup that failed", removeStore(path)))
	}
	out := DailyBackup{
		Path: path, Verified: VerifiedRestore{Backup: name, VerifiedAt: formatTime(s.clock.Now()), Manifest: m},
		SearchRebuilt: b.SearchRebuilt,
	}
	if err := writeRecord(dir, out.Verified); err != nil {
		return DailyBackup{}, err
	}
	for _, d := range daily {
		if now.Sub(d.at) > kept {
			if err := removeStore(filepath.Join(dir, d.name)); err != nil {
				return DailyBackup{}, errx.Wrap("prune the daily backups", err)
			}
			out.Pruned = append(out.Pruned, d.name)
		}
	}
	return out, nil
}

// dailyFile is a daily backup found in the backups directory.
type dailyFile struct {
	name string
	at   time.Time
}

// dailyBackups lists the daily backups in dir; a missing dir has none.
// A file whose name does not spell a time is not one.
func dailyBackups(dir string) ([]dailyFile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errx.Wrap("list the backups", err)
	}
	var out []dailyFile
	for _, e := range entries {
		stamp, ok := strings.CutPrefix(e.Name(), dailyPrefix)
		stamp, isStore := strings.CutSuffix(stamp, ".sqlite")
		if !ok || !isStore || !e.Type().IsRegular() {
			continue
		}
		at, err := time.Parse(backupTimeLayout, stamp)
		if err == nil {
			out = append(out, dailyFile{name: e.Name(), at: at})
		}
	}
	return out, nil
}

// removeTemporary removes from dir the temporary files that a backup or a
// record write left when a crash interrupted it. The directory is the
// store's own; Taskline never sweeps a directory the owner named.
func removeTemporary(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errx.Wrap("list the backups", err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, backupTempPrefix) && !strings.HasPrefix(name, recordTempPrefix) {
			continue
		}
		if err := removeIfExists(filepath.Join(dir, name)); err != nil {
			return errx.Wrap("remove a temporary file", err)
		}
	}
	return nil
}

// ReadVerifiedRestore reads the record of the last verified restore in
// dir ([Store.DailyBackup]). A missing record is fs.ErrNotExist.
func ReadVerifiedRestore(dir string) (VerifiedRestore, error) {
	data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, VerifiedRecord)))
	if err != nil {
		return VerifiedRestore{}, err
	}
	var v VerifiedRestore
	if err := json.Unmarshal(data, &v); err != nil {
		return VerifiedRestore{}, errx.Wrap("read the record of the last verified restore", err)
	}
	return v, nil
}

// writeRecord replaces the record of the last verified restore in dir
// with v: a temporary file, synced, is renamed over it, so a reader finds
// the old record or the new one.
func writeRecord(dir string, v VerifiedRestore) error {
	const what = "write the record of the last verified restore"
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return errx.Wrap(what, err)
	}
	tmp, err := os.CreateTemp(dir, recordTempPattern)
	if err != nil {
		return errx.Wrap(what, err)
	}
	_, err = tmp.Write(append(data, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, VerifiedRecord))
	}
	if err != nil {
		return errors.Join(errx.Wrap(what, err), removeIfExists(tmp.Name()))
	}
	return syncPath(dir)
}

// removeIfExists removes the file at path; a missing one is no error.
func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
