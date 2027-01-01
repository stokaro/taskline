package transfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func (m *machine) prepare(ctx context.Context) (Receipt, error) {
	offer := m.last.Plan
	p := m.In.Plan
	if m.last.Phase != offered || offer.Target != m.self || !isFence(m.file(StoreFile)) {
		return Receipt{}, blocked(m.last)
	}
	if err := m.In.validate(frozen, offer.Source.Key); err != nil {
		return Receipt{}, err
	}
	if offer.ID != p.ID || offer.Target != p.Target || offer.Source.Key != p.Source.Key || (p.Source.Server == "") == (m.Server == "") {
		return Receipt{}, errors.New("source does not match the outstanding offer")
	}
	if err := enough(m.Dir, p.Bytes); err != nil {
		return Receipt{}, err
	}
	if err := m.checkInput(p); err != nil {
		return Receipt{}, err
	}
	return m.build(ctx, p)
}

func (m *machine) build(ctx context.Context, p Plan) (Receipt, error) {
	tmp, err := os.MkdirTemp(m.Dir, ".prepare-")
	if err != nil {
		return Receipt{}, err
	}
	staged := filepath.Join(tmp, "incoming.sqlite")
	_, stageErr := sqlite.PrepareTransfer(ctx, m.Snapshot, m.opts(staged), p.Manifest, p.Epoch)
	if stageErr == nil {
		stageErr = m.checkInput(p)
	}
	if stageErr == nil {
		stageErr = os.Rename(staged, m.stage())
	}
	if cleanupErr := errors.Join(stageErr, os.RemoveAll(tmp)); cleanupErr != nil {
		return Receipt{}, cleanupErr
	}
	hash, _, err := digest(m.stage())
	if err != nil {
		return Receipt{}, err
	}
	if err := syncDir(m.Dir); err != nil {
		return Receipt{}, err
	}
	return m.save(Receipt{Phase: prepared, Plan: p, Staged: hash})
}

func (m *machine) checkInput(p Plan) error {
	if !filepath.IsAbs(m.Snapshot) {
		return errors.New("pass the absolute path of the transferred snapshot")
	}
	if err := checkSidecars(m.Snapshot); err != nil {
		return err
	}
	hash, size, err := digest(m.Snapshot)
	if err != nil {
		return err
	}
	if hash != p.Snapshot || size != p.Bytes {
		return errors.New("snapshot does not match the signed source receipt")
	}
	return nil
}

func (m *machine) activate() (Receipt, error) {
	r := m.last
	if r.Phase != prepared || r.Plan.Target != m.self {
		return Receipt{}, blocked(r)
	}
	if err := m.In.validate(surrendered, r.Plan.Source.Key); err != nil {
		return Receipt{}, err
	}
	if !same(m.In.Plan, r.Plan) || m.In.Staged != r.Staged {
		return Receipt{}, errors.New("wrong surrender receipt")
	}
	if err := m.install(m.stage(), r.Staged); err != nil {
		return Receipt{}, err
	}
	r.Phase = active
	return m.save(r)
}
