package collector_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

const (
	account  = "ops@acme.example"
	resource = "acme/web"
)

func parse[T any](c *qt.C, f func(string) (T, error), s string) T {
	c.Helper()
	v, err := f(s)
	c.Assert(err, qt.IsNil)
	return v
}

func minute(n int) time.Time {
	return time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute)
}

// records is a store that holds one source connection and its access
// profile, which is all that acquisition routing reads for the owner.
type records struct {
	application.Store
	conn    domain.SourceConnection
	profile domain.SourceAccessProfile
}

func (r *records) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	return fn(ctx, recordsTx{r: r})
}

type recordsTx struct {
	application.ReadTx
	r *records
}

func (recordsTx) IsMember(context.Context, domain.WorkspaceID, domain.PrincipalID) (bool, error) {
	return true, nil
}

func (t recordsTx) SourceConnection(context.Context, domain.WorkspaceID, domain.SourceConnectionID) (domain.SourceConnection, error) {
	return t.r.conn, nil
}

func (t recordsTx) SourceAccessProfiles(context.Context, domain.WorkspaceID) ([]domain.SourceAccessProfile, error) {
	return []domain.SourceAccessProfile{t.r.profile}, nil
}

func (recordsTx) Organizations(context.Context, domain.WorkspaceID) ([]domain.Organization, error) {
	return nil, nil
}

var errBroken = errors.New("the store broke")

// core is the command layer with its routing over [records]. It keeps
// the position in memory by the store's rule: a page or a move is taken
// only at the position it was read from.
type core struct {
	*application.Service
	pos     contract.Progress
	commits []application.CommitSourcePage
	// reads, moves and pages count the calls; the call whose number, from
	// 1, is failRead, failMove or failPage fails.
	reads, moves, pages          int
	failRead, failMove, failPage int
}

func (k *core) SourcePosition(
	context.Context, domain.PrincipalID, domain.WorkspaceID, domain.SourceConnectionID, string,
) (contract.Progress, error) {
	k.reads++
	if k.reads == k.failRead {
		return contract.Progress{}, errBroken
	}
	return k.pos, nil
}

func (k *core) MoveSourceProgress(_ context.Context, _ domain.PrincipalID, cmd application.MoveSourceProgress) error {
	k.moves++
	if k.moves == k.failMove {
		return errBroken
	}
	if cmd.From != k.pos {
		return application.ErrSourceMoved
	}
	k.pos = cmd.To
	return nil
}

func (k *core) CommitSourcePage(
	_ context.Context, _ domain.PrincipalID, cmd application.CommitSourcePage,
) (application.SourcePage, error) {
	k.pages++
	if k.pages == k.failPage {
		return application.SourcePage{}, errBroken
	}
	if cmd.Progress != k.pos {
		return application.SourcePage{}, application.ErrSourceMoved
	}
	k.commits, k.pos = append(k.commits, cmd), cmd.Progress.Commit(cmd.Page)
	out := application.SourcePage{Progress: k.pos}
	for i := range cmd.Page.Observations {
		out.Changes = append(out.Changes, application.EvidenceChange{
			ExternalID: cmd.Page.Observations[i].ExternalID, Change: contract.ChangeNew,
		})
	}
	return out, nil
}

// clock is a clock that tells the time it is set to.
type clock struct{ now time.Time }

func (k *clock) Now() time.Time { return k.now }

// env is a collector's surroundings: one connection to a fake source.
type env struct {
	core   *core
	source *fake.Source
	clock  *clock
	cfg    collector.Config
	job    collector.Job
}

