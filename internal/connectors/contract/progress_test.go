package contract_test

import (
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func window() contract.Window {
	return contract.Window{Overlap: 10 * time.Minute, Rescan: 24 * time.Hour}
}

// last is a checked page that ends a scan at the cursor, and more one
// that continues it.
func last(next contract.Cursor) contract.Checked { return contract.Checked{Next: next} }

func more(next contract.Cursor) contract.Checked { return contract.Checked{Next: next, More: true} }

func TestWindow(t *testing.T) {
	t.Parallel()
	qt.Assert(t, contract.DefaultWindow(), qt.Equals, contract.Window{Overlap: 10 * time.Minute, Rescan: 30 * 24 * time.Hour})
	qt.Assert(t, contract.DefaultWindow().Check(), qt.IsNil)
	qt.Assert(t, contract.Window{}.Check(), qt.IsNil)
	for _, w := range []contract.Window{{Overlap: -1}, {Lookback: -1}, {Rescan: -1}} {
		qt.Assert(t, w.Check(), qt.ErrorMatches, "a scan window has no negative overlap, lookback or rescan bound")
	}
}

func TestGapIsZero(t *testing.T) {
	t.Parallel()
	qt.Assert(t, contract.Gap{}.IsZero(), qt.IsTrue)
	qt.Assert(t, contract.Gap{From: minutes(1)}.IsZero(), qt.IsFalse)
	qt.Assert(t, contract.Gap{To: minutes(1)}.IsZero(), qt.IsFalse)
}

// The first scan of a resource reads it whole; the cursor moves with
// each page, and the scan's end becomes how far the resource was read.
func TestProgressFirstScan(t *testing.T) {
	t.Parallel()
	p := contract.Progress{}.Begin(minutes(10), window())
	qt.Assert(t, p, qt.Equals, contract.Progress{Scanning: true, Until: minutes(10), Full: true, Generation: 1})

	req := p.Request(source(t), contract.Access{Capability: domain.CapabilityDelta}, 25)
	qt.Assert(t, req, qt.Equals, contract.Request{
		Source: source(t), Access: contract.Access{Capability: domain.CapabilityDelta}, Until: minutes(10), Limit: 25,
	})

	p = p.Commit(more("c1"))
	qt.Assert(t, p.Scanning, qt.IsTrue)
	qt.Assert(t, p.Cursor, qt.Equals, contract.Cursor("c1"))
	qt.Assert(t, p.Pages, qt.Equals, 1)
	qt.Assert(t, p.Through.IsZero(), qt.IsTrue)
	qt.Assert(t, p.Request(source(t), contract.Access{}, 25).Cursor, qt.Equals, contract.Cursor("c1"))

	p = p.Commit(last("delta-1"))
	qt.Assert(t, p, qt.Equals, contract.Progress{
		Cursor: "delta-1", Through: minutes(10), Until: minutes(10), Full: true, Generation: 1, Pages: 2,
	})
}

// A first scan with a lookback reads that long back and is not a full
// scan.
func TestProgressFirstScanWithALookback(t *testing.T) {
	t.Parallel()
	w := window()
	w.Lookback = time.Hour
	p := contract.Progress{}.Begin(minutes(90), w)
	qt.Assert(t, p.Since, qt.Equals, minutes(30))
	qt.Assert(t, p.Until, qt.Equals, minutes(90))
	qt.Assert(t, p.Full, qt.IsFalse)
}

// The next scan starts the overlap before the end of the last one, so
// nothing between two scans is left out.
func TestProgressIncrementalScan(t *testing.T) {
	t.Parallel()
	done := contract.Progress{}.Begin(minutes(10), window()).Commit(last("delta-1"))
	p := done.Begin(minutes(40), window())
	qt.Assert(t, p, qt.Equals, contract.Progress{
		Cursor: "delta-1", Through: minutes(10), Scanning: true, Since: minutes(0), Until: minutes(40), Generation: 2,
	})
	// The lookback bounds only the first scan.
	w := window()
	w.Lookback = time.Minute
	qt.Assert(t, done.Begin(minutes(40), w).Since, qt.Equals, minutes(0))
	// A source read by window keeps no cursor; its second scan is still
	// not a full one, since it has a lower bound.
	bare := contract.Progress{}.Begin(minutes(10), window()).Commit(last(""))
	qt.Assert(t, bare.Begin(minutes(40), window()).Full, qt.IsFalse)
	// With no overlap the scan starts where the last one ended.
	qt.Assert(t, done.Begin(minutes(40), contract.Window{}).Since, qt.Equals, minutes(10))
}

// A collector that restarts resumes the scan in flight from its cursor
// with its window; it does not start again.
func TestProgressBeginResumesAScanInFlight(t *testing.T) {
	t.Parallel()
	p := contract.Progress{}.Begin(minutes(10), window()).Commit(more("c1"))
	qt.Assert(t, p.Begin(minutes(500), contract.Window{Overlap: time.Hour, Lookback: time.Hour}), qt.Equals, p)
}

// The page's summary adds up over the scan, and a new scan starts with
// none.
func TestProgressSummary(t *testing.T) {
	t.Parallel()
	p := contract.Progress{}.Begin(minutes(10), window())
	p = p.Commit(contract.Checked{Next: "c1", More: true, Holes: make([]contract.Hole, 2)})
	p = p.Commit(contract.Checked{Next: "c2", More: true, Truncated: true})
	p = p.Commit(contract.Checked{Next: "c3", Holes: make([]contract.Hole, 1)})
	qt.Assert(t, p.Summary, qt.Equals, contract.ScanSummary{Truncated: true, Holes: 3})
	qt.Assert(t, p.Pages, qt.Equals, 3)
	// A scan that was cut short still ends: how far the source was read
	// moves on, and the summary says what the scan is worth.
	qt.Assert(t, p.Through, qt.Equals, minutes(10))
	next := p.Begin(minutes(20), window())
	qt.Assert(t, next.Summary, qt.Equals, contract.ScanSummary{})
	qt.Assert(t, next.Pages, qt.Equals, 0)
}

func TestProgressCommitWithoutAScan(t *testing.T) {
	t.Parallel()
	p := contract.Progress{Cursor: "c", Through: minutes(5), Generation: 3}
	qt.Assert(t, p.Commit(more("elsewhere")), qt.Equals, p)
}

// A clock that was set back never moves a window back: the scan ends
// where the last one ended.
func TestProgressSurvivesAClockSetBack(t *testing.T) {
	t.Parallel()
	done := contract.Progress{}.Begin(minutes(100), window()).Commit(last("d"))
	p := done.Begin(minutes(30), window())
	qt.Assert(t, p.Until, qt.Equals, minutes(100))
	qt.Assert(t, p.Since, qt.Equals, minutes(90))
	p = p.Commit(last("d2"))
	qt.Assert(t, p.Through, qt.Equals, minutes(100))
	// A scan at exactly the last end is as good as one after it.
	qt.Assert(t, done.Begin(minutes(100), window()).Until, qt.Equals, minutes(100))
}

func TestProgressResync(t *testing.T) {
	t.Parallel()
	done := contract.Progress{}.Begin(minutes(10), window()).Commit(last("delta-1"))
	p := done.Resync(minutes(40))
	qt.Assert(t, p, qt.Equals, contract.Progress{Through: minutes(10), Scanning: true, Until: minutes(40), Full: true, Generation: 2})
	// It replaces a scan in flight.
	flying := done.Begin(minutes(20), window()).Commit(more("c1"))
	p = flying.Resync(minutes(40))
	qt.Assert(t, p, qt.Equals, contract.Progress{Through: minutes(10), Scanning: true, Until: minutes(40), Full: true, Generation: 3})
	// And it does not move a window back either.
	qt.Assert(t, done.Resync(minutes(1)).Until, qt.Equals, minutes(10))
}

// After a cursor expired the scan starts again over the same window
// without the cursor, as a new scan.
func TestProgressExpire(t *testing.T) {
	t.Parallel()
	done := contract.Progress{}.Begin(minutes(10), window()).Commit(last("delta-1"))
	flying := done.Begin(minutes(40), window())
	p, gap := flying.Expire(minutes(41), window())
	qt.Assert(t, gap.IsZero(), qt.IsTrue)
	qt.Assert(t, p, qt.Equals, contract.Progress{
		Through: minutes(10), Scanning: true, Since: minutes(0), Until: minutes(40), Generation: 3, Expirations: 1,
	})
	// A continuation that expires in the middle of a scan drops the pages
	// read so far: the scan is read again from the start of its window.
	paged := flying.Commit(contract.Checked{Next: "c1", More: true, Truncated: true, Holes: make([]contract.Hole, 1)})
	p, gap = paged.Expire(minutes(41), window())
	qt.Assert(t, gap.IsZero(), qt.IsTrue)
	qt.Assert(t, p.Cursor, qt.Equals, contract.Cursor(""))
	qt.Assert(t, p.Pages, qt.Equals, 0)
	qt.Assert(t, p.Summary, qt.Equals, contract.ScanSummary{})
	qt.Assert(t, p.Since, qt.Equals, minutes(0))
	qt.Assert(t, p.Generation, qt.Equals, int64(3))
	// Without a scan in flight, one is begun first.
	p, gap = done.Expire(minutes(40), window())
	qt.Assert(t, gap.IsZero(), qt.IsTrue)
	qt.Assert(t, p, qt.Equals, contract.Progress{
		Through: minutes(10), Scanning: true, Since: minutes(0), Until: minutes(40), Generation: 3, Expirations: 1,
	})
	// The count adds up over scans.
	again, _ := p.Commit(last("delta-2")).Expire(minutes(50), window())
	qt.Assert(t, again.Expirations, qt.Equals, int64(2))
}

// A full scan has no lower bound to cut: it starts again whole, and is
// still full.
func TestProgressExpireOfAFullScan(t *testing.T) {
	t.Parallel()
	first := contract.Progress{}.Begin(minutes(10), window()).Commit(more("c1"))
	p, gap := first.Expire(minutes(11), window())
	qt.Assert(t, gap.IsZero(), qt.IsTrue)
	qt.Assert(t, p, qt.Equals, contract.Progress{Scanning: true, Until: minutes(10), Full: true, Generation: 2, Expirations: 1})
}

// The rebuild is bounded: a window that reaches further back than the
// rescan bound is cut to it, and the part cut off is reported as a gap.
func TestProgressExpireBoundsTheRebuild(t *testing.T) {
	t.Parallel()
	done := contract.Progress{}.Begin(minutes(0), window()).Commit(last("delta-1"))
	// Three days later the cursor is gone; the window would start ten
	// minutes before the last scan, and the bound is one day.
	now := minutes(3 * 24 * 60)
	p, gap := done.Expire(now, window())
	qt.Assert(t, p.Since, qt.Equals, now.Add(-24*time.Hour))
	qt.Assert(t, gap, qt.Equals, contract.Gap{From: minutes(-10), To: now.Add(-24 * time.Hour)})
	qt.Assert(t, p.Full, qt.IsFalse)
	// A window that starts exactly at the bound is not cut.
	exact := contract.Window{Overlap: 10 * time.Minute, Rescan: 3*24*time.Hour + 10*time.Minute}
	p, gap = done.Expire(now, exact)
	qt.Assert(t, gap.IsZero(), qt.IsTrue)
	qt.Assert(t, p.Since, qt.Equals, minutes(-10))
	// No bound, no cut.
	p, gap = done.Expire(now, contract.Window{Overlap: 10 * time.Minute})
	qt.Assert(t, gap.IsZero(), qt.IsTrue)
	qt.Assert(t, p.Since, qt.Equals, minutes(-10))
}

// Only a full scan with complete coverage shows that an object it did
// not list is gone.
func TestShowsAbsence(t *testing.T) {
	t.Parallel()
	m := manifest()
	full := contract.Progress{}.Begin(minutes(10), window()).Commit(last("d"))
	qt.Assert(t, full.ShowsAbsence(m, domain.CapabilityDelta), qt.IsTrue)
	for name, tc := range map[string]struct {
		progress   contract.Progress
		capability domain.AcquisitionCapability
	}{
		"still scanning":     {contract.Progress{}.Begin(minutes(10), window()).Commit(more("c")), domain.CapabilityDelta},
		"an incremental":     {full.Begin(minutes(20), window()).Commit(last("d")), domain.CapabilityDelta},
		"a selective search": {full, domain.CapabilitySearch},
		"cut short": {
			contract.Progress{}.Begin(minutes(10), window()).Commit(contract.Checked{Truncated: true}), domain.CapabilityDelta,
		},
		"with a hole": {
			contract.Progress{}.Begin(minutes(10), window()).Commit(contract.Checked{Holes: make([]contract.Hole, 1)}),
			domain.CapabilityDelta,
		},
		"never scanned":      {contract.Progress{}, domain.CapabilityDelta},
		"begun and not read": {contract.Progress{Full: true}, domain.CapabilityDelta},
		"a first with lookback": {
			contract.Progress{}.Begin(minutes(10), contract.Window{Lookback: time.Hour}).Commit(last("d")), domain.CapabilityDelta,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			qt.Assert(t, tc.progress.ShowsAbsence(m, tc.capability), qt.IsFalse)
		})
	}
	// A resynchronization is a full scan too.
	qt.Assert(t, full.Resync(minutes(30)).Commit(last("d")).ShowsAbsence(m, domain.CapabilityDelta), qt.IsTrue)
}

