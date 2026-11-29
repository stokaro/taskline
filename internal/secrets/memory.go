package secrets

import (
	"context"
	"sync"
)

// Memory is a [Store] in memory, for tests and for systems without a
// keychain. Its zero value is empty and ready to use, and it is safe for
// concurrent use.
type Memory struct {
	mu     sync.Mutex
	values map[Ref][]byte
}

var _ Store = (*Memory)(nil)

// Put stores a copy of v under ref.
func (m *Memory) Put(ctx context.Context, ref Ref, v Value) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkPut(ref, v); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[Ref][]byte{}
	}
	m.values[ref] = v.Reveal()
	return nil
}

// Get returns the value under ref.
func (m *Memory) Get(ctx context.Context, ref Ref) (Value, error) {
	if err := ctx.Err(); err != nil {
		return Value{}, err
	}
	if err := checkRef(ref); err != nil {
		return Value{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.values[ref]
	if !ok {
		return Value{}, ErrNotFound
	}
	return NewValue(b), nil
}

// Delete removes the value under ref.
func (m *Memory) Delete(ctx context.Context, ref Ref) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkRef(ref); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, ref)
	return nil
}
