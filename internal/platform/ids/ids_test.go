package ids_test

import (
	"sync"
	"testing"
	"uuid"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/platform/ids"
)

// isV4 reads the version nibble of octet 6 and the variant bits of octet 8
// (RFC 9562 §4.1, §4.2); the standard uuid package does not expose them.
func isV4(u uuid.UUID) bool { return u[6]>>4 == 4 && u[8]&0xc0 == 0x80 }

func TestRandomReturnsDistinctVersion4(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	src := ids.Random()
	seen := map[uuid.UUID]bool{}
	for range 1000 {
		id, err := src.NewUUID()
		c.Assert(err, qt.IsNil)
		c.Assert(isV4(id), qt.IsTrue, qt.Commentf("%s is not a version 4 RFC 9562 UUID", id))
		c.Assert(seen[id], qt.IsFalse, qt.Commentf("duplicate %s", id))
		seen[id] = true
	}
}

func TestSequenceIsDeterministicAndValid(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		seed := rapid.String().Draw(t, "seed")
		count := rapid.IntRange(1, 50).Draw(t, "count")

		a, b := ids.NewSequence(seed), ids.NewSequence(seed)
		seen := map[uuid.UUID]bool{}
		for range count {
			x, err := a.NewUUID()
			if err != nil {
				t.Fatal(err)
			}
			y, err := b.NewUUID()
			if err != nil {
				t.Fatal(err)
			}
			if x != y {
				t.Fatalf("sequences with seed %q diverged: %s != %s", seed, x, y)
			}
			if !isV4(x) {
				t.Fatalf("%s is not a version 4 RFC 9562 UUID", x)
			}
			if seen[x] {
				t.Fatalf("duplicate %s", x)
			}
			seen[x] = true
		}
	})
}

func TestSequencesWithDifferentSeedsDiffer(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	x, err := ids.NewSequence("a").NewUUID()
	c.Assert(err, qt.IsNil)
	y, err := ids.NewSequence("b").NewUUID()
	c.Assert(err, qt.IsNil)
	c.Assert(x, qt.Not(qt.Equals), y)
}

func TestSequenceIsSafeForConcurrentUse(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	seq := ids.NewSequence("concurrent")
	var (
		mu   sync.Mutex
		seen = map[uuid.UUID]bool{}
		wg   sync.WaitGroup
	)
	for range 8 {
		wg.Go(func() {
			for range 100 {
				id, err := seq.NewUUID()
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				seen[id] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	c.Assert(seen, qt.HasLen, 800)
}

// TestSequenceValuesAreStable pins the derivation: fixtures in other
// packages are written against these identifiers, so a change here must be
// deliberate.
func TestSequenceValuesAreStable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	seq := ids.NewSequence("golden")
	for _, want := range []string{"c45ad6b8-8ce1-4091-b731-bd58141dd825", "b41a2c36-95e9-46fe-9c4d-e8ca2187eaca"} {
		id, err := seq.NewUUID()
		c.Assert(err, qt.IsNil)
		c.Assert(id.String(), qt.Equals, want)
	}
}
