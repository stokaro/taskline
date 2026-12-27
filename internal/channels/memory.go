package channels

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/go-extras/errx"
)

// MemorySecrets is a [SecretStore] that keeps its secrets in memory. It
// serves tests and a core that runs without a keychain; nothing it holds
// outlives the process.
type MemorySecrets struct {
	mu     sync.Mutex
	values map[string][]byte
	// Unavailable, when set, makes every call fail as a store that
	// cannot be reached does.
	Unavailable bool
}

// NewMemorySecrets returns an empty store.
func NewMemorySecrets() *MemorySecrets { return &MemorySecrets{values: map[string][]byte{}} }

func (m *MemorySecrets) check(ref string) error {
	if m.Unavailable {
		return errx.Classify(errors.New("the secret store cannot be reached"), ErrSecretUnavailable)
	}
	if ref == "" || len(ref) > MaxSecretRef {
		return errors.New("the secret reference is empty or too long")
	}
	return nil
}

// Put stores a copy of value under ref.
func (m *MemorySecrets) Put(_ context.Context, ref string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(ref); err != nil {
		return err
	}
	if len(value) > MaxSecretValue {
		return errors.New("the secret is longer than a secret store keeps")
	}
	m.values[ref] = slices.Clone(value)
	return nil
}

// Get returns a copy of the value under ref.
func (m *MemorySecrets) Get(_ context.Context, ref string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(ref); err != nil {
		return nil, err
	}
	v, ok := m.values[ref]
	if !ok {
		return nil, errx.Classify(errors.New("no secret is stored under the reference"), ErrSecretNotFound)
	}
	return slices.Clone(v), nil
}

// Delete removes the value under ref, if there is one.
func (m *MemorySecrets) Delete(_ context.Context, ref string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(ref); err != nil {
		return err
	}
	delete(m.values, ref)
	return nil
}

// Refs returns the references that hold a secret, sorted.
func (m *MemorySecrets) Refs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.values))
	for ref := range m.values {
		out = append(out, ref)
	}
	slices.Sort(out)
	return out
}
