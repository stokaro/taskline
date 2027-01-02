// Package collector reads configured sources into the command layer
// (docs/connectors-and-agents.md §2). It is the one place that calls an
// adapter's Acquire, and it calls it only with the access profile that
// acquisition routing granted for the job
// ([application.Service.RouteAcquisition]): it never picks a profile, an
// engine or a capability on its own.
//
// One scan begins at the position the store holds, reads bounded pages,
// has the connector contract check each one and commits it with the
// position it was read from; the store moves the position only together
// with the page. A scan that stops, because a read failed, the process
// ended or the scan ran out of pages for this run, leaves its position
// in flight, and the next scan of the resource goes on from there.
package collector

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// Defaults of a [Config].
const (
	// DefaultPageLimit is the most items the collector asks for in one
	// page.
	DefaultPageLimit = 100
	// DefaultMaxPages is the most pages one scan reads before it leaves
	// the rest for the next run.
	DefaultMaxPages = 64
)

// Core is the command layer as the collector uses it.
// [*application.Service] implements it.
type Core interface {
	RouteAcquisition(ctx context.Context, actor application.Actor, q application.RouteAcquisition) (keyrouting.AcquisitionGrant, error)
	SourcePosition(
		ctx context.Context, owner domain.PrincipalID, ws domain.WorkspaceID, id domain.SourceConnectionID, resource string,
	) (contract.Progress, error)
	MoveSourceProgress(ctx context.Context, owner domain.PrincipalID, cmd application.MoveSourceProgress) error
	CommitSourcePage(ctx context.Context, owner domain.PrincipalID, cmd application.CommitSourcePage) (application.SourcePage, error)
}

// Adapters finds the adapter of an engine and a provider.
// [*contract.Registry] implements it.
type Adapters interface {
	Adapter(engine domain.AcquisitionEngine, provider string) (contract.Adapter, bool)
}

// Clock tells the time a scan begins and restarts at. A clock.Clock
// implements it.
type Clock interface {
	Now() time.Time
}

// Config configures a [Collector].
type Config struct {
	Core     Core
	Adapters Adapters
	// Owner is the workspace owner the core runs collection for.
	Owner application.Actor
	Clock Clock
	// Window is the overlap and rescan bound of incremental scans; the
	// zero Window is [contract.DefaultWindow].
	Window contract.Window
	// PageLimit and MaxPages default to [DefaultPageLimit] and
	// [DefaultMaxPages].
	PageLimit int
	MaxPages  int
}

// Collector runs scans. It holds no position of its own and is safe for
// concurrent use; two scans of one resource are kept apart by the store,
// which takes a page only at the position it was read from.
type Collector struct {
	cfg Config
}

// New returns a collector with the config.
func New(cfg Config) (*Collector, error) {
	if cfg.Core == nil || cfg.Adapters == nil || cfg.Clock == nil || cfg.Owner.Principal.IsZero() {
		return nil, errors.New("the collector needs a core, adapters, a clock and an owner")
	}
	if cfg.Window == (contract.Window{}) {
		cfg.Window = contract.DefaultWindow()
	}
	if cfg.PageLimit == 0 {
		cfg.PageLimit = DefaultPageLimit
	}
	if cfg.MaxPages == 0 {
		cfg.MaxPages = DefaultMaxPages
	}
	if cfg.PageLimit < 1 || cfg.PageLimit > contract.MaxPageItems || cfg.MaxPages < 1 {
		return nil, errors.New("the page limit must be from 1 to " + strconv.Itoa(contract.MaxPageItems) +
			" and the page budget at least 1")
	}
	return &Collector{cfg: cfg}, nil
}

// Job names one scan: a selected resource of a source connection, the
// capability it reads with, and whether it starts a full
// resynchronization instead of going on incrementally.
type Job struct {
	ScheduleRevision domain.Revision
	Run              application.SourceRun
	GatherTask       domain.TaskID
	Workspace        domain.WorkspaceID
	Connection       domain.SourceConnectionID
	Resource         string
	Capability       domain.AcquisitionCapability
	Resync           bool
	// Renew, when set, runs after each committed page, such as to extend
	// the lease of the scheduled run the scan serves. An error stops the
	// scan before it reads another page and is returned.
	Renew func(ctx context.Context) error
}

