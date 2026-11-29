// Package ids creates the random identifiers of durable entities. Entity IDs
// are UUIDv4 values from a cryptographic source (docs/data-model.md §2); a
// deterministic [Sequence] exists for tests that need reproducible IDs.
package ids

import (
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"uuid"
)

// Source creates new identifiers.
type Source interface {
	// NewUUID returns a new version 4 UUID.
	NewUUID() (uuid.UUID, error)
}

// Random returns a [Source] backed by [uuid.NewV4], which reads crypto/rand.
func Random() Source { return random{} }

type random struct{}

func (random) NewUUID() (uuid.UUID, error) { return uuid.NewV4(), nil }

// Sequence is a deterministic [Source] for tests. Each call derives the next
// UUID from the seed and a counter, so two sequences with the same seed yield
// the same identifiers. It is safe for concurrent use.
type Sequence struct {
	mu   sync.Mutex
	seed string
	n    uint64
}

// NewSequence returns a Sequence for seed.
func NewSequence(seed string) *Sequence { return &Sequence{seed: seed} }

// NewUUID returns the next identifier of the sequence as a valid UUIDv4.
func (s *Sequence) NewUUID() (uuid.UUID, error) {
	s.mu.Lock()
	s.n++
	n := s.n
	s.mu.Unlock()

	h := sha256.New()
	h.Write([]byte(s.seed))
	h.Write(binary.BigEndian.AppendUint64(nil, n))
	var id uuid.UUID
	copy(id[:], h.Sum(nil))
	id[6] = id[6]&0x0f | 0x40 // version 4
	id[8] = id[8]&0x3f | 0x80 // RFC 9562 variant
	return id, nil
}
