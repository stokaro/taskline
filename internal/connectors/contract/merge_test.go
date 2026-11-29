package contract_test

import (
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// state returns an observation of the object "a" with the version, the
// fingerprint and the update time; a deleted one is a tombstone.
func state(version, fp string, at time.Time) contract.Observation {
	return contract.Observation{ExternalID: "a", Version: version, UpdatedAt: at, Fingerprint: fp}
}

func tombstone(version string, at time.Time) contract.Observation {
	o := state(version, "gone", at)
	o.Deleted = true
	return o
}

func TestCompare(t *testing.T) {
	t.Parallel()
	held := contract.Known{Exists: true, Version: "r2", Fingerprint: "f2", UpdatedAt: minutes(2)}
	seen := func(k contract.Known) contract.Known { k.Seen = true; return k }
	deleted := func(k contract.Known) contract.Known { k.Deleted = true; return k }
	missing := func(k contract.Known) contract.Known { k.Missing = true; return k }
	for name, tc := range map[string]struct {
		known contract.Known
		obs   contract.Observation
		want  contract.Change
	}{
		"first evidence":                     {contract.Known{}, state("r1", "f1", minutes(1)), contract.ChangeNew},
		"tombstone of an unknown object":     {contract.Known{}, tombstone("r1", minutes(1)), contract.ChangeNone},
		"its repeat":                         {contract.Known{Seen: true}, tombstone("r1", minutes(1)), contract.ChangeNone},
		"an object made after its tombstone": {contract.Known{Seen: true}, state("r1", "f1", minutes(1)), contract.ChangeNew},
		"repeat of the current version":      {seen(held), state("r2", "f2", minutes(2)), contract.ChangeNone},
		"repeat of an older version":         {seen(held), state("r1", "f1", minutes(1)), contract.ChangeNone},
		"older version never seen":           {held, state("r1", "f1", minutes(1)), contract.ChangeStale},
		"older tombstone never seen":         {held, tombstone("r0", minutes(1)), contract.ChangeStale},
		"new content":                        {held, state("r3", "f3", minutes(3)), contract.ChangeChanged},
		"new content at the same time":       {held, state("r3", "f3", minutes(2)), contract.ChangeChanged},
		"new version, same content":          {held, state("r3", "f2", minutes(3)), contract.ChangeTouched},
		"return to a version seen before":    {seen(held), state("r1", "f1", minutes(3)), contract.ChangeChanged},
		"return to the same content, later":  {seen(held), state("r2", "f2", minutes(3)), contract.ChangeTouched},
		"deletion":                           {held, tombstone("r3", minutes(3)), contract.ChangeDeleted},
		"deletion at the same time":          {held, tombstone("r3", minutes(2)), contract.ChangeDeleted},
		"second tombstone":                   {deleted(held), tombstone("r3", minutes(3)), contract.ChangeTouched},
		"back after a deletion":              {deleted(held), state("r3", "f2", minutes(3)), contract.ChangeRestored},
		"back after a deletion, new content": {deleted(held), state("r3", "f3", minutes(3)), contract.ChangeRestored},
		"older state after a deletion":       {deleted(held), state("r1", "f1", minutes(1)), contract.ChangeStale},
		"listed again after it went missing": {seen(missing(held)), state("r2", "f2", minutes(2)), contract.ChangeRestored},
		"new state after it went missing":    {missing(held), state("r3", "f2", minutes(3)), contract.ChangeRestored},
		"deleted after it went missing":      {missing(held), tombstone("r3", minutes(3)), contract.ChangeDeleted},
		"older repeat while missing":         {seen(missing(held)), state("r1", "f1", minutes(1)), contract.ChangeNone},
		"repeated tombstone while missing":   {seen(missing(deleted(held))), tombstone("r2", minutes(2)), contract.ChangeNone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			qt.Assert(t, contract.Compare(tc.known, tc.obs), qt.Equals, tc.want)
		})
	}
}