func newEnv(c *qt.C, cfg fake.Config) *env {
	c.Helper()
	cfg.Provider = "github"
	e := &env{source: fake.New(cfg), clock: &clock{now: minute(1000)}}
	ws := parse(c, domain.ParseWorkspaceID, "0a000000-0000-4000-8000-000000000001")
	alice := parse(c, domain.ParsePrincipalID, "0b000000-0000-4000-8000-000000000001")
	profile, err := domain.CreateSourceAccessProfile(domain.NewSourceAccessProfile{
		ID: parse(c, domain.ParseSourceAccessProfileID, "0f000000-0000-4000-8000-000000000001"), WorkspaceID: ws,
		Engine: domain.EngineAPI, Host: "work-laptop", SourceIdentity: account,
		Capabilities: []domain.AcquisitionCapability{domain.CapabilityDelta}, At: minute(0), By: alice,
	})
	c.Assert(err, qt.IsNil)
	conn, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID: parse(c, domain.ParseSourceConnectionID, "0d000000-0000-4000-8000-000000000001"), WorkspaceID: ws, Provider: "github",
		Account: account, Resources: []string{resource}, AccessProfile: profile.ID(), At: minute(0), By: alice,
	})
	c.Assert(err, qt.IsNil)
	svc := application.New(application.Config{Store: &records{conn: conn, profile: profile}})
	c.Cleanup(svc.Close)
	e.core = &core{Service: svc}
	adapters, err := contract.NewRegistry(e.source)
	c.Assert(err, qt.IsNil)
	e.cfg = collector.Config{Core: e.core, Adapters: adapters, Owner: application.Actor{Principal: alice}, Clock: e.clock}
	e.job = collector.Job{Workspace: ws, Connection: conn.ID(), Resource: resource, Capability: domain.CapabilityDelta}
	return e
}

// put gives the source n objects.
func (e *env) put(n int) {
	for i := range n {
		id := fmt.Sprintf("%03d", i)
		e.source.Put(account, resource, fake.Object{ID: id, Title: "Task " + id, At: minute(i)})
	}
}

func (e *env) scan(c *qt.C) (collector.Result, error) {
	c.Helper()
	col, err := collector.New(e.cfg)
	c.Assert(err, qt.IsNil)
	return col.Scan(c.Context(), e.job)
}

// sizes returns how many changes each committed page had, and all of
// them in order.
func sizes(c *qt.C, res collector.Result) []int {
	c.Helper()
	var out []int
	var all []application.EvidenceChange
	for i := range res.Pages {
		changes := res.Pages[i].Changes
		out, all = append(out, len(changes)), append(all, changes...)
	}
	c.Assert(slices.Equal(res.Changes, all), qt.IsTrue, qt.Commentf("%v, not %v", res.Changes, all))
	for i, change := range all {
		c.Assert(change.ExternalID, qt.Equals, fmt.Sprintf("%03d", i))
	}
	return out
}

// TestAConfigIsCompleteAndBounded: a collector needs its core, adapters,
// clock and owner, a page the contract allows and a page budget.
func TestAConfigIsCompleteAndBounded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c, fake.Config{})
	const incomplete = "the collector needs a core, adapters, a clock and an owner"
	bounds := "the page limit must be from 1 to " + strconv.Itoa(contract.MaxPageItems) + " and the page budget at least 1"
	for name, tc := range map[string]struct {
		change func(*collector.Config)
		want   string
	}{
		"defaults":          {func(*collector.Config) {}, ""},
		"smallest":          {func(cfg *collector.Config) { cfg.PageLimit, cfg.MaxPages = 1, 1 }, ""},
		"largest page":      {func(cfg *collector.Config) { cfg.PageLimit = contract.MaxPageItems }, ""},
		"no core":           {func(cfg *collector.Config) { cfg.Core = nil }, incomplete},
		"no adapters":       {func(cfg *collector.Config) { cfg.Adapters = nil }, incomplete},
		"no clock":          {func(cfg *collector.Config) { cfg.Clock = nil }, incomplete},
		"no owner":          {func(cfg *collector.Config) { cfg.Owner = application.Actor{} }, incomplete},
		"a negative limit":  {func(cfg *collector.Config) { cfg.PageLimit = -1 }, bounds},
		"too large a page":  {func(cfg *collector.Config) { cfg.PageLimit = contract.MaxPageItems + 1 }, bounds},
		"a negative budget": {func(cfg *collector.Config) { cfg.MaxPages = -1 }, bounds},
	} {
		cfg := e.cfg
		tc.change(&cfg)
		col, err := collector.New(cfg)
		if tc.want == "" {
			c.Check(err, qt.IsNil, qt.Commentf("%s", name))
			continue
		}
		c.Check(err, qt.ErrorMatches, tc.want, qt.Commentf("%s", name))
		c.Check(col, qt.IsNil, qt.Commentf("%s", name))
	}
}

