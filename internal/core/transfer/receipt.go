// Package transfer moves one cold, single-owner store between a Mac
// and a server. The exchange consists of signed receipts and a separate
// snapshot. Only the two owners' local commands can change authority.
package transfer

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"path/filepath"
	"uuid"

	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

const (
	keyFile   = "transfer.key"
	stateFile = "transfer.json"
	// StoreFile is the live store or, for a frozen or retired authority, a fence.
	StoreFile    = "taskline.sqlite"
	receiptLimit = 1 << 20
)

const (
	registering = "registering"
	offered     = "offered"
	frozen      = "frozen"
	prepared    = "prepared"
	surrendered = "surrendered"
	active      = "active"
	aborted     = "aborted"
	canceled    = "canceled"
)

// Endpoint identifies an installation independently of how a receipt
// arrived. Server is empty at the local end.
type Endpoint struct {
	Key    string `json:"key"`
	Server string `json:"server,omitzero"`
}

// Plan binds the complete transfer to one destination-generated nonce.
type Plan struct {
	ID       string          `json:"id"`
	Source   Endpoint        `json:"source"`
	Target   Endpoint        `json:"target"`
	Epoch    int64           `json:"source_epoch,omitzero"`
	Snapshot string          `json:"snapshot_sha256,omitzero"`
	Bytes    int64           `json:"bytes,omitzero"`
	Manifest sqlite.Manifest `json:"manifest,omitzero"`
}

// Receipt is also the status reported after an interrupted operation.
// The prepared digest names the file after the new epoch and host fences.
type Receipt struct {
	Phase     string `json:"phase"`
	Plan      Plan   `json:"plan"`
	Staged    string `json:"prepared_sha256,omitzero"`
	Signature []byte `json:"signature,omitzero"`
}

func (r Receipt) unsigned() ([]byte, error) {
	value := r
	value.Signature = nil
	return json.Marshal(value, json.Deterministic(true))
}

func (r Receipt) validate(phase, key string) error {
	pub, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil || len(pub) != ed25519.PublicKeySize || r.Phase != phase || !validID(r.Plan.ID) {
		return errors.New("wrong transfer phase, identity or identifier")
	}
	data, err := r.unsigned()
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, data, r.Signature) {
		return errors.New("unverified transfer receipt")
	}
	return nil
}

// An ID also becomes part of a filename.
func validID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s
}

func write(dir, name string, b []byte) error {
	file, err := privfile.Stage(dir, name, b)
	if err != nil {
		return err
	}
	return file.Publish()
}

func privateKey(dir, action string) (ed25519.PrivateKey, error) {
	seed, err := privfile.Read(filepath.Join(dir, keyFile), ed25519.SeedSize)
	if action == "identity" && errors.Is(err, fs.ErrNotExist) {
		_, key, genErr := ed25519.GenerateKey(rand.Reader)
		if genErr != nil {
			return nil, genErr
		}
		return key, write(dir, keyFile, key.Seed())
	}
	if err != nil {
		return nil, err
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid authority key")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func public(key ed25519.PrivateKey) string {
	return base64.RawURLEncoding.EncodeToString(key[ed25519.SeedSize:])
}

// Read loads an exchanged receipt, with authentication at its point of use.
func Read(path string) (Receipt, error) {
	b, err := privfile.Read(path, receiptLimit)
	if err != nil {
		return Receipt{}, err
	}
	var r Receipt
	err = json.Unmarshal(b, &r, json.RejectUnknownMembers(true))
	return r, err
}

func load(dir string) (Receipt, error) {
	r, err := Read(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Receipt{}, nil
	}
	if err != nil {
		return Receipt{}, err
	}
	key, err := privateKey(dir, "read")
	if err != nil {
		return Receipt{}, err
	}
	return r, r.validate(r.Phase, public(key))
}

func (m *machine) save(r Receipt) (Receipt, error) {
	raw, err := r.unsigned()
	if err != nil {
		return Receipt{}, err
	}
	r.Signature = ed25519.Sign(m.key, raw)
	b, err := json.Marshal(r)
	if err != nil {
		return Receipt{}, err
	}
	if err := write(m.Dir, stateFile, b); err != nil {
		return Receipt{}, err
	}
	return r, nil
}
