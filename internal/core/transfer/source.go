package transfer

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// Inventory reports the closing cursor and counts, including the credentials,
// connections, channel bindings and reminder occurrences that will move.
type Inventory struct {
	Manifest sqlite.Manifest `json:"manifest"`
	Epoch    int64           `json:"epoch"`
	Bytes    int64           `json:"bytes"`
}

func (m *machine) open(ctx context.Context) (*sqlite.Store, error) {
	binding, err := Guard(m.Dir, m.Server)
	if err != nil {
		return nil, err
	}
	path := m.file(StoreFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || isFence(path) {
		return nil, errors.New("source must contain a live store")
	}
	opts := m.opts(path)
	opts.HighWaterMark = m.file("store-high-water-mark.json")
	db, err := sqlite.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err = binding.Match(db.Info()); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func (m *machine) inspect(ctx context.Context) (Inventory, error) {
	db, err := m.open(ctx)
	if err != nil {
		return Inventory{}, err
	}
	manifest, exportErr := db.Export(ctx, io.Discard)
	epoch := db.Info().AuthorityEpoch
	if closeErr := errors.Join(exportErr, db.Close()); closeErr != nil {
		return Inventory{}, closeErr
	}
	info, err := os.Stat(m.file(StoreFile))
	if err != nil {
		return Inventory{}, err
	}
	return Inventory{manifest, epoch, info.Size()}, nil
}

func (m *machine) freeze(ctx context.Context) (Receipt, error) {
	p := m.In.Plan
	if err := m.In.validate(offered, m.Peer); err != nil {
		return Receipt{}, err
	}
	if p.Target.Key != m.Peer || p.Source.Key != m.self.Key || m.self.Key == m.Peer || (p.Target.Server == "") == (m.Server == "") {
		return Receipt{}, errors.New("confirm the opposite endpoint and server identity")
	}
	p.Source = m.self
	// An attempt ID is never reused, even after abort. Keep the online
	// backup separate from the hard link to the original database.
	backup := m.file("snapshot-" + p.ID + ".sqlite")
	inv, err := m.inspect(ctx)
	if err != nil {
		return Receipt{}, err
	}
	if len(inv.Manifest.ChangeSeqs) != 1 {
		return Receipt{}, errors.New("transfer needs a single workspace")
	}
	if spaceErr := enough(m.Dir, inv.Bytes); spaceErr != nil {
		return Receipt{}, spaceErr
	}
	p.Manifest, p.Epoch = inv.Manifest, inv.Epoch
	if copyErr := m.snapshot(ctx, backup, &p); copyErr != nil {
		return Receipt{}, copyErr
	}
	live := m.file(StoreFile)
	if journalErr := checkSidecars(live); journalErr != nil {
		return Receipt{}, journalErr
	}
	retained, _, err := digest(live)
	if err != nil {
		return Receipt{}, err
	}
	if linkErr := os.Link(live, m.file("retained-"+p.ID+".sqlite")); linkErr != nil {
		return Receipt{}, linkErr
	}
	// A crash before publishing this state leaves an ordinary live source.
	// Afterwards even an interruption before the fence requires abort.
	r, err := m.save(Receipt{Phase: frozen, Plan: p, Staged: retained})
	if err != nil {
		return Receipt{}, err
	}
	return r, write(m.Dir, StoreFile, fence())
}

func (m *machine) snapshot(ctx context.Context, path string, p *Plan) error {
	db, err := m.open(ctx)
	if err != nil {
		return err
	}
	_, backupErr := db.Backup(ctx, path)
	if closeErr := errors.Join(backupErr, db.Close()); closeErr != nil {
		return closeErr
	}
	p.Snapshot, p.Bytes, err = digest(path)
	return err
}

func (m *machine) surrender() (Receipt, error) {
	r := m.last
	if r.Phase != frozen || r.Plan.Source != m.self {
		return Receipt{}, blocked(r)
	}
	if err := m.In.validate(prepared, r.Plan.Target.Key); err != nil {
		return Receipt{}, err
	}
	if !same(m.In.Plan, r.Plan) || m.In.Staged == "" || !isFence(m.file(StoreFile)) {
		return Receipt{}, errors.New("a prepared receipt for this frozen source is required")
	}
	hash, _, err := digest(m.recovery())
	if err != nil || hash != r.Staged {
		return Receipt{}, errors.New("source recovery file has changed")
	}
	r.Phase, r.Staged = surrendered, m.In.Staged
	return m.save(r)
}

func (m *machine) abort() (Receipt, error) {
	r := m.last
	if r.Phase != frozen || r.Plan.Source != m.self {
		return Receipt{}, blocked(r)
	}
	if err := m.install(m.recovery(), r.Staged); err != nil {
		return Receipt{}, err
	}
	r.Phase = aborted
	return m.save(r)
}