// TestPagesFollowTheSmallerLimit: a page holds at most what the config
// asks for and the adapter gives, the default limit included.
func TestPagesFollowTheSmallerLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		limit, page, objects int
		want                 []int
	}{
		{limit: 2, page: 3, objects: 5, want: []int{2, 2, 1}},
		{limit: 4, page: 3, objects: 5, want: []int{3, 2}},
		{page: contract.MaxPageItems, objects: collector.DefaultPageLimit + 1, want: []int{collector.DefaultPageLimit, 1}},
	} {
		e := newEnv(c, fake.Config{MaxPage: tc.page})
		e.cfg.PageLimit = tc.limit
		e.put(tc.objects)
		res, err := e.scan(c)
		c.Assert(err, qt.IsNil)
		c.Check(sizes(c, res), qt.DeepEquals, tc.want)
		c.Check(res.InFlight, qt.IsFalse)
		c.Check(e.core.pos.Scanning, qt.IsFalse)
		c.Check(e.core.pos.Through, qt.Equals, e.clock.now)
		// The commit names the profile, the capability and the adapter that
		// read the page.
		commit := e.core.commits[0]
		c.Check(commit.Access.Host, qt.Equals, "work-laptop")
		c.Check(commit.Access.Identity, qt.Equals, account)
		c.Check(commit.Access.Capability, qt.Equals, domain.CapabilityDelta)
		c.Check(commit.Manifest, qt.DeepEquals, e.source.Manifest())
	}
}

// TestAScanStopsAtItsPageBudget: a scan that ends with its last allowed
// page is over; one page more is left in flight, and the next run goes
// on from it.
func TestAScanStopsAtItsPageBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		budget, objects, pages int
		inFlight               bool
	}{
		{budget: 2, objects: 2, pages: 2},
		{budget: 2, objects: 3, pages: 2, inFlight: true},
		{objects: collector.DefaultMaxPages, pages: collector.DefaultMaxPages},
		{objects: collector.DefaultMaxPages + 1, pages: collector.DefaultMaxPages, inFlight: true},
	} {
		e := newEnv(c, fake.Config{})
		e.cfg.PageLimit, e.cfg.MaxPages = 1, tc.budget
		e.put(tc.objects)
		res, err := e.scan(c)
		c.Assert(err, qt.IsNil)
		c.Check(sizes(c, res), qt.HasLen, tc.pages)
		c.Check(res.InFlight, qt.Equals, tc.inFlight, qt.Commentf("%d objects", tc.objects))
		if !tc.inFlight {
			continue
		}
		held := e.core.pos
		rest, err := e.scan(c)
		c.Assert(err, qt.IsNil)
		c.Check(rest.Pages, qt.HasLen, 1)
		c.Check(rest.InFlight, qt.IsFalse)
		c.Check(e.core.commits[tc.pages].Progress, qt.Equals, held, qt.Commentf("the run began again"))
	}
}

// TestALaterScanOverlapsTheOneBefore: by the overlap of the config's
// window, or of the default one when the config names none.
func TestALaterScanOverlapsTheOneBefore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		window contract.Window
		want   time.Duration
	}{
		{want: contract.DefaultWindow().Overlap},
		{window: contract.Window{Overlap: time.Hour}, want: time.Hour},
	} {
		e := newEnv(c, fake.Config{})
		e.cfg.Window = tc.window
		e.put(1)
		_, err := e.scan(c)
		c.Assert(err, qt.IsNil)
		through := e.core.pos.Through
		e.clock.now = minute(1100)
		_, err = e.scan(c)
		c.Assert(err, qt.IsNil)
		c.Check(e.core.commits[len(e.core.commits)-1].Progress.Since, qt.Equals, through.Add(-tc.want))
	}
}

