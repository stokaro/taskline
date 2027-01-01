package collector

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/installedcli"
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
	page, started, err := reader.validate(windowBytes(c, receipt), input, r)
	c.Assert(err, qt.IsNil)
	c.Assert(started, qt.IsFalse)
	c.Assert(page.Usage.ModelCalls, qt.Equals, 0)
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
	page, started, err = reader.validate(windowBytes(c, receipt), input, r)
	c.Assert(err, qt.IsNil)
	c.Assert(started, qt.IsTrue)
	c.Assert(page.Usage.ModelCalls, qt.Equals, 1)
	c.Assert(page.Observations, qt.HasLen, 1)
	receipt.ModelCalls = 0
	receipt.Answer.Items = []externalItem{}
	page, started, err = reader.validate(windowBytes(c, receipt), input, r)
	c.Assert(err, qt.IsNil)
	c.Assert(started, qt.IsFalse)
	c.Assert(page.Usage.ModelCalls, qt.Equals, 0)
}

type assignmentLoop struct {
	Core
	now        time.Time
	reply      readReceipt
	assignment agents.Assignment
	commits    []application.CommitSourcePage
}

func (l *assignmentLoop) Now() time.Time { return l.now }
func (l *assignmentLoop) Dispatch(ctx context.Context, job agents.Assignment, publish func(context.Context, []byte) error) (bool, error) {
	l.assignment = job
	l.reply.Input = sha256.Sum256(job.Input)
	raw, err := json.Marshal(l.reply)
	if err != nil {
		return false, err
	}
	return true, publish(ctx, raw)
}

func (l *assignmentLoop) CommitSourcePage(
	_ context.Context, _ domain.PrincipalID, cmd application.CommitSourcePage,
) (application.SourcePage, error) {
	l.commits = append(l.commits, cmd)
	return application.SourcePage{Progress: contract.Progress{Through: l.reply.Through}}, nil
}

func TestDelegationChecksGrantDeadlineAndPageBeforeCommit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	row, g, w := hostWindow(c)
	host := HostProfiles{profiles: map[agents.Grant]externalProfile{g: row.Reader}}
	_, r, err := host.resolve(g, windowBytes(c, w))
	c.Assert(err, qt.IsNil)
	profile, err := domain.ParseSourceAccessProfileID(g.Profile)
	c.Assert(err, qt.IsNil)
	r.Access = contract.Access{
		Profile: profile, Engine: domain.EngineMCP, Host: "office", Identity: r.Source.Account, Capability: domain.CapabilitySearch,
	}
	loop := &assignmentLoop{now: w.Until, reply: readReceipt{
		Through: w.Until, Coverage: contract.CoveragePartial, SourceCalls: 1,
		Answer: externalAnswer{Version: 1, Account: w.Account, Resource: g.Resource, Truncated: new(bool), Items: []externalItem{}},
	}}
	run, err := domain.ParseSourceRunID("ac790051-988f-4f5c-bb29-94603e010da8")
	c.Assert(err, qt.IsNil)
	// A profile with a model budget can also request a plain read.
	// The latter must not disclose the credential reference to the worker.
	budgetID, err := domain.ParseCredentialID("ac790051-988f-4f5c-bb29-94603e010da7")
	c.Assert(err, qt.IsNil)
	d := &delegated{engine: domain.EngineMCP, broker: loop, budgets: map[string]agents.Budget{
		g.Profile: {Credential: budgetID.String(), Engine: "claude"},
	}}
	s := &scan{
		c: &Collector{cfg: Config{Core: loop, Clock: loop}}, adapter: d, access: r.Access, revision: 7, profileRevision: 5,
		job: Job{Connection: r.Source.Connection, Resource: g.Resource, ScheduleRevision: 4, Run: application.SourceRun{
			ID: run, Generation: 3, LeaseUntil: loop.now.Add(time.Hour),
		}},
	}
	progress := contract.Progress{}.Begin(loop.now, contract.DefaultWindow())
	for _, change := range []func(*contract.Request){
		func(req *contract.Request) { req.Access.Host = "local" },
		func(req *contract.Request) { req.Access.Identity = "different" },
		func(req *contract.Request) { req.Access.Capability = domain.CapabilityFullScan },
		func(req *contract.Request) { req.Cursor = "second" },
	} {
		bad := r
		change(&bad)
		_, err = d.collect(t.Context(), s, progress, bad)
		c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	}
	c.Assert(loop.assignment.Host, qt.Equals, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	next, err := d.collect(ctx, s, progress, r)
	c.Assert(err, qt.IsNil)
	c.Assert(next.Through, qt.Equals, w.Until)
	c.Assert(loop.assignment.Grant, qt.Equals, g)
	c.Assert(loop.assignment.Host, qt.Equals, r.Access.Host)
	c.Assert(loop.assignment.Until, qt.Equals, loop.now.Add(2*time.Minute))
	c.Assert(loop.assignment.Run, qt.Equals, run.String())
	c.Assert(loop.assignment.Generation, qt.Equals, int64(3))
	c.Assert(loop.assignment.Revision, qt.Equals, int64(7))
	c.Assert(host.Check(g, loop.assignment.Input), qt.IsNil)
	var sent readWindow
	c.Assert(json.Unmarshal(loop.assignment.Input, &sent), qt.IsNil)
	c.Assert(sent.Budget, qt.Equals, agents.Budget{})
	cancel()
	c.Assert(loop.assignment.Check(t.Context()), qt.ErrorIs, context.Canceled)
	c.Assert(loop.commits, qt.HasLen, 1)
	c.Assert(*loop.commits[0].Remote, qt.Equals, application.RemoteLease{
		Run: run, ScheduleRevision: 4, Generation: 3, Deadline: loop.assignment.Until, ConnectionRevision: 7, ProfileRevision: 5,
	})
	c.Assert(s.out.Selective, qt.IsTrue)
	s.job.Run.LeaseUntil = loop.now.Add(time.Second)
	loop.reply.SourceCalls = 0
	_, err = d.collect(t.Context(), s, progress, r)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
	c.Assert(loop.assignment.Until, qt.Equals, s.job.Run.LeaseUntil)
	c.Assert(loop.commits, qt.HasLen, 1)
	d.engine = domain.EngineAgentCLI
	r.Access.Capability = domain.CapabilityModelAssisted
	_, err = d.collect(t.Context(), s, progress, r)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	c.Assert(loop.commits, qt.HasLen, 1)
}

