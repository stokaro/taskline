package transfer

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// Bind registers a new server and checks existing authorities. A fresh
// server starts at epoch two, so its backups cannot double as
// standalone workspaces. Record the intent before upgrading epoch one.
// The caller holds the instance lock and has not published the store yet.
func (b Binding) Bind(ctx context.Context, dir, server string, store *sqlite.Store) error {
	info := store.Info()
	if !b.register && (server == "" || b.StoreID != "") {
		return b.Match(info)
	}
	if b.register {
		if info.StoreID != b.StoreID {
			return errors.New("registration belongs to a different store")
		}
	} else if info.AuthorityEpoch != 1 {
		return errors.New("missing server authority receipt")
	}
	key, err := privateKey(dir, "identity")
	if err != nil {
		return err
	}
	cmd := Command{Dir: dir, Server: server}
	m := machine{Command: cmd, key: key}
	r, err := load(dir)
	if err != nil {
		return err
	}
	if !b.register {
		id, idErr := ids.Random().NewUUID()
		if idErr != nil {
			return idErr
		}
		r = Receipt{Phase: registering, Plan: Plan{
			ID: id.String(), Epoch: 1, Target: Endpoint{Key: public(key), Server: server},
			Manifest: sqlite.Manifest{StoreID: info.StoreID},
		}}
		if _, saveErr := m.save(r); saveErr != nil {
			return saveErr
		}
	}
	if bindErr := store.RegisterServer(ctx); bindErr != nil {
		return bindErr
	}
	r.Phase = active
	_, err = m.save(r)
	return err
}

// The native outbox is replayed automatically on launch. Require it to be
// empty on both sides of any change to a local workspace's binding.
func checkOutbox(dir string) error {
	path := filepath.Join(dir, "app", "state.json")
	data, err := privfile.Read(path, 64<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var state struct {
		Outbox jsontext.Value `json:"outbox"`
	}
	var items []jsontext.Value
	if json.Unmarshal(data, &state) != nil || state.Outbox.Kind() != '[' || json.Unmarshal(state.Outbox, &items) != nil || len(items) != 0 {
		return errors.New("drain or quarantine the native outbox and stop the app before transferring")
	}
	return nil
}

func (m *machine) checkLocalQueue() error {
	if m.Server != "" {
		return nil
	}
	switch m.Action {
	case "freeze", "prepare", "surrender", "activate":
		return checkOutbox(m.Dir)
	default:
		return nil
	}
}

// Exists rejects lost active bindings before SQLite creates a new, empty store.
func (b Binding) Exists(dir string) error {
	if b.StoreID == "" {
		return nil
	}
	_, err := os.Lstat(filepath.Join(dir, StoreFile))
	return err
}