// Whatever the collector does and whatever the clock shows, the position
// never runs back, a window never ends before it starts, every scan has
// a number of its own, and two scans in a row leave nothing between them
// unless a rebuild reports the gap.
func TestProgressInvariantsProperty(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		w := contract.Window{
			Overlap:  time.Duration(rapid.IntRange(0, 30).Draw(t, "overlap")) * time.Minute,
			Lookback: time.Duration(rapid.IntRange(0, 2).Draw(t, "lookback")) * time.Hour,
			Rescan:   time.Duration(rapid.IntRange(0, 3).Draw(t, "rescan")) * time.Hour,
		}
		var p contract.Progress
		steps := rapid.IntRange(1, 40).Draw(t, "steps")
		for i := range steps {
			// The clock jumps both ways.
			now := minutes(rapid.IntRange(-600, 6000).Draw(t, fmt.Sprintf("now %d", i)))
			before := p
			var gap contract.Gap
			op := rapid.SampledFrom([]string{"begin", "more", "last", "expire", "resync"}).Draw(t, fmt.Sprintf("op %d", i))
			switch op {
			case "begin":
				p = p.Begin(now, w)
				if before.Scanning && p != before {
					t.Fatalf("Begin changed a scan in flight: %+v to %+v", before, p)
				}
			case "more":
				p = p.Commit(more(contract.Cursor(fmt.Sprintf("c%d", i))))
			case "last":
				p = p.Commit(last(contract.Cursor(fmt.Sprintf("d%d", i))))
			case "expire":
				p, gap = p.Expire(now, w)
			case "resync":
				p = p.Resync(now)
			}
			checkStep(t, op, before, p, gap, w)
		}
	})
}

