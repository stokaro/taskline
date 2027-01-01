// Package mcpaccess manages owner-configured MCP sessions and their local
// permissions. Only the core wires this package to connector secrets.
package mcpaccess

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strconv"
	"sync"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	partSize = 16 << 10
	maxParts = 32
)

var (
	// ErrUnconfigured indicates a connection without a managed MCP profile.
	ErrUnconfigured = errors.New("no local MCP connection")
	// ErrChanged fences work started before an edit or a disconnection.
	ErrChanged = errors.New("MCP connection changed")
	errStorage = errors.New("could not load or store private MCP state")
)

// Manager is shared by the scheduler, local commands and inference.
// The lock serializes short private-store transactions only. A blocked
// server cannot prevent the owner from disconnecting or narrowing access.
type Manager struct {
	mu            sync.Mutex
	refresh       sync.Mutex
	httpTransport http.RoundTripper
	keys          contract.SecretStore
}

// New uses the core's connector-only view of SecretStore.
func New(keys contract.SecretStore) *Manager {
	return &Manager{keys: keys, httpTransport: http.DefaultTransport}
}

type location struct {
	Slot  int `json:"slot"`
	Parts int `json:"parts"`
}

type record struct {
	id domain.SourceConnectionID
	location
	state
}

func (l location) ref(id domain.SourceConnectionID, index int) (string, error) {
	return contract.SecretRef(id, "mcp_"+strconv.Itoa(l.Slot)+"_"+strconv.Itoa(index))
}

// Each state is private to one opaque source connection ID. Active
// storage never points into the slot being written. Publish the pointer
// last so a crash cannot turn a previous write restriction into a read.
func (m *Manager) load(ctx context.Context, id domain.SourceConnectionID) (*record, error) {
	r := &record{id: id}
	head, err := contract.SecretRef(id, "mcp")
	if err != nil {
		return nil, err
	}
	data, err := m.keys.Get(ctx, head)
	if errors.Is(err, contract.ErrSecretNotFound) {
		return r, ErrUnconfigured
	}
	if err != nil || json.Unmarshal(data, &r.location) != nil || !r.valid() {
		return nil, errStorage
	}
	var raw []byte
	for i := range r.Parts {
		ref, refErr := r.ref(id, i)
		if refErr != nil {
			return nil, refErr
		}
		part, readErr := m.keys.Get(ctx, ref)
		if readErr != nil || len(part) == 0 {
			return nil, errStorage
		}
		raw = append(raw, part...)
	}
	if json.Unmarshal(raw, &r.state, json.RejectUnknownMembers(true)) != nil || r.Generation == "" {
		return nil, errStorage
	}
	return r, nil
}

func (l location) valid() bool {
	return (l.Slot == 0 || l.Slot == 1) && l.Parts >= 1 && l.Parts <= maxParts
}

func (m *Manager) save(ctx context.Context, r *record) error {
	data, err := json.Marshal(r.state, json.Deterministic(true))
	if err != nil || len(data) > partSize*maxParts {
		return errStorage
	}
	next := location{Slot: 1 - r.Slot, Parts: (len(data) + partSize - 1) / partSize}
	for i := range next.Parts {
		ref, refErr := next.ref(r.id, i)
		if refErr != nil {
			return refErr
		}
		part := data[i*partSize : min(len(data), (i+1)*partSize)]
		if writeErr := m.keys.Put(ctx, ref, part); writeErr != nil {
			return errStorage
		}
	}
	head, err := contract.SecretRef(r.id, "mcp")
	if err != nil {
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil || m.keys.Put(ctx, head, raw) != nil {
		return errStorage
	}
	old := r.location
	r.location = next
	return m.clearParts(ctx, r.id, old, next)
}

func (m *Manager) clearParts(ctx context.Context, id domain.SourceConnectionID, l, active location) error {
	for i := range l.Parts {
		if l.Slot == active.Slot && i < active.Parts {
			continue
		}
		ref, err := l.ref(id, i)
		if err != nil {
			return err
		}
		if deleteErr := m.keys.Delete(ctx, ref); deleteErr != nil {
			return errStorage
		}
	}
	return nil
}
