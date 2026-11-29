package contract

import (
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// Window bounds the time range of the scans of one resource.
type Window struct {
	// Overlap is how far before the end of the last finished scan the
	// next one starts, so an update the source reported late, or stamped
	// just before that end, is read again and deduplicated rather than
	// lost.
	Overlap time.Duration
	// Lookback bounds the first scan of a resource: it reads what
	// changed in that long before it began. Zero reads the whole
	// resource.
	Lookback time.Duration
	// Rescan bounds the rebuild after a cursor expired: the rebuild
	// reads at most that long back from when the scan began. Zero does
	// not bound it.
	Rescan time.Duration
}

// DefaultWindow is the window of a source whose policy names none: scans
// overlap by ten minutes, the first one reads the whole resource, and a
// rebuild after an expired cursor reads 30 days back.
func DefaultWindow() Window {
	return Window{Overlap: 10 * time.Minute, Rescan: 30 * 24 * time.Hour}
}

// Check reports a window with a negative duration.
func (w Window) Check() error {
	if w.Overlap < 0 || w.Lookback < 0 || w.Rescan < 0 {
		return errors.New("a scan window has no negative overlap, lookback or rescan bound")
	}
	return nil
}

// Gap is a part of a resource's history that a rebuild after an expired
// cursor does not read, because it lies before the rescan bound. It is a
// hole in coverage that the collector records; the zero Gap is none.
type Gap struct{ From, To time.Time }

// IsZero reports whether g is no gap.
func (g Gap) IsZero() bool { return g.From.IsZero() && g.To.IsZero() }

// Progress is the durable position of the collection of one resource:
// the adapter's cursor, how far finished scans have read, and the scan
// in flight. It is a value: every step returns the next one, and the
// collector stores a step in the transaction that stores the page it
// belongs to, so the position never runs ahead of the evidence
// (docs/connectors-and-agents.md §2). A crash between reading a page and
// committing it leaves the Progress where it was, the page is read again
// from the same cursor, and [Compare] drops what was already stored.
type Progress struct {
	// Cursor is the adapter's position: the continuation of the scan in
	// flight, or where the next scan reads on.
	Cursor Cursor
	// Through is when the last finished scan began: finished scans have
	// read the resource through it. It is zero before the first scan
	// finishes and never moves back. It says how far the source was
	// read, not how much of it was covered: the collector judges coverage
	// by the scan's summary ([Manifest.ScanCoverage]).
	Through time.Time
	// Scanning reports that a scan is in flight. Since, Until, Full,
	// Pages and Summary describe it; once it finished they describe the
	// last scan until the next one begins.
	Scanning bool
	// Since and Until are the scan's window ([Request]).
	Since time.Time
	Until time.Time
	// Full reports a scan that reads the resource from its start, with
	// no lower bound and no cursor: a first import or a
	// resynchronization. Only such a scan can show that an object is
	// gone by not listing it.
	Full bool
	// Generation counts the scans begun, restarts after an expired
	// cursor included. It names a scan.
	Generation int64
	// Pages counts the pages of the scan that were committed.
	Pages int
	// Summary adds up the committed pages of the scan.
	Summary ScanSummary
	// Expirations counts the cursors that expired, over all scans.
	Expirations int64
}

// Begin returns the progress with a scan in flight at now. A scan that is
// already in flight is kept as it is, so a collector that restarts
// resumes it from its cursor with its window instead of starting again.
//
// A new scan ends at now, or at Through when the clock stands before it,
// so a clock set back never moves a window back. It starts the overlap
// before Through; the first scan starts the lookback before now, or has
// no lower bound when the lookback is zero.
func (p Progress) Begin(now time.Time, w Window) Progress {
	if p.Scanning {
		return p
	}
	next := p.start(now)
	if p.Through.IsZero() {
		if w.Lookback > 0 {
			next.Since = next.Until.Add(-w.Lookback)
		}
	} else {
		next.Since = p.Through.Add(-w.Overlap)
	}
	next.Full = next.Since.IsZero() && next.Cursor == ""
	return next
}

// Resync returns the progress with a full scan in flight at now: no
// cursor and no lower bound, in place of any scan that was in flight. It
// is the full resynchronization of a resource; the evidence already
// stored stays, and [Compare] drops what the scan reads again.
func (p Progress) Resync(now time.Time) Progress {
	next := p.start(now)
	next.Cursor, next.Full = "", true
	return next
}

// start returns p with a new, empty scan that ends at now, or at Through
// when the clock stands before it.
func (p Progress) start(now time.Time) Progress {
	next := p
	next.Scanning, next.Full = true, false
	next.Since, next.Until = time.Time{}, now
	if now.Before(p.Through) {
		next.Until = p.Through
	}
	next.Generation++
	next.Pages, next.Summary = 0, ScanSummary{}
	return next
}

// Request returns the request for the next page of the scan in flight.
func (p Progress) Request(src Source, access Access, limit int) Request {
	return Request{Source: src, Access: access, Cursor: p.Cursor, Since: p.Since, Until: p.Until, Limit: limit}
}

// Commit returns the progress after the page was stored: the cursor
// moves to the page's, and a page without more ends the scan, which
// moves Through to the scan's end. The collector stores the result in
// the transaction that stores the page's evidence. Without a scan in
// flight there is no page to commit, and the progress is returned as it
// is.
func (p Progress) Commit(c Checked) Progress {
	if !p.Scanning {
		return p
	}
	next := p
	next.Cursor = c.Next
	next.Pages++
	next.Summary.Truncated = p.Summary.Truncated || c.Truncated
	next.Summary.Holes += len(c.Holes)
	if c.More {
		return next
	}
	next.Scanning = false
	if next.Until.After(next.Through) {
		next.Through = next.Until
	}
	return next
}

// Expire returns the progress after the source refused the cursor as
// expired ([ClassCursorExpired]): the cursor is dropped, and the scan
// starts again as a new one over the same window, which the adapter then
// reads by listing. A scan that was not in flight is begun first.
//
// The rebuild is bounded: when the window starts more than the rescan
// bound before the scan's end, it is cut to that bound, and the part cut
// off is returned as a [Gap] for the collector to record. A full scan has
// no lower bound to cut and starts again whole. Nothing stored is
// deleted: the rebuild reads evidence again and [Compare] drops what is
// there.
func (p Progress) Expire(now time.Time, w Window) (Progress, Gap) {
	next := p.Begin(now, w)
	next.Cursor = ""
	next.Generation++
	next.Pages, next.Summary = 0, ScanSummary{}
	next.Expirations++
	var gap Gap
	if bound := next.Until.Add(-w.Rescan); w.Rescan > 0 && !next.Since.IsZero() && next.Since.Before(bound) {
		gap = Gap{From: next.Since, To: bound}
		next.Since = bound
	}
	next.Full = next.Since.IsZero()
	return next, gap
}

// ShowsAbsence reports whether the scan that just finished shows that an
// object of the resource it did not list is gone: it read the resource
// from its start, through a capability of the manifest that enumerates,
// and nothing cut it short or fell out of it. Any other scan says
// nothing about what it did not list, and an unavailable source never
// proves a deletion (docs/quality-and-testing.md §8.1).
func (p Progress) ShowsAbsence(m Manifest, c domain.AcquisitionCapability) bool {
	return !p.Scanning && p.Full && p.Pages > 0 && m.ScanCoverage(c, p.Summary) == CoverageComplete
}
