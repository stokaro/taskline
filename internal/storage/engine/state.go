// Package engine selects the server repository and coordinates offline
// conversion under the same workspace lock used by the command writer.
package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/storage/postgres"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

const (
	journal   = "storage-engine.json"
	local     = "sqlite"
	prepared  = "prepared"
	switching = "switching"
	active    = "postgres"
	returning = "returning"
)

var (
	errInvalid = errors.New("invalid storage conversion checkpoint")
	errTarget  = errors.New("cannot verify the PostgreSQL target and its installation")
	errState   = errors.New("storage conversion requires an offline registered server in the expected phase")
	token      = regexp.MustCompile(`^[A-Z2-7]{26}$`)
)

// Report contains no host, role, connection parameters or provider data.
type Report struct {
	Phase  string `json:"phase"`
	Backup string `json:"backup,omitempty"`
}

type state struct {
	Recovery string `json:"recovery,omitempty"`
	Phase    string `json:"phase"`
	ID       string `json:"id"`
	Server   string `json:"server"`
	Store    string `json:"store"`
	Epoch    int64  `json:"epoch"`
	Config   string `json:"configuration"`
	Hash     string `json:"image_sha256"`
	Data     string `json:"canonical_sha256"`
}

func (s state) backup() string { return "before-postgres-" + s.ID + ".sqlite" }
func (s state) image() string  { return "from-postgres-" + s.Recovery + ".sqlite" }

func (s state) matches(info sqlite.Info) bool {
	return info.StoreID == s.Store && info.AuthorityEpoch == s.Epoch
}

func (s state) save(dir string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return publish(dir, journal, data)
}

func publish(dir, name string, data []byte) error {
	tmp, err := privfile.Stage(dir, name, data)
	if err != nil {
		return err
	}
	return errors.Join(tmp.Publish(), tmp.Discard())
}

func load(dir string) (state, error) {
	data, err := privfile.Read(filepath.Join(dir, journal), 8192)
	if errors.Is(err, fs.ErrNotExist) {
		return state{Phase: local}, nil
	}
	var s state
	if err != nil || json.Unmarshal(data, &s, json.RejectUnknownMembers(true)) != nil || !token.MatchString(s.ID) ||
		s.Server == "" || s.Store == "" || s.Epoch < 2 || !filepath.IsAbs(s.Config) || len(s.Hash) != 64 || len(s.Data) != 64 {
		return state{}, errInvalid
	}
	if s.Phase == returning && !token.MatchString(s.Recovery) {
		return state{}, errInvalid
	}
	switch s.Phase {
	case prepared, switching, active, returning:
		return s, nil
	default:
		return state{}, errInvalid
	}
}

func (s state) credentials() (postgres.Config, error) {
	data, err := privfile.Read(s.Config, 16384)
	var cfg postgres.Config
	if err != nil || json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) != nil {
		return cfg, errTarget
	}
	return cfg, nil
}

func (s state) database(ctx context.Context, opts sqlite.Options) (*sqlite.Store, error) {
	cfg, err := s.credentials()
	if err != nil {
		return nil, err
	}
	db, err := sqlite.OpenPostgres(ctx, opts, cfg, s.ID)
	if err != nil {
		return nil, errTarget
	}
	if !s.matches(db.Info()) {
		return nil, errors.Join(errTarget, db.Close())
	}
	return db, nil
}

// RequireSQLite prevents restore or authority movement across an engine
// change. An engine conversion does not transfer the authority.
func RequireSQLite(dir string) error {
	_, err := os.Lstat(filepath.Join(dir, journal))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return errState
}

// Open never falls back to an old SQLite image on a server connection error.
func Open(ctx context.Context, opts sqlite.Options, server string) (*sqlite.Store, error) {
	dir := filepath.Dir(opts.Path)
	if requireErr := RequireSQLite(dir); requireErr == nil {
		return sqlite.Open(ctx, opts)
	}
	s, err := load(dir)
	if err != nil {
		return nil, err
	}
	if s.Phase != active || server != s.Server || !isFence(opts.Path) {
		return nil, errState
	}
	return s.database(ctx, opts)
}

func fence() []byte {
	return bytes.Repeat([]byte("Taskline working database moved to PostgreSQL.\n"), 32)
}

func isFence(path string) bool {
	b, err := privfile.Read(path, 4096)
	return err == nil && bytes.Equal(b, fence())
}

func digest(path string) (string, error) {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(h, file)
	return hex.EncodeToString(h.Sum(nil)), errors.Join(err, file.Close())
}

func newState(server, store string, epoch int64, config string) state {
	return state{Phase: prepared, Server: server, Store: store, Epoch: epoch, Config: config, ID: rand.Text()}
}