func TestHostAdvertisesBothCapabilitiesAndBindsTheExactBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	row, g, w := hostWindow(c)
	cli := row
	cli.Profile = "ac790051-988f-4f5c-bb29-94603e010da6"
	cli.Reader.Budget = "ac790051-988f-4f5c-bb29-94603e010da7"
	cli.Reader.CLI = &installedcli.Profile{
		Engine: "claude", Version: "1.2.3", Home: t.TempDir(), Executable: filepath.Join(t.TempDir(), "selector"),
	}
	path := filepath.Join(t.TempDir(), "bindings.json")
	invalid := cli
	invalid.Reader.CLI = &installedcli.Profile{Engine: "claude", Home: t.TempDir(), Executable: "relative", Version: "1.2.3"}
	c.Assert(os.WriteFile(path, windowBytes(c, []binding{invalid}), 0o600), qt.IsNil)
	_, err := LoadProfiles(path)
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
	c.Assert(os.WriteFile(path, windowBytes(c, []binding{cli, row}), 0o600), qt.IsNil)
	h, err := LoadProfiles(path)
	c.Assert(err, qt.IsNil)
	c.Assert(h.Capabilities(), qt.DeepEquals, []string{g.Capability, string(domain.CapabilityModelAssisted)})
	g.Capability = string(domain.CapabilityModelAssisted)
	c.Assert(h.Check(g, windowBytes(c, w)), qt.ErrorIs, agents.ErrDenied)
	g.Profile = cli.Profile
	w.Budget = agents.Budget{Credential: cli.Reader.Budget, Engine: "claude"}
	c.Assert(h.Check(g, windowBytes(c, w)), qt.IsNil)
	wrong := w
	wrong.Budget.Engine = "codex"
	c.Assert(h.Check(g, windowBytes(c, wrong)), qt.ErrorIs, agents.ErrDenied)
	wrong = w
	wrong.Budget.Credential = row.Profile
	_, err = h.Execute(t.Context(), g, windowBytes(c, wrong))
	c.Assert(err, qt.ErrorIs, agents.ErrDenied)
}

func TestHostSelectionReportsOnlyOriginalRowsAndMissingEvidence(t *testing.T) {
	c := qt.New(t)
	home := filepath.Join(t.TempDir(), "private")
	c.Assert(os.Mkdir(home, 0o700), qt.IsNil)
	p := installedcli.Profile{Engine: "claude", Home: home, Executable: filepath.Join(t.TempDir(), "selector"), Version: "1.2.3"}
	const selector = `#!/bin/sh
if [ "$1" = --version ]; then echo '1.2.3 (Claude Code)'; exit; fi
case "$(cat)" in
  *"invalid selection"*) echo '{"version":1,"indexes":[8]}' ;;
  *"skip first"*) echo '{"version":1,"indexes":[1]}' ;;
  *) echo '{"version":1,"indexes":[0,1]}' ;;
esac
`
	syscall.ForkLock.RLock()
	err := os.WriteFile(p.Executable, []byte(selector), 0o700) // #nosec G306 -- Synthetic, owner-only executable in t.TempDir.
	syscall.ForkLock.RUnlock()
	c.Assert(err, qt.IsNil)
	for _, tc := range []struct {
		title     string
		truncated bool
		first     int
	}{{"include both", false, 0}, {"skip first", true, 1}, {"invalid selection", false, -1}} {
		items := []externalItem{{ID: "first", Title: tc.title}, {ID: "second", Title: "Review", Body: "Original evidence"}}
		answer := readReceipt{Answer: externalAnswer{Items: items, Truncated: new(bool)}}
		rows := []contract.Observation{{Title: items[0].Title}, {Title: items[1].Title, Body: items[1].Body}}
		err = answer.selectLocal(t.Context(), &p, rows)
		if tc.first < 0 {
			c.Assert(err, qt.ErrorMatches, "scoped selection failed")
			c.Assert(answer.Answer.Items, qt.DeepEquals, items)
			continue
		}
		c.Assert(err, qt.IsNil)
		c.Assert(answer.ModelCalls, qt.Equals, 1)
		c.Assert(answer.Answer.Items, qt.DeepEquals, items[tc.first:])
		c.Assert(*answer.Answer.Truncated, qt.Equals, tc.truncated)
	}
}