func TestMaterial(t *testing.T) {
	t.Parallel()
	want := map[contract.Change]bool{
		contract.ChangeNew: true, contract.ChangeChanged: true, contract.ChangeDeleted: true, contract.ChangeRestored: true,
		contract.ChangeMissing: true, contract.ChangeNone: false, contract.ChangeStale: false, contract.ChangeTouched: false,
	}
	for _, c := range contract.Changes() {
		qt.Assert(t, c.Material(), qt.Equals, want[c], qt.Commentf("change %s", c))
	}
	qt.Assert(t, contract.Changes(), qt.HasLen, len(want))
}

func TestApply(t *testing.T) {
	t.Parallel()
	first := state("r1", "f1", minutes(1))
	known, change := contract.Apply(contract.Known{}, first)
	qt.Assert(t, change, qt.Equals, contract.ChangeNew)
	qt.Assert(t, known, qt.Equals, contract.Known{Exists: true, Seen: true, Version: "r1", Fingerprint: "f1", UpdatedAt: minutes(1)})

	// A stale state is recorded as seen and moves nothing.
	later, _ := contract.Apply(known, state("r3", "f3", minutes(3)))
	stale, change := contract.Apply(withSeen(later, false), state("r2", "f2", minutes(2)))
	qt.Assert(t, change, qt.Equals, contract.ChangeStale)
	qt.Assert(t, stale, qt.Equals, later)

	// A deletion marks the evidence; a restoration clears both marks.
	gone, change := contract.Apply(withSeen(later, false), tombstone("r4", minutes(4)))
	qt.Assert(t, change, qt.Equals, contract.ChangeDeleted)
	qt.Assert(t, gone.Deleted, qt.IsTrue)
	qt.Assert(t, gone.Version, qt.Equals, "r4")
	back, change := contract.Apply(withSeen(gone, false), state("r5", "f3", minutes(5)))
	qt.Assert(t, change, qt.Equals, contract.ChangeRestored)
	qt.Assert(t, back.Deleted, qt.IsFalse)
	lost := back
	lost.Missing = true
	found, change := contract.Apply(lost, state("r5", "f3", minutes(5)))
	qt.Assert(t, change, qt.Equals, contract.ChangeRestored)
	qt.Assert(t, found.Missing, qt.IsFalse)
	qt.Assert(t, found, qt.Equals, back)

	// A tombstone of an object the store never held stores no evidence,
	// and its version goes on record all the same.
	none, change := contract.Apply(contract.Known{}, tombstone("r1", minutes(1)))
	qt.Assert(t, change, qt.Equals, contract.ChangeNone)
	qt.Assert(t, none, qt.Equals, contract.Known{Seen: true})
	// So the tombstone read again, after the object was made anew within
	// the same tick of the source's clock, is a repeat and deletes
	// nothing.
	made, change := contract.Apply(contract.Known{}, state("r2", "f2", minutes(1)))
	qt.Assert(t, change, qt.Equals, contract.ChangeNew)
	again, change := contract.Apply(withSeen(made, true), tombstone("r1", minutes(1)))
	qt.Assert(t, change, qt.Equals, contract.ChangeNone)
	qt.Assert(t, again, qt.Equals, made)
	// Without the record the same tombstone would mark it deleted.
	qt.Assert(t, contract.Compare(withSeen(made, false), tombstone("r1", minutes(1))), qt.Equals, contract.ChangeDeleted)
}

func withSeen(k contract.Known, seen bool) contract.Known {
	k.Seen = seen
	return k
}

// store is the evidence of one object as a store keeps it: the current
// state and the versions on record.
type store struct {
	known    contract.Known
	versions map[string]bool
	material int
}

func (s *store) apply(obs contract.Observation) contract.Change {
	if s.versions == nil {
		s.versions = map[string]bool{}
	}
	next, change := contract.Apply(withSeen(s.known, s.versions[obs.Version]), obs)
	s.versions[obs.Version] = true
	s.known = withSeen(next, false)
	if change.Material() {
		s.material++
	}
	return change
}

