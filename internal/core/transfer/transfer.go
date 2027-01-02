package transfer

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/storage/engine"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// Command runs under the same lock as serve and restore. Peer is confirmed
// independently by the operator at offer and freeze, never learned from In.
type Command struct {
	Dir, Server, BuildID   string
	Action, Peer, Snapshot string
	In                     Receipt
}

type machine struct {
	Command
	key  ed25519.PrivateKey
	self Endpoint
	last Receipt
}

func (m *machine) file(name string) string { return filepath.Join(m.Dir, name) }

func (m *machine) opts(path string) sqlite.Options {
	return sqlite.Options{Path: path, BuildID: m.BuildID, Clock: clock.Real{}, IDs: ids.Random()}
}

// Run returns an endpoint, a receipt or a preflight inventory. Repeating
// status after a lost response returns the committed receipt.
func (c Command) Run(ctx context.Context) (result any, err error) {
	if !filepath.IsAbs(c.Dir) {
		return nil, errors.New("use an absolute workspace directory")
	}
	if mkdirErr := os.MkdirAll(c.Dir, privfile.DirMode); mkdirErr != nil {
		return nil, mkdirErr
	}
	dir, err := os.Lstat(c.Dir)
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("workspace directory must be private")
	}
	lock, err := runtime.TryLock(filepath.Join(c.Dir, runtime.LockName))
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	if engineErr := engine.RequireSQLite(c.Dir); engineErr != nil {
		return nil, engineErr
	}
	m := machine{Command: c}
	m.last, err = load(c.Dir)
	if err != nil {
		return nil, err
	}
	m.key, err = privateKey(c.Dir, c.Action)
	if err != nil {
		return nil, err
	}
	m.self = Endpoint{Key: public(m.key), Server: c.Server}
	if queueErr := m.checkLocalQueue(); queueErr != nil {
		return nil, queueErr
	}
	return m.apply(ctx)
}

func (m *machine) apply(ctx context.Context) (any, error) {
	switch m.Action {
	case "identity":
		return m.self, nil
	case "status":
		return m.last, nil
	case "inspect":
		return m.inspect(ctx)
	case "offer":
		return m.offer()
	case "freeze":
		return m.freeze(ctx)
	case "prepare":
		return m.prepare(ctx)
	case "surrender":
		return m.surrender()
	case "activate":
		return m.activate()
	case "abort":
		return m.abort()
	case "cancel":
		return m.cancel()
	default:
		return nil, errors.New("expected identity, inspect, status, offer, freeze, prepare, surrender, activate, abort or cancel")
	}
}

func (m *machine) offer() (Receipt, error) {
	peer, err := base64.RawURLEncoding.DecodeString(m.Peer)
	if err != nil || len(peer) != ed25519.PublicKeySize || m.Peer == m.self.Key {
		return Receipt{}, errors.New("confirm the source public key")
	}
	if m.last.Phase != "" && m.last.Phase != surrendered && m.last.Phase != canceled {
		return Receipt{}, blocked(m.last)
	}
	path := m.file(StoreFile)
	if !isFence(path) {
		if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
			return Receipt{}, errors.New("destination already has a database")
		}
		if journalErr := checkSidecars(path); journalErr != nil {
			return Receipt{}, journalErr
		}
		if fenceErr := write(m.Dir, StoreFile, fence()); fenceErr != nil {
			return Receipt{}, fenceErr
		}
	}
	id, err := ids.Random().NewUUID()
	if err != nil {
		return Receipt{}, err
	}
	return m.save(Receipt{Phase: offered, Plan: Plan{ID: id.String(), Source: Endpoint{Key: m.Peer}, Target: m.self}})
}

// A prepared target may be discarded only with signed evidence of an abort.
// A source can never issue that evidence after signing its surrender.
func (m *machine) cancel() (Receipt, error) {
	r := m.last
	if r.Plan.Target != m.self {
		return Receipt{}, blocked(r)
	}
	switch r.Phase {
	case offered:
	case prepared:
		if err := m.In.validate(aborted, r.Plan.Source.Key); err != nil || !same(m.In.Plan, r.Plan) {
			return Receipt{}, errors.New("need source abort receipt")
		}
		if err := os.Remove(m.stage()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Receipt{}, err
		}
	default:
		return Receipt{}, blocked(r)
	}
	r.Phase = canceled
	return m.save(r)
}

func same(a, b Plan) bool {
	return a.ID == b.ID && a.Source == b.Source && a.Target == b.Target && a.Epoch == b.Epoch &&
		a.Bytes == b.Bytes && a.Snapshot == b.Snapshot &&
		a.Manifest.StoreID == b.Manifest.StoreID && a.Manifest.SchemaVersion == b.Manifest.SchemaVersion &&
		maps.Equal(a.Manifest.ChangeSeqs, b.Manifest.ChangeSeqs) &&
		maps.Equal(a.Manifest.Tables, b.Manifest.Tables)
}

func blocked(r Receipt) error {
	return fmt.Errorf("authority transfer %s is %q; check transfer status", r.Plan.ID, r.Phase)
}

// Binding is the only identity that may serve the installation.
type Binding struct {
	register bool
	StoreID  string
	Epoch    int64
}

// Guard must run under the instance lock before starting a writer.
func Guard(dir, server string) (Binding, error) {
	r, err := load(dir)
	if err != nil {
		return Binding{}, err
	}
	switch r.Phase {
	case "":
		return Binding{}, nil
	case registering, active:
		if r.Plan.Target.Server == server {
			return Binding{StoreID: r.Plan.Manifest.StoreID, Epoch: r.Plan.Epoch + 1, register: r.Phase == registering}, nil
		}
	case aborted:
		if r.Plan.Source.Server == server {
			return Binding{StoreID: r.Plan.Manifest.StoreID, Epoch: r.Plan.Epoch}, nil
		}
	}
	return Binding{}, blocked(r)
}

// Match prevents an older copy from being opened under an activated binding.
func (b Binding) Match(info sqlite.Info) error {
	if b.register || (b.StoreID == "" && info.AuthorityEpoch > 1) ||
		(b.StoreID != "" && (b.StoreID != info.StoreID || b.Epoch != info.AuthorityEpoch)) {
		return errors.New("wrong workspace authority; check transfer status")
	}
	return nil
}
