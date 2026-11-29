package contract

import "time"

// Known is what the store holds of a source object when an observation
// of it arrives. Deduplication is by the connection, the object's
// external ID and its version (docs/connectors-and-agents.md §2); the
// store looks all three up and [Compare] decides.
type Known struct {
	// Exists reports that the store has evidence of the object.
	Exists bool
	// Seen reports that the store has the observation's version of the
	// object on record. The record of versions is kept apart from the
	// evidence: it also holds the tombstone of an object the store never
	// held, so that a repeat of that tombstone, read again after the
	// object appeared, is still known as a repeat.
	Seen bool
	// Version, Fingerprint and UpdatedAt are those of the state the store
	// holds as current.
	Version     string
	Fingerprint string
	UpdatedAt   time.Time
	// Deleted reports that the current state is a tombstone.
	Deleted bool
	// Missing reports an object that an exhaustive scan no longer
	// listed, or whose resource the identity can no longer read. Its
	// evidence is kept and marked unavailable.
	Missing bool
}

// Change says what an observation does to the stored evidence of its
// object.
type Change string

// Changes.
const (
	// ChangeNone is an observation that stores nothing: a repeat of a
	// version that is on record, or a tombstone of an object the store
	// never held.
	ChangeNone Change = "none"
	// ChangeStale is a state older than the current one that arrives
	// late. Its version is recorded as seen and the current state stays.
	ChangeStale Change = "stale"
	// ChangeNew is the first evidence of an object.
	ChangeNew Change = "new"
	// ChangeTouched is a new version whose relevant content equals the
	// current one: the version, the URL and the times move on, and
	// nothing downstream is invalidated.
	ChangeTouched Change = "touched"
	// ChangeChanged is a new state with other relevant content.
	ChangeChanged Change = "changed"
	// ChangeDeleted is the source's word that the object is gone. The
	// evidence is marked, never erased, and no task is touched.
	ChangeDeleted Change = "deleted"
	// ChangeRestored is an object that is there again after it was
	// deleted or went missing.
	ChangeRestored Change = "restored"
	// ChangeMissing is an object that a full scan with complete coverage
	// no longer lists ([Progress.ShowsAbsence]). The collector records
	// it at the end of such a scan; [Compare] never returns it, since no
	// observation says it. The evidence is kept and marked unavailable:
	// an object that is missing is not proof that its work is done.
	ChangeMissing Change = "missing"
)

// Changes returns every change.
func Changes() []Change {
	return []Change{
		ChangeNone, ChangeStale, ChangeNew, ChangeTouched, ChangeChanged, ChangeDeleted, ChangeRestored, ChangeMissing,
	}
}

// Material reports whether the change is one that work derived from the
// evidence must hear of: new evidence, changed content, and an object
// that went away or came back.
func (c Change) Material() bool {
	return c == ChangeNew || c == ChangeChanged || c == ChangeDeleted || c == ChangeRestored || c == ChangeMissing
}

// Compare decides what the observation does to the evidence the store
// holds of its object.
//
// A version on record that is not newer than the current state is a
// repeat, of a duplicated event, an overlapping window or a page read
// again after a crash, and stores nothing; when the object had gone
// missing the repeat shows it is back. A state older than the current
// one is stale, so events that arrive out of order end in the state with
// the latest update time whatever the order. A version on record that is
// newer than the current state is a real return to an earlier state and
// is judged like any other. Two states with the same update time are
// taken in the order they arrive, and the record of seen versions keeps a
// repeat of the first from replacing the second.
func Compare(known Known, obs Observation) Change {
	if !known.Exists {
		// A tombstone of an object the store never held changes nothing,
		// seen before or not.
		if obs.Deleted {
			return ChangeNone
		}
		return ChangeNew
	}
	if known.Seen && !obs.UpdatedAt.After(known.UpdatedAt) {
		if known.Missing && !obs.Deleted && obs.Version == known.Version {
			return ChangeRestored
		}
		return ChangeNone
	}
	if obs.UpdatedAt.Before(known.UpdatedAt) {
		return ChangeStale
	}
	if obs.Deleted {
		if known.Deleted {
			return ChangeTouched
		}
		return ChangeDeleted
	}
	if known.Deleted || known.Missing {
		return ChangeRestored
	}
	if obs.Fingerprint == known.Fingerprint {
		return ChangeTouched
	}
	return ChangeChanged
}

// Apply returns the state the store holds after the observation, and the
// change that led to it. It is [Compare] together with the bookkeeping
// every store does the same way: the observation's version is on record
// afterwards, whatever the change, and the current state moves only on a
// change that is neither none nor stale. The store calls it for each
// observation in the order of the page, with Seen read for that
// observation's version.
//
// The version of a tombstone of an object the store never held goes on
// record as well, without evidence. Otherwise a source that deletes an
// object and makes it again within one tick of its clock would have the
// tombstone, read again after a crash or in an overlapping window, mark
// the new object deleted.
func Apply(known Known, obs Observation) (Known, Change) {
	change := Compare(known, obs)
	next := known
	next.Seen = true
	// A repeat that shows a missing object again is ChangeRestored, so a
	// change that is none or stale moves nothing of the current state.
	if change != ChangeNone && change != ChangeStale {
		next.Exists = true
		next.Version, next.Fingerprint, next.UpdatedAt = obs.Version, obs.Fingerprint, obs.UpdatedAt
		next.Deleted, next.Missing = obs.Deleted, false
	}
	return next, change
}