// step is one step of a collector: what it did, the progress before and
// after, the gap an expiry reported and the window it ran with.
type step struct {
	op        string
	before, p contract.Progress
	gap       contract.Gap
	w         contract.Window
}

func checkStep(t *rapid.T, op string, before, p contract.Progress, gap contract.Gap, w contract.Window) {
	s := step{op: op, before: before, p: p, gap: gap, w: w}
	for _, check := range []func(step) string{neverBack, soundWindow, newScans, gaps, pages} {
		if msg := check(s); msg != "" {
			t.Fatalf("%s: %s\nbefore %+v\nafter  %+v", op, msg, before, p)
		}
	}
}

// neverBack: the position and the counters only move on.
func neverBack(s step) string {
	if s.p.Through.Before(s.before.Through) {
		return "Through moved back"
	}
	if s.p.Generation < s.before.Generation || s.p.Expirations < s.before.Expirations {
		return "a counter moved back"
	}
	return ""
}

// soundWindow: a scan in flight has a window that ends no earlier than
// it starts and no earlier than the source was read, and a full scan has
// no lower bound and starts without a cursor.
func soundWindow(s step) string {
	if s.p.Scanning && s.p.Since.After(s.p.Until) {
		return "the window starts after it ends"
	}
	if s.p.Scanning && s.p.Until.Before(s.p.Through) {
		return "the scan ends before Through"
	}
	if s.p.Full && (!s.p.Since.IsZero() || (s.p.Scanning && s.p.Pages == 0 && s.p.Cursor != "")) {
		return "a full scan has a lower bound or a cursor"
	}
	return ""
}

