package contract_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// reader is an adapter with the manifest and nothing to read.
type reader struct{ m contract.Manifest }

func (r *reader) Manifest() contract.Manifest { return r.m }

func (*reader) URLPrefixes(contract.Source) []string { return nil }

func (*reader) Acquire(context.Context, contract.Request) (contract.Page, error) {
	return contract.Page{}, nil
}

func serving(engine domain.AcquisitionEngine, providers ...string) *reader {
	m := manifest()
	m.Engine, m.Providers, m.ModelBacked = engine, providers, true
	return &reader{m: m}
}

func TestRegistry(t *testing.T) {
	t.Parallel()
	api, cli := serving(domain.EngineAPI, "github", "gmail"), serving(domain.EngineAgentCLI, "github", "slack")
	r, err := contract.NewRegistry(api, cli)
	qt.Assert(t, err, qt.IsNil)
	for _, tc := range []struct {
		engine   domain.AcquisitionEngine
		provider string
		want     contract.Adapter
	}{
		{domain.EngineAPI, "github", api},
		{domain.EngineAPI, "gmail", api},
		{domain.EngineAgentCLI, "github", cli},
		{domain.EngineAgentCLI, "slack", cli},
	} {
		got, ok := r.Adapter(tc.engine, tc.provider)
		qt.Assert(t, ok, qt.IsTrue)
		qt.Assert(t, got, qt.Equals, tc.want)
	}
	// Nothing is substituted: another engine or provider has no adapter.
	for _, tc := range []struct {
		engine   domain.AcquisitionEngine
		provider string
	}{{domain.EngineAPI, "slack"}, {domain.EngineMCP, "github"}, {domain.EngineAgentCLI, "gmail"}, {"", ""}} {
		got, ok := r.Adapter(tc.engine, tc.provider)
		qt.Assert(t, ok, qt.IsFalse)
		qt.Assert(t, got, qt.IsNil)
	}
	var none *contract.Registry
	_, ok := none.Adapter(domain.EngineAPI, "github")
	qt.Assert(t, ok, qt.IsFalse)
	empty, err := contract.NewRegistry()
	qt.Assert(t, err, qt.IsNil)
	_, ok = empty.Adapter(domain.EngineAPI, "github")
	qt.Assert(t, ok, qt.IsFalse)
}

func TestRegistryRefuses(t *testing.T) {
	t.Parallel()
	_, err := contract.NewRegistry(serving(domain.EngineAPI, "github"), serving(domain.EngineAPI, "gmail", "github"))
	qt.Assert(t, err, qt.ErrorMatches, "two adapters read the provider github through the engine api")
	_, err = contract.NewRegistry(serving(domain.EngineAPI, "github"), nil)
	qt.Assert(t, err, qt.ErrorMatches, "adapter 1 is nil")
	_, err = contract.NewRegistry(serving(domain.EngineAPI, "github"), &reader{})
	qt.Assert(t, err, qt.ErrorMatches, `adapter 1: unknown acquisition engine ""`)
}