// history draws the states of one object: each has a version of its own,
// and a later one never has an earlier update time. Some share a time, as
// a source with a coarse clock gives them; some are tombstones; some
// repeat the content of the one before.
func history(t *rapid.T) []contract.Observation {
	n := rapid.IntRange(1, 8).Draw(t, "states")
	out := make([]contract.Observation, 0, n)
	at := 0
	for i := range n {
		at += rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("step %d", i))
		version := fmt.Sprintf("r%d", i+1)
		if rapid.IntRange(0, 4).Draw(t, fmt.Sprintf("kind %d", i)) == 0 {
			out = append(out, tombstone(version, minutes(at)))
			continue
		}
		out = append(out, state(version, fmt.Sprintf("f%d", rapid.IntRange(1, 3).Draw(t, fmt.Sprintf("content %d", i))), minutes(at)))
	}
	return out
}

// Whatever was stored, storing it again changes nothing: a duplicated
// event, an overlapping window and a page read again after a crash all
// leave the evidence as it is.
func TestApplyIsIdempotentProperty(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		states := history(t)
		var s store
		for _, obs := range states {
			s.apply(obs)
		}
		before, material := s.known, s.material
		replay := rapid.Permutation(states).Draw(t, "replay")
		for _, obs := range replay {
			change := s.apply(obs)
			if change != contract.ChangeNone {
				t.Fatalf("the repeat of %s was stored as %s", obs.Version, change)
			}
		}
		if s.known != before || s.material != material {
			t.Fatalf("a replay moved the evidence from %+v to %+v", before, s.known)
		}
	})
}

// States with distinct update times end in the latest one in whatever
// order they arrive, and a deletion is never undone by a state from
// before it.
func TestApplyConvergesOnTheLatestStateProperty(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(t, "states")
		states := make([]contract.Observation, 0, n)
		for i := range n {
			version := fmt.Sprintf("r%d", i+1)
			if rapid.IntRange(0, 4).Draw(t, fmt.Sprintf("kind %d", i)) == 0 {
				states = append(states, tombstone(version, minutes(i)))
				continue
			}
			states = append(states, state(version, fmt.Sprintf("f%d", rapid.IntRange(1, 3).Draw(t, fmt.Sprintf("content %d", i))), minutes(i)))
		}
		// The object exists before the states arrive, so a tombstone
		// always has something to mark.
		var s store
		s.apply(state("r0", "f0", minutes(-1)))
		for _, obs := range rapid.Permutation(states).Draw(t, "arrival") {
			s.apply(obs)
		}
		last := states[len(states)-1]
		if s.known.Version != last.Version || s.known.Deleted != last.Deleted || !s.known.UpdatedAt.Equal(last.UpdatedAt) {
			t.Fatalf("the evidence ended at %+v; the latest state is %s", s.known, last.Version)
		}
		if !last.Deleted && s.known.Fingerprint != last.Fingerprint {
			t.Fatalf("the evidence has the content %s; the latest state has %s", s.known.Fingerprint, last.Fingerprint)
		}
	})
}

// In the order the source made them, every state that changes the content
// is stored as exactly one material change, and one that repeats the
// content of the state before is stored as none.
func TestApplyCountsEachChangeOnceProperty(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		states := history(t)
		var s store
		want, exists, deleted, fp := 0, false, false, ""
		for _, obs := range states {
			switch {
			case !exists && obs.Deleted:
			case !exists, deleted != obs.Deleted, !obs.Deleted && obs.Fingerprint != fp:
				want++
				exists, deleted, fp = true, obs.Deleted, obs.Fingerprint
			}
			s.apply(obs)
			// Reading the same state again in between, as an overlap
			// does, adds nothing.
			if rapid.Bool().Draw(t, "repeat "+obs.Version) {
				s.apply(obs)
			}
		}
		if s.material != want {
			t.Fatalf("stored %d material changes; the history has %d", s.material, want)
		}
	})
}
