// Package replica runs an offline projection of a single-owner server.
// The signed authority stays on the server. An immutable snapshot, its
// cursor and an ordered proposal log reconstruct the local view.
package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/transport/remote"
)

const (
	file     = "replica.json"
	maxQueue = 2048
	maxState = 64 << 20
	pending  = "pending"
	sent     = "sent_unknown"
	conflict = "conflict"
	accepted = "acknowledged"
	denied   = "authorization_lost"
)

// Peer is the owner API, supplied by the core from a Keychain grant.
type Peer interface {
	Hello(ctx context.Context) (remote.Hello, error)
	Call(ctx context.Context, h remote.Hello, cmd remote.Command) (jsontext.Value, error)
	Download(ctx context.Context, h remote.Hello, w io.Writer) (int64, error)
}

// Config names a cache directory, independent of all local data paths.
type Config struct {
	Dir, Origin, BuildID string
	Clock                clock.Clock
	Peer                 Peer
	Enroll               func(context.Context) error
}

type proposal struct {
	Inferred   int64          `json:"inferred,omitzero"`
	Shown      []exposure     `json:"shown,omitzero"`
	Dependent  bool           `json:"dependent,omitzero"`
	Current    jsontext.Value `json:"-"`
	Key        string         `json:"key"`
	Command    remote.Command `json:"command"`
	Base       jsontext.Value `json:"base,omitzero"`
	Phase      string         `json:"phase"`
	Reason     string         `json:"reason,omitzero"`
	Supersedes string         `json:"supersedes,omitzero"`
}

type journal struct {
	Inferred  map[string]int64 `json:"inferred,omitzero"`
	Seen      []exposure       `json:"seen,omitzero"`
	Refresh   bool             `json:"refresh,omitzero"`
	Origin    string           `json:"origin"`
	Server    string           `json:"server"`
	Epoch     int64            `json:"epoch"`
	Workspace string           `json:"workspace"`
	Store     string           `json:"store"`
	Snapshot  string           `json:"snapshot"`
	Cursor    string           `json:"cursor"`
	Seq       int64            `json:"seq"`
	LastSync  time.Time        `json:"last_sync,omitzero"`
	Stop      string           `json:"stop,omitzero"`
	Queue     []proposal       `json:"queue"`
}

// Engine serializes projection changes and publishes a new immutable
// snapshot only after its complete verification and queue reconstruction.
type Engine struct {
	cfg     Config
	ws      domain.WorkspaceID
	syncMu  sync.Mutex
	mu      sync.Mutex
	state   journal
	view    *projection
	offline bool
	failed  bool
	wake    chan struct{}
}

func read(dir string) (journal, error) {
	b, err := privfile.Read(filepath.Join(dir, file), maxState)
	if err != nil {
		return journal{}, err
	}
	var j journal
	if decodeErr := json.Unmarshal(b, &j, json.RejectUnknownMembers(true)); decodeErr != nil {
		return journal{}, decodeErr
	}
	if !validQueue(j) ||
		j.Server == "" || j.Origin == "" || j.Store == "" || j.Epoch < 1 || j.Workspace == "" || j.Cursor == "" || j.Seq < 0 ||
		(j.Stop != denied && (!strings.HasPrefix(j.Snapshot, "snapshot-") || filepath.Base(j.Snapshot) != j.Snapshot)) {
		return journal{}, errors.New("invalid replica journal")
	}
	return j, nil
}