// TestAResyncReadsTheResourceAgain: without one, a scan of an unchanged
// source reads nothing new.
func TestAResyncReadsTheResourceAgain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c, fake.Config{})
	e.put(3)
	first, err := e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Changes, qt.HasLen, 3)
	again, err := e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Changes, qt.HasLen, 0)
	c.Assert(again.Expirations, qt.Equals, 0)
	e.job.Resync = true
	full, err := e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(full.Changes, qt.HasLen, 3)
	c.Assert(e.core.commits[len(e.core.commits)-1].Progress.Full, qt.IsTrue)
}

// TestAnExpiredCursorRestartsTheScan: the scan starts again from its
// window and counts the restart.
func TestAnExpiredCursorRestartsTheScan(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c, fake.Config{})
	e.cfg.PageLimit, e.cfg.MaxPages = 1, 1
	e.put(3)
	res, err := e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(res.InFlight, qt.IsTrue)
	e.source.ExpireCursors()
	e.cfg.MaxPages = 0
	res, err = e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Expirations, qt.Equals, 1)
	c.Assert(sizes(c, res), qt.HasLen, 3)
	c.Assert(e.core.pos.Expirations, qt.Equals, int64(1))
	c.Assert(e.core.pos.Summary.Truncated, qt.IsFalse)
}

func TestAnExpiredRebuildKeepsItsMissingPrefix(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c, fake.Config{})
	e.cfg.PageLimit = 1
	e.cfg.Window = contract.Window{Rescan: time.Hour}
	e.put(1)
	_, err := e.scan(c)
	c.Assert(err, qt.IsNil)
	e.clock.now = minute(1200)
	for _, id := range []string{"a", "b"} {
		e.source.Put(account, resource, fake.Object{ID: id, Title: "Task " + id, At: minute(1190)})
	}
	e.source.ExpireCursors()
	e.cfg.MaxPages = 2
	first, err := e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Expirations, qt.Equals, 1)
	c.Assert(first.InFlight, qt.IsTrue)
	c.Assert(e.core.pos.Since, qt.Equals, minute(1140))
	c.Assert(e.core.pos.Summary.Truncated, qt.IsTrue)
	e.source.ExpireCursors()
	e.cfg.MaxPages = 0
	second, err := e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(second.Expirations, qt.Equals, 1)
	c.Assert(second.InFlight, qt.IsFalse)
	c.Assert(e.core.pos.Summary.Truncated, qt.IsTrue)
	e.job.Resync = true
	_, err = e.scan(c)
	c.Assert(err, qt.IsNil)
	c.Assert(e.core.pos.Summary.Truncated, qt.IsFalse)
}

// TestAScanKeepsWhatItCommitted: whatever ends the scan, the error is the
// one that did, and the result holds the pages before it.
func TestAScanKeepsWhatItCommitted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	lost := errors.New("the lease is lost")
	for name, tc := range map[string]struct {
		change func(*env)
		want   error
		pages  int
	}{
		"the position is not read":      {func(e *env) { e.core.failRead = 1 }, errBroken, 0},
		"the scan is not begun":         {func(e *env) { e.core.failMove = 1 }, errBroken, 0},
		"the begun scan is not read":    {func(e *env) { e.core.failRead = 2 }, errBroken, 0},
		"the first page is not stored":  {func(e *env) { e.core.failPage = 1 }, errBroken, 0},
		"the second page is not stored": {func(e *env) { e.core.failPage = 2 }, errBroken, 1},
		"the lease is not renewed": {func(e *env) {
			e.job.Renew = func(context.Context) error {
				if len(e.core.commits) == 2 {
					return lost
				}
				return nil
			}
		}, lost, 2},
		"another run moved the position": {func(e *env) {
			e.job.Renew = func(context.Context) error {
				e.core.pos.Generation++
				return nil
			}
		}, application.ErrSourceMoved, 1},
	} {
		e := newEnv(c, fake.Config{})
		e.cfg.PageLimit = 1
		e.put(3)
		tc.change(e)
		res, err := e.scan(c)
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%s", name))
		c.Check(sizes(c, res), qt.HasLen, tc.pages, qt.Commentf("%s", name))
		c.Check(res.InFlight, qt.IsFalse, qt.Commentf("%s", name))
	}
}

