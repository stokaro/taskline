package contract

import (
	"errors"
	"strconv"

	"github.com/stokaro/taskline/internal/domain"
)

// Registry holds the adapters of a core by the engine they are and the
// provider they read. The core's wiring fills it once at start; after
// that it is only read, so it is safe for concurrent use.
type Registry struct{ adapters map[registryKey]Adapter }

type registryKey struct {
	engine   domain.AcquisitionEngine
	provider string
}

// NewRegistry returns a registry of the adapters. It refuses an adapter
// whose manifest breaks the contract ([Manifest.Check]) and a second
// adapter for an engine and provider that one already serves: which
// adapter reads a source is decided by the connection's provider and its
// profile's engine alone, never by the order of registration.
func NewRegistry(adapters ...Adapter) (*Registry, error) {
	r := &Registry{adapters: make(map[registryKey]Adapter, len(adapters))}
	for i, a := range adapters {
		if a == nil {
			return nil, errors.New("adapter " + strconv.Itoa(i) + " is nil")
		}
		m := a.Manifest()
		if err := m.Check(); err != nil {
			return nil, errors.New("adapter " + strconv.Itoa(i) + ": " + err.Error())
		}
		for _, p := range m.Providers {
			key := registryKey{engine: m.Engine, provider: p}
			if _, taken := r.adapters[key]; taken {
				return nil, errors.New("two adapters read the provider " + p + " through the engine " + string(m.Engine))
			}
			r.adapters[key] = a
		}
	}
	return r, nil
}

// Adapter returns the adapter that reads the provider through the engine,
// and whether there is one. A nil registry has none.
func (r *Registry) Adapter(engine domain.AcquisitionEngine, provider string) (Adapter, bool) {
	if r == nil {
		return nil, false
	}
	a, ok := r.adapters[registryKey{engine: engine, provider: provider}]
	return a, ok
}
