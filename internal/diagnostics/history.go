package diagnostics

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
)

const (
	retention   = 7 * 24 * time.Hour
	maxBytes    = 1 << 20
	eventFile   = "events.json"
	backupFile  = "backup.json"
	restoreFile = "restore.json"
)

// History is local to the server installation. Recovery observations are
// kept apart so a burst of scan events cannot evict the last backup.
type History struct {
	Events     []Event  `json:"events"`
	Dropped    uint64   `json:"dropped"`
	Backup     Recovery `json:"backup"`
	Restore    Recovery `json:"restore"`
	Daily      Recovery `json:"daily"`
	Incomplete bool     `json:"incomplete,omitzero"`
}

// Recovery records the last attempt and most recent successful operation.
type Recovery struct {
	Attempt  time.Time `json:"attempt,omitzero"`
	Verified time.Time `json:"last_success,omitzero"`
	Failed   bool      `json:"failed"`
}

// Journal contains only observations. The authoritative state and
// budget windows are always queried from the running server.
type Journal struct {
	Dir    string
	Server string
}

type entry[T any] struct {
	Server string `json:"server"`
	Value  T      `json:"value"`
}

func read[T any](j Journal, name string) (T, bool) {
	var zero T
	var e entry[T]
	raw, err := privfile.Read(filepath.Join(j.Dir, name), maxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return zero, true
	}
	if err != nil || json.Unmarshal(raw, &e, json.RejectUnknownMembers(true)) != nil || e.Server != j.Server {
		return zero, false
	}
	return e.Value, true
}

func save[T any](j Journal, name string, value T) (err error) {
	if !filepath.IsAbs(j.Dir) || j.Server == "" {
		return privfile.ErrInsecure
	}
	raw, err := json.Marshal(entry[T]{Server: j.Server, Value: value})
	if err != nil || len(raw) > maxBytes {
		return errors.Join(err, privfile.ErrTooLarge)
	}
	stage, err := privfile.Stage(j.Dir, name, raw)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stage.Discard()) }()
	return stage.Publish()
}

func (r *Recovery) merge(obs Recovery) {
	if !obs.Attempt.Before(r.Attempt) {
		r.Attempt = obs.Attempt.UTC()
		r.Failed = obs.Failed
	}
	if !obs.Failed && obs.Attempt.After(obs.Verified) {
		obs.Verified = obs.Attempt
	}
	if obs.Verified.After(r.Verified) {
		r.Verified = obs.Verified.UTC()
	}
}

// Backup remembers a manual backup without storing any path or error.
func (j Journal) Backup(ctx context.Context, at time.Time, result error) error {
	return j.record(ctx, backupFile, at, result == nil)
}

// Restore remembers an offline recovery, including refusal by the live writer.
func (j Journal) Restore(ctx context.Context, at time.Time, result error) error {
	return j.record(ctx, restoreFile, at, result == nil)
}

func (j Journal) record(ctx context.Context, name string, at time.Time, success bool) (err error) {
	if !filepath.IsAbs(j.Dir) {
		return privfile.ErrInsecure
	}
	if dirErr := privfile.PrepareDirectory(j.Dir); dirErr != nil {
		return dirErr
	}
	lock, err := acquire(ctx, filepath.Join(j.Dir, name+".lock"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	rec, _ := read[Recovery](j, name)
	rec.merge(Recovery{Attempt: at, Failed: !success})
	return save(j, name, rec)
}

// A slow or crashed CLI cannot block another command indefinitely.
func acquire(ctx context.Context, path string) (*runtime.Lock, error) {
	for range 100 {
		lock, err := runtime.TryLock(path)
		if !errors.Is(err, runtime.ErrLocked) && !errors.Is(err, runtime.ErrProbed) {
			return lock, err
		}
		if sleepErr := clock.Sleep(ctx, clock.Real{}, 10*time.Millisecond); sleepErr != nil {
			return nil, sleepErr
		}
	}
	return nil, runtime.ErrLocked
}

// Load validates every stored string again before displaying or exporting.
func (j Journal) Load(now time.Time) History {
	h, ok := read[History](j, eventFile)
	if !ok {
		h.Incomplete = true
	}
	h.prune(now)
	h.Backup, ok = read[Recovery](j, backupFile)
	h.Incomplete = h.Incomplete || !ok
	h.Restore, ok = read[Recovery](j, restoreFile)
	h.Incomplete = h.Incomplete || !ok
	return h
}

func (h *History) prune(now time.Time) {
	items := h.Events
	h.Events = nil
	for i := max(0, len(items)-maxRows); i < len(items); i++ {
		e := &items[i]
		if e.At.After(now.Add(-retention)) && !e.At.After(now) {
			h.Events = append(h.Events, e.cleaned())
		}
	}
}

// Export creates a new file without following an existing link or
// replacing an earlier bundle. The CLI previews these same bytes.
func Export(path string, data []byte) (err error) {
	if !filepath.IsAbs(path) || len(data) > maxBytes {
		return privfile.ErrInsecure
	}
	path = filepath.Clean(path)
	dir, err := os.MkdirTemp(filepath.Dir(path), ".support-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(dir)) }()
	const name = "bundle.json"
	stage, err := privfile.Stage(dir, name, data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stage.Discard()) }()
	if stepErr := stage.Publish(); stepErr != nil {
		return stepErr
	}
	src := filepath.Join(dir, name)
	defer func() { err = errors.Join(err, os.Remove(src)) }()
	return os.Link(src, path)
}
