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

// Start verifies a live installation or records the intent to create
// a fresh server before SQLite can create the first file. A server never
// adopts an unrelated database found in an unregistered directory.
func Start(dir, server string) (Binding, error) {
	b, err := Guard(dir, server)
	if err != nil {
		return Binding{}, err
	}
	if b.StoreID != "" {
		_, err = os.Lstat(filepath.Join(dir, StoreFile))
		return b, err
	}
	if server == "" || b.register {
		return b, nil
	}
	path := filepath.Join(dir, StoreFile)
	if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
		return Binding{}, errors.New("unregistered database; use a signed authority transfer")
	}
	if sideErr := checkSidecars(path); sideErr != nil {
		return Binding{}, sideErr
	}
	key, err := privateKey(dir, "identity")
	if err != nil {
		return Binding{}, err
	}
	id, err := ids.Random().NewUUID()
	if err != nil {
		return Binding{}, err
	}
	cmd := Command{Dir: dir, Server: server}
	m := machine{Command: cmd, key: key}
	_, err = m.save(Receipt{Phase: registering, Plan: Plan{ID: id.String(), Epoch: 1, Target: Endpoint{Key: public(key), Server: server}}})
	return Binding{register: true}, err
}

// Bind completes registration under the instance lock or checks the
// existing authority. A server's backups cannot double as local stores.
func (b Binding) Bind(ctx context.Context, dir, server string, store *sqlite.Store) error {
	if !b.register {
		return b.Match(store.Info())
	}
	key, err := privateKey(dir, "read")
	if err != nil {
		return err
	}
	cmd := Command{Dir: dir, Server: server}
	m := machine{Command: cmd, key: key}
	r, err := load(dir)
	if err != nil {
		return err
	}
	if r.Phase != registering || r.Plan.Target.Server != server {
		return blocked(r)
	}
	if bindErr := store.RegisterServer(ctx); bindErr != nil {
		return bindErr
	}
	r.Phase = active
	r.Plan.Manifest.StoreID = store.Info().StoreID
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
