package contract_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func manifest() contract.Manifest {
	return contract.Manifest{
		Engine: domain.EngineAPI, Providers: []string{"tracker"},
		Capabilities: []domain.AcquisitionCapability{domain.CapabilityDelta, domain.CapabilitySearch},
		Exhaustive:   []domain.AcquisitionCapability{domain.CapabilityDelta}, MaxPage: 100,
	}
}

func TestManifestCheck(t *testing.T) {
	t.Parallel()
	qt.Assert(t, manifest().Check(), qt.IsNil)
	for name, tc := range map[string]struct {
		change func(*contract.Manifest)
		want   string
	}{
		"unknown engine":   {func(m *contract.Manifest) { m.Engine = "carrier_pigeon" }, `unknown acquisition engine "carrier_pigeon"`},
		"no provider":      {func(m *contract.Manifest) { m.Providers = nil }, "names no provider"},
		"invalid provider": {func(m *contract.Manifest) { m.Providers = []string{"Git Hub"} }, `the provider "Git Hub"`},
		"empty provider":   {func(m *contract.Manifest) { m.Providers = []string{""} }, `the provider ""`},
		"long provider": {
			func(m *contract.Manifest) { m.Providers = []string{strings.Repeat("a", domain.MaxProviderLength+1)} }, "the provider",
		},
		"no capability": {func(m *contract.Manifest) { m.Capabilities = nil; m.Exhaustive = nil }, "names no capability"},
		"unknown capability": {
			func(m *contract.Manifest) { m.Capabilities = append(m.Capabilities, "telepathy") },
			`a capability the contract does not know: "telepathy"`,
		},
		"capability twice": {
			func(m *contract.Manifest) { m.Capabilities = append(m.Capabilities, domain.CapabilityDelta) }, "the capability delta twice",
		},
		"exhaustive without the capability": {
			func(m *contract.Manifest) { m.Exhaustive = []domain.AcquisitionCapability{domain.CapabilityFullScan} },
			`an exhaustive capability the adapter does not implement: "full_scan"`,
		},
		"exhaustive twice": {
			func(m *contract.Manifest) {
				m.Exhaustive = []domain.AcquisitionCapability{domain.CapabilityDelta, domain.CapabilityDelta}
			},
			"the capability delta twice",
		},
		"CLI that runs no model": {func(m *contract.Manifest) { m.Engine = domain.EngineAgentCLI }, "run a model"},
		"model-assisted without a model": {
			func(m *contract.Manifest) {
				m.Capabilities = []domain.AcquisitionCapability{domain.CapabilityModelAssisted}
				m.Exhaustive = nil
			},
			"run a model",
		},
		"no page":        {func(m *contract.Manifest) { m.MaxPage = 0 }, "the largest page 0"},
		"page too large": {func(m *contract.Manifest) { m.MaxPage = contract.MaxPageItems + 1 }, "the largest page 501"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := manifest()
			tc.change(&m)
			qt.Assert(t, m.Check(), qt.ErrorMatches, ".*"+tc.want+".*")
		})
	}
}

func TestManifestAcceptsEveryEngineAndTheLimits(t *testing.T) {
	t.Parallel()
	for _, e := range domain.AcquisitionEngines() {
		m := manifest()
		m.Engine, m.ModelBacked = e, true
		qt.Assert(t, m.Check(), qt.IsNil, qt.Commentf("engine %s", e))
	}
	m := manifest()
	m.Providers = []string{strings.Repeat("a", domain.MaxProviderLength), "x_9"}
	m.MaxPage = contract.MaxPageItems
	qt.Assert(t, m.Check(), qt.IsNil)
	m.MaxPage = 1
	qt.Assert(t, m.Check(), qt.IsNil)
	cli := contract.Manifest{
		Engine: domain.EngineAgentCLI, Providers: []string{"slack"}, ModelBacked: true, MaxPage: 1,
		Capabilities: []domain.AcquisitionCapability{domain.CapabilityModelAssisted},
	}
	qt.Assert(t, cli.Check(), qt.IsNil)
}