// newScans: a new scan has a number of its own and reaches back to the
// end of the last one, or reports what it leaves out.
func newScans(s step) string {
	started := s.p.Scanning && (!s.before.Scanning || s.op == "expire" || s.op == "resync")
	if !started {
		return ""
	}
	if s.p.Generation <= s.before.Generation {
		return "a new scan has the number of the one before"
	}
	if s.op == "resync" || s.before.Through.IsZero() || s.before.Scanning {
		return ""
	}
	if s.p.Since.After(s.before.Through) && (s.gap.IsZero() || !s.gap.To.Equal(s.p.Since)) {
		return "time after the last scan is left unread without a gap"
	}
	return ""
}

// gaps: only an expiry with a rescan bound reports a gap, and the gap
// ends where the cut window starts, the bound before the scan's end.
func gaps(s step) string {
	if s.gap.IsZero() {
		return ""
	}
	if s.op != "expire" || s.w.Rescan == 0 || !s.gap.From.Before(s.gap.To) {
		return "a gap that no bounded rebuild made"
	}
	if !s.gap.To.Equal(s.p.Since) || !s.p.Since.Equal(s.p.Until.Add(-s.w.Rescan)) {
		return "the gap does not end where the window starts"
	}
	return ""
}

// pages: the last page ends the scan and moves Through to its end; a
// page with more does neither.
func pages(s step) string {
	if !s.before.Scanning {
		return ""
	}
	if s.op == "last" && (s.p.Scanning || s.p.Through.Before(s.before.Until)) {
		return "the last page did not end the scan at its end"
	}
	if s.op == "more" && (!s.p.Scanning || !s.p.Through.Equal(s.before.Through)) {
		return "a page with more ended the scan or moved Through"
	}
	return ""
}