// Result is what one scan did, as far as it got.
type Result struct {
	// Pages are the committed pages, in order.
	Pages []application.SourcePage
	// Changes are the changes of the committed pages, in order.
	Changes []application.EvidenceChange
	// Selective means the adapter cannot enumerate the whole scope
	// through the granted capability, even if it returns all its pages.
	Selective bool
	// Expirations counts the cursors the source expired during the scan;
	// each one restarted the scan from its window.
	Expirations int
	// InFlight reports that the scan used up its page budget and is left
	// in flight for the next run.
	InFlight bool
}

// ErrNoAdapter classifies a job whose granted engine and provider have
// no adapter in this build.
var ErrNoAdapter = errx.NewSentinel("no adapter reads the source")

// Scan runs one scan of the job's resource. It first asks acquisition
// routing for the profile; a refusal there is returned as it is, and no
// source is read. A scan already in flight goes on from its position
// unless the job resynchronizes.
//
// An error leaves what was committed: the result holds the pages before
// it. A commit refused with [application.ErrSourceMoved] means another
// run moved the position; the scan stops and the page is dropped, since
// the other run reads it.
func (c *Collector) Scan(ctx context.Context, job Job) (Result, error) {
	s, err := c.begin(ctx, job)
	if err != nil {
		return Result{}, err
	}
	return s.run(ctx)
}

// begin routes the job and builds the scan.
func (c *Collector) begin(ctx context.Context, job Job) (*scan, error) {
	var tasks []domain.TaskID
	if !job.GatherTask.IsZero() {
		tasks = []domain.TaskID{job.GatherTask}
	}
	grant, err := c.cfg.Core.RouteAcquisition(ctx, c.cfg.Owner, application.RouteAcquisition{
		Gathering: len(tasks) != 0, Tasks: tasks,
		Workspace: job.Workspace, Connection: job.Connection, Resource: job.Resource, Capability: job.Capability,
	})
	if err != nil {
		return nil, err
	}
	profile, err := grant.Profile()
	if err != nil {
		return nil, err
	}
	conn := grant.Connection()
	adapter, ok := c.cfg.Adapters.Adapter(profile.Engine(), conn.Record().Provider)
	if !ok {
		return nil, errx.Classify(errors.New("no adapter of engine "+string(profile.Engine())+" reads provider "+
			strconv.Quote(conn.Record().Provider)), ErrNoAdapter)
	}
	return &scan{
		c: c, job: job, adapter: adapter, revision: conn.Record().Revision, profileRevision: profile.Record().Revision,
		src: contract.Source{
			Owner: c.cfg.Owner.Principal, Workspace: conn.WorkspaceID(), Organization: conn.Organization(),
			Connection: conn.ID(), Provider: conn.Record().Provider, Account: conn.Account(), Resource: grant.Resource(),
		},
		access: contract.Access{
			Profile: profile.ID(), Engine: profile.Engine(), Host: profile.Host(), Identity: profile.SourceIdentity(),
			Capability: grant.Capability(),
		},
	}, nil
}

// scan is one run of [Collector.Scan].
type scan struct {
	revision, profileRevision domain.Revision
	c                         *Collector
	job                       Job
	adapter                   contract.Adapter
	src                       contract.Source
	access                    contract.Access
	out                       Result
}

func (s *scan) run(ctx context.Context) (Result, error) {
	p, err := s.start(ctx)
	if err != nil {
		return s.out, err
	}
	for range s.c.cfg.MaxPages {
		if !p.Scanning {
			return s.out, nil
		}
		if p, err = s.step(ctx, p); err != nil {
			return s.out, err
		}
	}
	s.out.InFlight = p.Scanning
	return s.out, nil
}

