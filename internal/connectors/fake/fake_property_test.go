package fake_test

import (
	"context"
	"fmt"
	"testing"

	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
)

// reader is a collector in miniature, written here apart from the one of
// the contract suite: it reads the fake page by page, stores what the
// contract's rules say and moves its position only with a stored page. A
// read may be lost before it is stored, as in a crash.
type reader struct {
	ctx      context.Context //nolint:containedctx // the test's context, for the reads of one run of the property
	source   *fake.Source
	src      contract.Source
	access   contract.Access
	window   contract.Window
	progress contract.Progress
	held     map[string]*heldObject
	versions map[string]map[string]bool
	// stored counts the times each object was stored as new.
	stored map[string]int
}

type heldObject struct {
	known  contract.Known
	title  string
	listed int64
}

// run is one run of the reader: the minute it runs at, its page size,
// whether it starts a full scan, and the read it loses before it stores
// it, from 0, or -1 for none.
type run struct {
	now, limit int
	resync     bool
	loseAt     int
}

// scan reads until the scan in flight ends, a read fails or a read is
// lost. It reports whether the scan ended.
func (r *reader) scan(t *rapid.T, s run) bool {
	now, limit, loseAt := s.now, s.limit, s.loseAt
	if s.resync {
		r.progress = r.progress.Resync(at(now))
	} else {
		r.progress = r.progress.Begin(at(now), r.window)
	}
	for read := range 200 {
		req := r.progress.Request(r.src, r.access, limit)
		page, err := r.source.Acquire(r.ctx, req)
		if contract.ClassOf(err) == contract.ClassCursorExpired {
			r.progress, _ = r.progress.Expire(at(now), r.window)
			continue
		}
		if err != nil {
			if !contract.ClassOf(err).Retryable() {
				t.Fatalf("the fake failed with %v", err)
			}
			return false
		}
		checked, err := contract.Check(r.source.URLPrefixes(r.src), req, page)
		if err != nil || len(checked.Holes) > 0 {
			t.Fatalf("the fake returned a page the contract refuses: %v %+v", err, checked.Holes)
		}
		if read == loseAt {
			return false
		}
		r.store(checked.Observations)
		r.progress = r.progress.Commit(checked)
		if !r.progress.Scanning {
			r.absent()
			return true
		}
	}
	t.Fatalf("the scan did not end")
	return false
}

func (r *reader) store(observations []contract.Observation) {
	for i := range observations {
		obs := observations[i]
		h, ok := r.held[obs.ExternalID]
		if !ok {
			h = &heldObject{}
		}
		known := h.known
		known.Seen = r.versions[obs.ExternalID][obs.Version]
		next, change := contract.Apply(known, obs)
		if r.versions[obs.ExternalID] == nil {
			r.versions[obs.ExternalID] = map[string]bool{}
		}
		r.versions[obs.ExternalID][obs.Version] = true
		if !next.Exists {
			continue
		}
		h.known, h.listed = next, r.progress.Generation
		if !obs.Deleted && change != contract.ChangeNone && change != contract.ChangeStale {
			h.title = obs.Title
		}
		if change == contract.ChangeNew {
			r.stored[obs.ExternalID]++
		}
		r.held[obs.ExternalID] = h
	}
}

// absent marks what a full, complete scan no longer listed.
func (r *reader) absent() {
	if !r.progress.ShowsAbsence(r.source.Manifest(), r.access.Capability) {
		return
	}
	for _, h := range r.held {
		if h.listed != r.progress.Generation && !h.known.Deleted {
			h.known.Missing = true
		}
	}
}

// world is a source, the reader that collects it and what the test knows
// of the source: the title of each object that is there, the objects that
// ever were, and the source time of the latest state of each.
type world struct {
	source  *fake.Source
	reader  *reader
	overlap int
	now     int
	there   map[string]string
	ever    map[string]bool
	latest  map[string]int
}