// TestASourceThatFailsStoresNothing: a refused read keeps its class, and
// a page that breaks the contract is not stored.
func TestASourceThatFailsStoresNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for name, tc := range map[string]struct {
		change func(*env)
		want   contract.Class
	}{
		"a revoked token": {func(e *env) { e.source.Fail(fake.RevokedToken) }, contract.ClassNeedsUserAction},
		"a page over its limit": {func(e *env) {
			e.cfg.PageLimit = 1
			e.source.PutRaw(account, resource, contract.Item{ExternalID: "raw"})
		}, contract.ClassMalformed},
	} {
		e := newEnv(c, fake.Config{})
		e.put(1)
		tc.change(e)
		res, err := e.scan(c)
		c.Check(contract.ClassOf(err), qt.Equals, tc.want, qt.Commentf("%s: %v", name, err))
		c.Check(res.Pages, qt.HasLen, 0, qt.Commentf("%s", name))
		c.Check(e.core.commits, qt.HasLen, 0, qt.Commentf("%s", name))
	}
}

// TestAJobIsRoutedFirst: a job without a grant, or whose granted engine
// and provider have no adapter, reads no source and no position.
func TestAJobIsRoutedFirst(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for name, tc := range map[string]struct {
		change func(*env)
		want   error
		text   string
	}{
		"a capability of no profile": {
			func(e *env) { e.job.Capability = domain.CapabilityModelAssisted }, keyrouting.ErrAcquisitionRefused, ".*",
		},
		"no adapter": {
			func(e *env) {
				other, err := contract.NewRegistry(fake.New(fake.Config{Provider: "gitlab"}))
				c.Assert(err, qt.IsNil)
				e.cfg.Adapters = other
			}, collector.ErrNoAdapter, `no adapter of engine ` + string(domain.EngineAPI) + ` reads provider "github".*`,
		},
	} {
		e := newEnv(c, fake.Config{})
		e.put(1)
		tc.change(e)
		_, err := e.scan(c)
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%s", name))
		c.Check(err, qt.ErrorMatches, tc.text, qt.Commentf("%s", name))
		c.Check(e.source.Requests(), qt.Equals, 0, qt.Commentf("%s", name))
		c.Check(e.core.reads, qt.Equals, 0, qt.Commentf("%s", name))
	}
}

// Use the same routed fake profile until the simulated exclusion. Only
// this test double detaches the task from the underlying fixture store.
type gatherAccess struct {
	*core
	task domain.TaskID
}

func (g *gatherAccess) RouteAcquisition(ctx context.Context, actor application.Actor,
	q application.RouteAcquisition,
) (keyrouting.AcquisitionGrant, error) {
	if !q.Gathering || !slices.Equal(q.Tasks, []domain.TaskID{g.task}) || len(g.commits) != 0 {
		return keyrouting.AcquisitionGrant{}, errBroken
	}
	q.Tasks, q.Gathering = nil, false
	return g.Service.RouteAcquisition(ctx, actor, q)
}

func TestGatherReauthorizesEachPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c, fake.Config{})
	e.put(3)
	id := parse(c, domain.ParseTaskID, "0c000000-0000-4000-8000-000000000001")
	e.job.GatherTask = id
	e.cfg.Core = &gatherAccess{core: e.core, task: id}
	e.cfg.PageLimit = 1
	_, err := e.scan(c)
	c.Assert(err, qt.ErrorIs, errBroken)
	c.Assert(e.source.Requests(), qt.Equals, 1)
	c.Assert(e.core.commits, qt.HasLen, 1)
	c.Assert(e.core.commits[0].GatherTask, qt.Equals, id)
}