// start reads the position and begins the scan, or resynchronizes.
func (s *scan) start(ctx context.Context) (contract.Progress, error) {
	held, err := s.position(ctx)
	if err != nil {
		return contract.Progress{}, err
	}
	now := s.c.cfg.Clock.Now()
	next := held.Begin(now, s.c.cfg.Window)
	if s.job.Resync {
		next = held.Resync(now)
	}
	return s.move(ctx, held, next)
}

// step reads, checks and commits one page from the position p and
// returns the position after it.
func (s *scan) step(ctx context.Context, p contract.Progress) (contract.Progress, error) {
	manifest := s.adapter.Manifest()
	req := p.Request(s.src, s.access, min(s.c.cfg.PageLimit, manifest.MaxPage))
	if remote, ok := s.adapter.(*delegated); ok {
		return remote.collect(ctx, s, p, req)
	}
	page, err := s.acquirePage(ctx, req)
	if contract.ClassOf(err) == contract.ClassCursorExpired {
		s.out.Expirations++
		window := s.c.cfg.Window
		restarted, gap := p.Expire(s.c.cfg.Clock.Now(), window)
		// Expiring a second cursor inside the rebuild reports no new
		// gap. Compare with the original window at the same watermark,
		// since the missing prefix still prevents complete coverage.
		original := contract.Progress{Through: p.Through}.Begin(p.Until, window)
		restarted.Summary.Truncated = !gap.IsZero() || p.Since.After(original.Since)
		return s.move(ctx, p, restarted)
	}
	if err != nil {
		return contract.Progress{}, err
	}
	checked, err := contract.Check(s.adapter.URLPrefixes(s.src), req, page)
	if err != nil {
		return contract.Progress{}, err
	}
	res, err := s.c.cfg.Core.CommitSourcePage(ctx, s.c.cfg.Owner.Principal, application.CommitSourcePage{
		Workspace: s.job.Workspace, Connection: s.job.Connection, Resource: s.job.Resource, Progress: p, Page: checked,
		Access: s.access, Manifest: manifest, GatherTask: s.job.GatherTask,
	})
	if err != nil {
		return contract.Progress{}, err
	}
	return s.recordPage(ctx, res)
}

func (s *scan) recordPage(ctx context.Context, res application.SourcePage) (contract.Progress, error) {
	manifest := s.adapter.Manifest()
	s.out.Pages, s.out.Changes = append(s.out.Pages, res), append(s.out.Changes, res.Changes...)
	s.out.Selective = !manifest.Enumerates(s.access.Capability)
	if s.job.Renew != nil {
		if rerr := s.job.Renew(ctx); rerr != nil {
			return contract.Progress{}, rerr
		}
	}
	return res.Progress, nil
}

// move stores the position to when it differs from the one held, and
// returns the position the store then holds.
func (s *scan) move(ctx context.Context, held, to contract.Progress) (contract.Progress, error) {
	if to == held {
		return held, nil
	}
	err := s.c.cfg.Core.MoveSourceProgress(ctx, s.c.cfg.Owner.Principal, application.MoveSourceProgress{
		Workspace: s.job.Workspace, Connection: s.job.Connection, Resource: s.job.Resource, From: held, To: to,
	})
	if err != nil {
		return contract.Progress{}, err
	}
	return s.position(ctx)
}

func (s *scan) position(ctx context.Context) (contract.Progress, error) {
	return s.c.cfg.Core.SourcePosition(ctx, s.c.cfg.Owner.Principal, s.job.Workspace, s.job.Connection, s.job.Resource)
}

// Gather checks permissions before each page, including a resumed scan.
// Keep the original account and profile pinned for the whole window.
func (s *scan) acquirePage(ctx context.Context, req contract.Request) (contract.Page, error) {
	if !s.job.GatherTask.IsZero() {
		current, err := s.c.begin(ctx, s.job)
		if err != nil {
			return contract.Page{}, err
		}
		if current.src != s.src || current.access != s.access {
			return contract.Page{}, application.ErrForbidden
		}
	}
	req.GatherTask = s.job.GatherTask
	return s.adapter.Acquire(ctx, req)
}
