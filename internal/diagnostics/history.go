package diagnostics

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/stokaro/taskline/internal/platform/privfile"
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

func (r *Recovery) record(at time.Time, success bool) {
	r.Attempt = at.UTC()
	r.Failed = !success
	if !r.Failed {
		r.Verified = r.Attempt
	}
}

// Backup remembers a manual backup without storing any path or error.
func (j Journal) Backup(at time.Time, result error) error {
	return j.record(backupFile, at, result == nil)
}

// Restore remembers an offline recovery, including refusal by the live writer.
func (j Journal) Restore(at time.Time, result error) error {
	return j.record(restoreFile, at, result == nil)
}

func (j Journal) record(name string, at time.Time, success bool) error {
	rec, _ := read[Recovery](j, name)
	rec.record(at, success)
	return save(j, name, rec)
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
func Export(path string, data []byte) error {
	if !filepath.IsAbs(path) || len(data) > maxBytes {
		return privfile.ErrInsecure
	}
	path = filepath.Clean(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, privfile.FileMode)
	if err != nil {
		return err
	}
	if err = privfile.ClearACL(path); err == nil {
		_, err = f.Write(data)
	}
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