// Origin detects a configured replica. Corrupt state never falls back to
// creating a writable local authority.
func Origin(dir string) (string, error) {
	j, err := read(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return j.Origin, err
}

// Leave room for remote conflict details and receipts even when new
// commands have filled the offline queue.
func fitsJournal(size, previous, next int) bool {
	limit := maxState
	if next > previous {
		limit -= 4 << 20
	}
	return size <= limit
}

func (e *Engine) save(next journal) error {
	if e.failed {
		return errors.New("device queue unavailable")
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if !fitsJournal(len(b), len(e.state.Queue), len(next.Queue)) {
		return errors.New("device queue is full")
	}
	staged, err := privfile.Stage(e.cfg.Dir, file, b)
	if err != nil {
		return err
	}
	if publishErr := staged.Publish(); publishErr != nil {
		e.failed = true
		return publishErr
	}
	e.state = next
	return nil
}

// Open restores the last durable view without waiting for network access.
func Open(ctx context.Context, cfg Config) (*Engine, error) {
	j, err := read(cfg.Dir)
	if err != nil {
		return nil, err
	}
	if j.Origin != cfg.Origin {
		return nil, remote.ErrAuthority
	}
	if cleanErr := cleanCache(cfg.Dir, j.Snapshot); cleanErr != nil {
		return nil, cleanErr
	}
	if _, markErr := os.Lstat(filepath.Join(cfg.Dir, "replica.revoked")); j.Stop == denied || !errors.Is(markErr, os.ErrNotExist) {
		return nil, remote.ErrAccess
	}
	ws, err := domain.ParseWorkspaceID(j.Workspace)
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, ws: ws, state: j, offline: true, wake: make(chan struct{}, 1)}
	if buildErr := e.rebuild(ctx, j); buildErr != nil {
		return nil, buildErr
	}
	return e, nil
}

// Connect bootstraps a new, empty cache under the instance lock. The
// operator pins the server ID independently of the bearer credential.
func Connect(ctx context.Context, cfg Config, server string) (result *Engine, err error) {
	if server == "" || cfg.Peer == nil {
		return nil, remote.ErrAuthority
	}
	fence, err := prepare(cfg.Dir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, fence.Discard()) }()
	h, err := cfg.Peer.Hello(ctx)
	if err != nil {
		return nil, err
	}
	if len(h.Core.Workspaces) != 1 || !h.Write || h.ServerID != server || h.Epoch < 1 {
		return nil, remote.ErrAuthority
	}
	j := journal{Origin: cfg.Origin, Server: server, Store: h.Core.Store.StoreID, Workspace: h.Core.Workspaces[0].ID, Epoch: h.Epoch}
	ws, err := domain.ParseWorkspaceID(j.Workspace)
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, ws: ws, state: j, offline: true, wake: make(chan struct{}, 1)}
	if cfg.Enroll != nil {
		if err := cfg.Enroll(ctx); err != nil {
			return nil, err
		}
	}
	if err := fence.Publish(); err != nil {
		return nil, err
	}
	if err := os.Mkdir(cacheDir(cfg.Dir), privfile.DirMode); err != nil {
		return nil, err
	}
	if err := e.Sync(ctx); err != nil {
		return nil, errors.Join(err, e.Close())
	}
	return e, nil
}

// Workspace is immutable for the life of a cache.
func (e *Engine) Workspace() domain.WorkspaceID { return e.ws }

// Close releases the disposable projection. The queue survives a crash.
func (e *Engine) Close() error {
	e.syncMu.Lock()
	defer e.syncMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closeView()
}

func (e *Engine) closeView() error {
	if e.view == nil {
		return nil
	}
	old := e.view
	e.view = nil
	return old.close()
}

func cacheDir(dir string) string { return filepath.Join(dir, ".replica-data") }

// Only this private directory holds expendable files. A crash can strand
// both a projection and a downloaded snapshot before journal publication.
func cleanCache(dir, keep string) error {
	root := cacheDir(dir)
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != privfile.DirMode {
		return privfile.ErrInsecure
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != keep {
			if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
				return err
			}
		} else if !entry.Type().IsRegular() {
			return privfile.ErrInsecure
		}
	}
	return nil
}

func prepare(dir string) (*privfile.Staged, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() != "core.lock" {
			return nil, errors.New("choose a new replica directory")
		}
	}
	return privfile.Stage(dir, "taskline.sqlite", []byte("Taskline device cache. Never a writable workspace.\n"))
}
