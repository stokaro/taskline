package fake_test

import (
	"strconv"
	"testing"

	"github.com/stokaro/taskline/internal/connectors/contract/contracttest"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/fake/faketest"
)

// wholeResource is a page size that holds every object of a scenario.
const wholeResource = 50

// The fake passes the whole contract suite in each of its modes, with and
// without versions from the source, and with pages of several sizes, so
// that no scenario depends on where a page happens to end.
func TestContract(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]fake.Config{
		"delta":               {Mode: fake.ModeDelta},
		"window":              {Mode: fake.ModeWindow},
		"delta, no versions":  {Mode: fake.ModeDelta, NoVersions: true},
		"window, no versions": {Mode: fake.ModeWindow, NoVersions: true},
	} {
		for _, limit := range []int{1, 2, 3, wholeResource} {
			t.Run(name+", page of "+strconv.Itoa(limit), func(t *testing.T) {
				t.Parallel()
				contracttest.Run(t, func(t *testing.T) contracttest.Fixture {
					t.Helper()
					return faketest.New(t, cfg)
				}, contracttest.Options{Limit: limit, Skip: skips(cfg, limit)})
			})
		}
	}
}

// skips names the scenarios that need a second page when a page holds
// the whole resource: there is then no page to break off or to lose, and
// a source read by window has no cursor that could expire, since it keeps
// none between scans.
func skips(cfg fake.Config, limit int) []contracttest.Skip {
	if limit < wholeResource {
		return nil
	}
	why := "the page holds the whole resource, so the scan has no second page"
	out := []contracttest.Skip{{Scenario: contracttest.PartialPageFailure, Reason: why}, {Scenario: contracttest.RestartMidPage, Reason: why}}
	if cfg.Mode == fake.ModeWindow {
		out = append(out, contracttest.Skip{Scenario: contracttest.CursorExpiry, Reason: why + " and the source keeps no cursor between scans"})
	}
	return out
}