func TestManifestQueries(t *testing.T) {
	t.Parallel()
	m := manifest()
	qt.Assert(t, m.Enumerates(domain.CapabilityDelta), qt.IsTrue)
	qt.Assert(t, m.Enumerates(domain.CapabilitySearch), qt.IsFalse)
	qt.Assert(t, m.Serves("tracker"), qt.IsTrue)
	qt.Assert(t, m.Serves("other"), qt.IsFalse)
}

// Coverage is complete only for a scan through a capability that
// enumerates, with nothing cut short and nothing left out: a selective
// search never claims to have covered its scope.
func TestScanCoverage(t *testing.T) {
	t.Parallel()
	m := manifest()
	for name, tc := range map[string]struct {
		capability domain.AcquisitionCapability
		summary    contract.ScanSummary
		want       contract.Coverage
	}{
		"enumerating and whole": {domain.CapabilityDelta, contract.ScanSummary{}, contract.CoverageComplete},
		"selective search":      {domain.CapabilitySearch, contract.ScanSummary{}, contract.CoveragePartial},
		"truncated":             {domain.CapabilityDelta, contract.ScanSummary{Truncated: true}, contract.CoveragePartial},
		"one hole":              {domain.CapabilityDelta, contract.ScanSummary{Holes: 1}, contract.CoveragePartial},
		"not a capability":      {domain.CapabilityFullScan, contract.ScanSummary{}, contract.CoveragePartial},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			qt.Assert(t, m.ScanCoverage(tc.capability, tc.summary), qt.Equals, tc.want)
		})
	}
	qt.Assert(t, contract.Coverages(), qt.DeepEquals, []contract.Coverage{"complete_for_scope", "partial", "blocked", "unknown"})
}

func TestRequestCheck(t *testing.T) {
	t.Parallel()
	qt.Assert(t, request(t).Check(), qt.IsNil)
	for name, tc := range map[string]struct {
		change func(*contract.Request)
		want   string
	}{
		"no connection": {func(r *contract.Request) { r.Source.Connection = domain.SourceConnectionID{} }, "names no source"},
		"no provider":   {func(r *contract.Request) { r.Source.Provider = "" }, "names no source"},
		"no account":    {func(r *contract.Request) { r.Source.Account = "" }, "names no source"},
		"no resource":   {func(r *contract.Request) { r.Source.Resource = "" }, "names no source"},
		"no limit":      {func(r *contract.Request) { r.Limit = 0 }, "the page limit 0"},
		"limit too big": {func(r *contract.Request) { r.Limit = contract.MaxPageItems + 1 }, "the page limit 501"},
		"long cursor": {
			func(r *contract.Request) { r.Cursor = contract.Cursor(strings.Repeat("c", contract.MaxCursorLength+1)) }, "the cursor has 8193 bytes",
		},
		"binary cursor":     {func(r *contract.Request) { r.Cursor = "\xff" }, "not valid UTF-8 text"},
		"cursor with a NUL": {func(r *contract.Request) { r.Cursor = "a\x00b" }, "not valid UTF-8 text"},
		"no scan time":      {func(r *contract.Request) { r.Until = time.Time{} }, "no scan time"},
		"window ends early": {func(r *contract.Request) { r.Since = r.Until.Add(time.Nanosecond) }, "starts after it ends"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := request(t)
			tc.change(&r)
			qt.Assert(t, r.Check(), qt.ErrorMatches, ".*"+tc.want+".*")
		})
	}
	edge := request(t)
	edge.Limit, edge.Since = contract.MaxPageItems, edge.Until
	edge.Cursor = contract.Cursor(strings.Repeat("c", contract.MaxCursorLength))
	qt.Assert(t, edge.Check(), qt.IsNil)
	edge.Limit = 1
	qt.Assert(t, edge.Check(), qt.IsNil)
}

func TestExactly(t *testing.T) {
	t.Parallel()
	qt.Assert(t, contract.Exactly(7), qt.Equals, contract.Count{N: 7, Known: true})
	// The zero Count is unknown, never a known zero.
	qt.Assert(t, contract.Count{}.Known, qt.IsFalse)
}
