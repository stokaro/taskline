package contracttest

import (
	"slices"
	"testing"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// maxPages bounds one scan of the suite, so an adapter whose cursor never
// ends fails the scenario instead of hanging it.
const maxPages = 64

// collector is the suite's reference collector: it reads an adapter page
// by page, checks each page, stores what the contract's rules say and
// moves the position only after it stored the page. It keeps everything
// in memory.
type collector struct {
	adapter  contract.Adapter
	manifest contract.Manifest
	src      contract.Source
	access   contract.Access
	window   contract.Window
	limit    int

	progress contract.Progress
	evidence map[string]*evidence
	// versions is the record of the versions seen of each object, kept
	// apart from the evidence.
	versions map[string]map[string]bool
}

// evidence is what the collector holds of one source object.
type evidence struct {
	known contract.Known
	// current is the state the collector holds as the object's.
	current contract.Observation
	// listed is the generation of the scan that last listed the object.
	listed int64
}

// outcome is what one observation, or the end of a scan, did to an
// object.
type outcome struct {
	ID     string
	Change contract.Change
}

// scan asks for one run of the collector.
type scan struct {
	// now is the time the run is told.
	now time.Time
	// resync starts a full resynchronization instead of an incremental
	// scan.
	resync bool
	// beforePage runs before the acquisition with the index, from 0,
	// counting every attempt of the run.
	beforePage func(attempt int)
	// loseAfter is the number of pages after which the run loses the
	// page it read next, before it stored anything of it: a crash
	// between the fetch and the commit. Zero loses none.
	loseAfter int
	// reorder stores the observations of the run's pages in the reverse
	// of the order they were read in, as events that arrive out of
	// order.
	reorder bool
}

// result is what one run did.
type result struct {
	// err is the acquisition error that ended the run, if one did.
	err error
	// pages are the pages the run committed, checked.
	pages []contract.Checked
	// changes are the outcomes in the order the run stored them.
	changes []outcome
	// expired counts the cursors that expired during the run, and gap is
	// what the rebuild left out.
	expired int
	gap     contract.Gap
	// lost reports that the run lost a page before the commit.
	lost bool
}

// material returns the outcomes of the run that are material changes.
func (r result) material() []outcome {
	var out []outcome
	for _, o := range r.changes {
		if o.Change.Material() {
			out = append(out, o)
		}
	}
	return out
}

func newCollector(fx Fixture, limit int) *collector {
	a := fx.Adapter()
	return &collector{
		adapter: a, manifest: a.Manifest(), src: fx.Source(), access: fx.Access(), window: contract.DefaultWindow(),
		limit: limit, evidence: map[string]*evidence{}, versions: map[string]map[string]bool{},
	}
}

// scan runs the collector until the scan in flight finishes, an
// acquisition fails or the run loses a page. A scan that was in flight is
// resumed from its cursor.
func (c *collector) scan(tb testing.TB, s scan) result {
	tb.Helper()
	if s.resync {
		c.progress = c.progress.Resync(s.now)
	} else {
		c.progress = c.progress.Begin(s.now, c.window)
	}
	var res result
	for attempt := range maxPages {
		if s.beforePage != nil {
			s.beforePage(attempt)
		}
		checked, ok := c.read(tb, s, &res)
		if !ok {
			if res.err != nil || res.lost {
				return res
			}
			continue
		}
		res.pages = append(res.pages, checked)
		if !s.reorder {
			c.store(checked.Observations, &res)
		}
		c.progress = c.progress.Commit(checked)
		if !c.progress.Scanning {
			c.finish(s, &res)
			return res
		}
	}
	tb.Fatalf("the scan did not finish within %d pages", maxPages)
	return res
}

// read acquires and checks the next page. It reports false when there is
// no page to store: the acquisition failed, the cursor expired and the
// scan starts again, or the run loses the page.
func (c *collector) read(tb testing.TB, s scan, res *result) (contract.Checked, bool) {
	tb.Helper()
	req := c.progress.Request(c.src, c.access, c.limit)
	if err := req.Check(); err != nil {
		tb.Fatalf("the suite built a request the contract refuses: %v", err)
	}
	page, err := c.adapter.Acquire(tb.Context(), req)
	if contract.ClassOf(err) == contract.ClassCursorExpired && res.expired == 0 {
		// The rebuild is stored like a page: the position moves to the
		// start of the window before the next read.
		c.progress, res.gap = c.progress.Expire(s.now, c.window)
		res.expired++
		return contract.Checked{}, false
	}
	if err != nil {
		res.err = err
		return contract.Checked{}, false
	}
	checked, err := contract.Check(c.adapter.URLPrefixes(c.src), req, page)
	if err != nil {
		res.err = err
		return contract.Checked{}, false
	}
	if s.loseAfter > 0 && len(res.pages) == s.loseAfter {
		res.lost = true
		return contract.Checked{}, false
	}
	return checked, true
}

// store applies the observations in order, each as the contract's rules
// say.
func (c *collector) store(observations []contract.Observation, res *result) {
	for i := range observations {
		obs := observations[i]
		e, ok := c.evidence[obs.ExternalID]
		if !ok {
			e = &evidence{}
		}
		known := e.known
		known.Seen = c.versions[obs.ExternalID][obs.Version]
		next, change := contract.Apply(known, obs)
		res.changes = append(res.changes, outcome{ID: obs.ExternalID, Change: change})
		if c.versions[obs.ExternalID] == nil {
			c.versions[obs.ExternalID] = map[string]bool{}
		}
		c.versions[obs.ExternalID][obs.Version] = true
		if !next.Exists {
			continue
		}
		e.known, e.listed = next, c.progress.Generation
		// A tombstone carries no content: the last state the object had
		// stays as its evidence.
		if change != contract.ChangeNone && change != contract.ChangeStale && !obs.Deleted {
			e.current = obs
		}
		c.evidence[obs.ExternalID] = e
	}
}

// finish ends a scan: observations held back for reordering are stored
// in reverse, and after a full scan with complete coverage every object
// the scan did not list is marked missing.
func (c *collector) finish(s scan, res *result) {
	if s.reorder {
		var held []contract.Observation
		for _, p := range res.pages {
			held = append(held, p.Observations...)
		}
		slices.Reverse(held)
		c.store(held, res)
	}
	if !c.progress.ShowsAbsence(c.manifest, c.access.Capability) {
		return
	}
	for _, id := range c.ids() {
		e := c.evidence[id]
		if e.listed == c.progress.Generation || e.known.Deleted || e.known.Missing {
			continue
		}
		e.known.Missing = true
		res.changes = append(res.changes, outcome{ID: id, Change: contract.ChangeMissing})
	}
}

// ids returns the external IDs the collector holds evidence of, sorted.
func (c *collector) ids() []string {
	out := make([]string, 0, len(c.evidence))
	for id := range c.evidence {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// record is what the collector holds of one object, for comparing two
// collections.
type record struct {
	Version     string
	Fingerprint string
	UpdatedAt   time.Time
	Title       string
	Deleted     bool
	Missing     bool
}

// snapshot returns what the collector holds, by external ID.
func (c *collector) snapshot() map[string]record {
	out := make(map[string]record, len(c.evidence))
	for id, e := range c.evidence {
		out[id] = record{
			Version: e.known.Version, Fingerprint: e.known.Fingerprint, UpdatedAt: e.known.UpdatedAt, Title: e.current.Title,
			Deleted: e.known.Deleted, Missing: e.known.Missing,
		}
	}
	return out
}