// step makes the source or the reader do one thing.
func (w *world) step(t *rapid.T, i int) {
	w.now++
	id := fmt.Sprintf("o%d", rapid.IntRange(1, 5).Draw(t, fmt.Sprintf("object %d", i)))
	switch rapid.IntRange(0, 9).Draw(t, fmt.Sprintf("step %d", i)) {
	case 0, 1, 2, 3:
		// The source may stamp a state up to the overlap before the
		// time it shows it, as one that reports an update late; the
		// overlap of the windows is there for that. A state is still
		// later than the one before it.
		stamp := w.now - rapid.IntRange(0, w.overlap).Draw(t, fmt.Sprintf("lag %d", i))
		if prev, ok := w.latest[id]; ok && stamp <= prev {
			stamp = w.now
		}
		title := fmt.Sprintf("Task %s at %d", id, w.now)
		w.source.Put(account, resource, fake.Object{ID: id, Title: title, At: at(stamp)})
		w.there[id], w.ever[id], w.latest[id] = title, true, stamp
	case 4:
		w.source.Delete(account, resource, id, at(w.now))
		delete(w.there, id)
		w.latest[id] = w.now
	case 5:
		w.source.Fail(rapid.SampledFrom([]fake.Fault{fake.RateLimit, fake.PageFailure}).Draw(t, fmt.Sprintf("fault %d", i)))
	case 6:
		w.source.ExpireCursors()
	default:
		w.reader.scan(t, run{
			now: w.now, limit: rapid.IntRange(1, 4).Draw(t, fmt.Sprintf("limit %d", i)),
			resync: rapid.IntRange(0, 5).Draw(t, fmt.Sprintf("resync %d", i)) == 0,
			loseAt: rapid.IntRange(-1, 3).Draw(t, fmt.Sprintf("lose %d", i)),
		})
	}
}

// settle lets the source be quiet and well: the scan in flight ends, the
// next one reads what the first left to it, and a full scan shows what a
// source without tombstones dropped.
func (w *world) settle(t *rapid.T) {
	w.source.Clear(fake.RateLimit)
	w.source.Clear(fake.PageFailure)
	for _, resync := range []bool{false, false, true} {
		w.now++
		if !w.reader.scan(t, run{now: w.now, limit: 3, resync: resync, loseAt: -1}) {
			t.Fatalf("a scan of a quiet source did not end")
		}
	}
}

// check requires that the reader holds exactly what the source holds.
func (w *world) check(t *rapid.T) {
	r := w.reader
	for id, title := range w.there {
		h, ok := r.held[id]
		if !ok || h.known.Deleted || h.known.Missing || h.title != title {
			t.Fatalf("object %s is at the source as %q; collected: %+v", id, title, h)
		}
	}
	for id := range w.ever {
		// An object made and deleted between two scans was never seen;
		// one that was seen is kept and marked.
		h, held := r.held[id]
		if _, there := w.there[id]; !there && held && !h.known.Deleted && !h.known.Missing {
			t.Fatalf("object %s is gone from the source and still collected as there: %+v", id, h)
		}
	}
	for id, n := range r.stored {
		if n > 1 {
			t.Fatalf("object %s was stored as new %d times", id, n)
		}
	}
	if len(r.held) > len(w.ever) {
		t.Fatalf("collected %d objects; the source ever held %d", len(r.held), len(w.ever))
	}
}

// Whatever a source does between scans, however the pages fall, and
// wherever the collector crashes or the source fails, the collection ends
// with exactly what the source holds: every object there is collected in
// its latest state, every object that is gone is marked and kept, and
// none was stored as new twice.
func TestCollectionConvergesProperty(t *testing.T) {
	t.Parallel()
	ctx, read := t.Context(), src(t)
	rapid.Check(t, func(t *rapid.T) {
		mode := rapid.SampledFrom([]fake.Mode{fake.ModeDelta, fake.ModeWindow}).Draw(t, "mode")
		source := fake.New(fake.Config{Mode: mode, NoVersions: rapid.Bool().Draw(t, "no versions")})
		overlap := rapid.IntRange(0, 3).Draw(t, "overlap")
		r := &reader{
			ctx: ctx, source: source, src: read, window: contract.Window{
				Overlap: at(overlap).Sub(at(0)),
				// The rebuild after an expired cursor reaches back over
				// the whole run, so it leaves no gap.
				Rescan: at(rapid.IntRange(100, 500).Draw(t, "rescan")).Sub(at(0)),
			},
			held: map[string]*heldObject{}, versions: map[string]map[string]bool{}, stored: map[string]int{},
		}
		r.access.Capability = source.Manifest().Capabilities[0]
		w := &world{source: source, reader: r, overlap: overlap, there: map[string]string{}, ever: map[string]bool{}, latest: map[string]int{}}
		for i := range rapid.IntRange(1, 30).Draw(t, "steps") {
			w.step(t, i)
		}
		w.settle(t)
		w.check(t)
	})
}
