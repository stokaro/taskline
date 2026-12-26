package sqlite

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/go-extras/errx"
)

// highWater is the high-water mark of a store, kept in a file outside the
// database file (docs/migrations-and-sync.md §2): the store's identity,
// its restore generation and the change sequence of each workspace that
// the store has committed. A store opened behind it, as when its database
// file was replaced by a copy made without Taskline's backup, draws a new
// restore generation, so its change feed gets a new epoch and clients
// reset instead of skipping the commits the copy numbers again.
type highWater struct {
	StoreID    string           `json:"store_id"`
	Generation int64            `json:"restore_generation"`
	Seqs       map[string]int64 `json:"change_seq"`
}

// markFile keeps the high-water mark of an open store in its file. The
// store raises it after each commit that took a change sequence. Those
// writes are not synced, to keep an fsync out of every command; the file
// is synced when the store opens and closes. A crash can therefore leave
// a lower mark, which weakens the check until the next commit, or an
// unreadable one, which makes the next open draw a new generation: either
// is safe, and neither loses data.
type markFile struct {
	path string
	mu   sync.Mutex
	mark highWater
	// failed is the error of the last write after a commit, nil once one
	// succeeds.
	failed error
}

// behind reports whether the store with the identity, the generation and
// the workspace sequences is not the store the mark describes, or is
// behind it: another identity or generation, or a sequence below the
// mark's. A missing file is no mark, as before the first open by a build
// that keeps one. A file that does not decode cannot be trusted either
// way, so it counts as behind.
func (m *markFile) behind(storeID string, generation int64, seqs map[string]int64) (bool, error) {
	data, err := os.ReadFile(filepath.Clean(m.path))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errx.Wrap("read the high-water mark", err)
	}
	hw, ok := decodeMark(data)
	if !ok || hw.StoreID != storeID || hw.Generation != generation {
		return true, nil
	}
	for ws, seq := range hw.Seqs {
		if seqs[ws] < seq {
			return true, nil
		}
	}
	return false, nil
}

// decodeMark decodes a mark file and reports whether it decoded.
func decodeMark(data []byte) (hw highWater, ok bool) {
	return hw, json.Unmarshal(data, &hw) == nil
}

// set replaces the mark and writes it, synced.
func (m *markFile) set(hw highWater) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mark = hw
	return m.writeSynced()
}

// raise records the sequences a commit took and writes the mark when one
// of them is above it. A write that fails does not fail the commit, which
// stands: the file stays behind the mark in memory until the next write
// succeeds, at the latest the one at close.
func (m *markFile) raise(seqs map[string]int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raised := false
	for ws, seq := range seqs {
		before := m.mark.Seqs[ws]
		m.mark.Seqs[ws] = max(before, seq)
		raised = raised || m.mark.Seqs[ws] != before
	}
	if raised {
		m.failed = m.write()
	}
}

// close writes the mark, synced. When that fails, the error also carries
// the last write after a commit that failed, if any.
func (m *markFile) close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.writeSynced(); err != nil {
		return errors.Join(m.failed, err)
	}
	return nil
}

// writeSynced writes the mark and then syncs the file and its directory.
func (m *markFile) writeSynced() error {
	if err := m.write(); err != nil {
		return err
	}
	return errors.Join(syncPath(m.path), syncPath(filepath.Dir(m.path)))
}

// write replaces the file with the mark: a new file next to it, renamed
// over it, so a reader never sees half of one. The caller holds mu.
func (m *markFile) write() error {
	data, err := json.Marshal(m.mark)
	if err != nil {
		return errx.Wrap("encode the high-water mark", err)
	}
	f, err := os.CreateTemp(filepath.Dir(m.path), ".high-water-*")
	if err != nil {
		return errx.Wrap("write the high-water mark", err)
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), m.path)
	}
	if err != nil {
		return errors.Join(errx.Wrap("write the high-water mark", err), os.Remove(f.Name()))
	}
	return nil
}

// workspaceSeqs reads the change sequence of every workspace.
func workspaceSeqs(ctx context.Context, q queryer) (seqs map[string]int64, err error) {
	rows, err := q.QueryContext(ctx, `SELECT id, change_seq FROM workspaces`)
	if err != nil {
		return nil, errx.Wrap("read the change sequences", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	seqs = map[string]int64{}
	for rows.Next() {
		var (
			id  string
			seq int64
		)
		if err := rows.Scan(&id, &seq); err != nil {
			return nil, errx.Wrap("read the change sequences", err)
		}
		seqs[id] = seq
	}
	return seqs, errx.Wrap("read the change sequences", rows.Err())
}

// markBehind reports whether the store, read in tx, is behind its
// high-water mark ([markFile.behind]); a store without a mark file never
// is.
func (s *Store) markBehind(ctx context.Context, tx *sql.Tx, storeID string, generation int64) (bool, error) {
	if s.mark == nil {
		return false, nil
	}
	seqs, err := workspaceSeqs(ctx, tx)
	if err != nil {
		return false, err
	}
	return s.mark.behind(storeID, generation, seqs)
}

// writeMark sets the high-water mark to the store as it is now.
func (s *Store) writeMark(ctx context.Context) error {
	if s.mark == nil {
		return nil
	}
	var hw highWater
	err := s.writer.QueryRowContext(ctx, `SELECT store_id, restore_generation FROM store_metadata WHERE singleton = 1`).
		Scan(&hw.StoreID, &hw.Generation)
	if err != nil {
		return errx.Wrap("read the store identity", err)
	}
	if hw.Seqs, err = workspaceSeqs(ctx, s.writer); err != nil {
		return err
	}
	return s.mark.set(hw)
}

// commitSeqs collects the change sequences that one transaction took, by
// workspace.
type commitSeqs struct{ seqs map[string]int64 }

func (c *commitSeqs) took(ws string, seq int64) {
	if c == nil {
		return
	}
	if c.seqs == nil {
		c.seqs = map[string]int64{}
	}
	c.seqs[ws] = seq
}

// raiseMark raises the high-water mark to the sequences a committed
// transaction took.
func (s *Store) raiseMark(c *commitSeqs) {
	if s.mark == nil || len(c.seqs) == 0 {
		return
	}
	s.mark.raise(c.seqs)
}
