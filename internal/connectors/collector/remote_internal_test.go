package collector

import (
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func hostWindow(c *qt.C) (binding, agents.Grant, readWindow) {
	c.Helper()
	row := binding{
		Connection: "ac790051-988f-4f5c-bb29-94603e010da2", Profile: "ac790051-988f-4f5c-bb29-94603e010da3",
		Reader: externalProfile{
			Account: "TACME/UONE/acme", Provider: slackProvider, Organization: "ac790051-988f-4f5c-bb29-94603e010da4", Resource: "CPLAN",
			Endpoint: "https://reader.example", Tool: "read_messages", Definition: strings.Repeat("a", 64), Classification: readClass,
		},
	}
	g := agents.Grant{
		Connection: row.Connection, Profile: row.Profile, Resource: row.Reader.Resource,
		Capability: string(domain.CapabilitySearch),
	}
	until := time.Date(2026, time.December, 1, 9, 10, 0, 0, time.UTC)
	return row, g, readWindow{
		Provider: row.Reader.Provider, Account: row.Reader.Account, Organization: row.Reader.Organization,
		ProfileRevision: 1, Since: until.Add(-time.Hour), Until: until, Limit: 25,
	}
}

func windowBytes(c *qt.C, v any) []byte {
	c.Helper()
	data, err := json.Marshal(v)
	c.Assert(err, qt.IsNil)
	return data
}

func TestHostProfilesEnforceReadScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	row, g, w := hostWindow(c)
	path := filepath.Join(t.TempDir(), "bindings.json")
	load := func(rows []binding) (*HostProfiles, error) {
		c.Assert(os.WriteFile(path, windowBytes(c, rows), 0o600), qt.IsNil)
		return LoadProfiles(path)
	}
	_, err := LoadProfiles("bindings.json")
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	_, err = load([]binding{})
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	_, err = load([]binding{row, row})
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	for _, class := range []string{"", "write", "other"} {
		bad := row
		bad.Reader.Classification = class
		_, err = load([]binding{bad})
		c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	}
	rows := []binding{row}
	for i := 1; i <= 32; i++ {
		extra := row
		extra.Profile = fmt.Sprintf("bd790051-988f-4f5c-bb29-%012d", i)
		rows = append(rows, extra)
	}
	_, err = load(rows)
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	h, err := load(rows[:32])
	c.Assert(err, qt.IsNil)
	c.Assert(h.Capabilities(), qt.DeepEquals, []string{g.Capability})
	c.Assert(h.Check(g, windowBytes(c, w)), qt.IsNil)
	other := g
	other.Resource = "COTHER"
	c.Assert(h.Check(other, windowBytes(c, w)), qt.ErrorIs, agents.ErrDenied)
	for _, change := range []func(*readWindow){
		func(v *readWindow) { v.ProfileRevision = 0 },
		func(v *readWindow) { v.Organization = "" },
		func(v *readWindow) { v.Organization = "invalid" },
		func(v *readWindow) { v.Limit = 26 },
		func(v *readWindow) { v.Account = "TACME/UTWO/acme" },
		func(v *readWindow) { v.Provider = "other" },
	} {
		bad := w
		change(&bad)
		c.Assert(h.Check(g, windowBytes(c, bad)), qt.ErrorIs, agents.ErrDenied)
	}
}

func TestDelegatedPageBoundToWindowAndUsage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	row, g, w := hostWindow(c)
	host := HostProfiles{profiles: map[agents.Grant]externalProfile{g: row.Reader}}
	input := windowBytes(c, w)
	_, r, err := host.resolve(g, input)
	c.Assert(err, qt.IsNil)
	receipt := readReceipt{
		Input: sha256.Sum256(input), Through: w.Until, Coverage: contract.CoveragePartial, SourceCalls: 1,
		Answer: externalAnswer{Version: 1, Account: w.Account, Resource: g.Resource, Truncated: new(bool), Items: []externalItem{{
			ID: "CPLAN:1796115900.000000", Version: "v1", URL: "https://acme.slack.com/archives/CPLAN/p1796115900000000",
			Title: "Review", Body: "Check the change", Updated: w.Until.Add(-5 * time.Minute),
		}}},
	}
	reader := delegated{engine: domain.EngineMCP}
	_, err = reader.Acquire(c.Context(), r)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	page, calls, err := reader.validate(windowBytes(c, receipt), input, r)
	c.Assert(err, qt.IsNil)
	c.Assert(calls, qt.Equals, 0)
	c.Assert(page.Observations, qt.HasLen, 1)
	for _, change := range []func(*readReceipt){
		func(v *readReceipt) { v.Input = [32]byte{} },
		func(v *readReceipt) { v.Through = v.Through.Add(-time.Second) },
		func(v *readReceipt) { v.Coverage = "" }, func(v *readReceipt) { v.SourceCalls = 0 },
		func(v *readReceipt) { v.ModelCalls = 1 }, func(v *readReceipt) { v.Answer.Resource = "COTHER" },
	} {
		bad := receipt
		change(&bad)
		_, _, err = reader.validate(windowBytes(c, bad), input, r)
		c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
	}
	reader.engine = domain.EngineAgentCLI
	for _, count := range []int{-1, 0, 2} {
		receipt.ModelCalls = count
		_, _, err = reader.validate(windowBytes(c, receipt), input, r)
		c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
	}
	receipt.ModelCalls = 1
	page, calls, err = reader.validate(windowBytes(c, receipt), input, r)
	c.Assert(err, qt.IsNil)
	c.Assert(calls, qt.Equals, 1)
	c.Assert(page.Observations, qt.HasLen, 1)
	receipt.ModelCalls = 0
	receipt.Answer.Items = []externalItem{}
	_, calls, err = reader.validate(windowBytes(c, receipt), input, r)
	c.Assert(err, qt.IsNil)
	c.Assert(calls, qt.Equals, 0)
}
