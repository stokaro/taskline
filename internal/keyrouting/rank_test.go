package keyrouting_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// TestRank checks the order of the usable grants (unrestricted ones by
// priority, then probes), the exclusions with their reasons, and the next
// retry when nothing is usable.
func TestRank(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	var none domain.OrganizationID
	keys := make([]domain.CredentialEligibility, 6)
	for i := range keys {
		keys[i] = w.key(c, i+1, none)
	}
	d, err := keyrouting.Decide(keys, w.request(typed(none)))
	c.Assert(err, qt.IsNil)
	grants := d.Grants()
	c.Assert(grants, qt.HasLen, len(keys))
	soon, later := created.Add(time.Minute), created.Add(time.Hour)
	usable := domain.CredentialAvailability{Usable: true}
	standing := map[domain.CredentialID]keyrouting.Standing{
		keys[0].ID(): {Availability: domain.CredentialAvailability{Usable: true, Probe: true}, Priority: 0},
		keys[1].ID(): {Availability: usable, Priority: 5},
		keys[2].ID(): {Availability: usable, Priority: 1},
		keys[3].ID(): {Availability: domain.CredentialAvailability{Reason: domain.ExcludedBackoff, Until: later}},
		keys[4].ID(): {Availability: domain.CredentialAvailability{Reason: domain.ExcludedDisabled}},
		// keys[5] has no control: unmanaged.
	}
	r := keyrouting.Rank(grants, standing)
	var order []string
	for _, g := range r.Usable {
		order = append(order, g.CredentialID().String())
	}
	c.Assert(order, qt.DeepEquals, []string{keys[2].ID().String(), keys[1].ID().String(), keys[0].ID().String()},
		qt.Commentf("unrestricted by priority, the probe last"))
	c.Assert(len(r.Excluded), qt.Equals, 3)
	for i, want := range []keyrouting.Excluded{
		{Credential: keys[3].ID(), Reason: domain.ExcludedBackoff, Until: later},
		{Credential: keys[4].ID(), Reason: domain.ExcludedDisabled},
		{Credential: keys[5].ID(), Reason: domain.ExcludedUnmanaged},
	} {
		c.Check(r.Excluded[i] == want, qt.IsTrue, qt.Commentf("exclusion %d: %+v", i, r.Excluded[i]))
	}
	c.Assert(r.NextRetry.IsZero(), qt.IsTrue, qt.Commentf("a usable grant needs no retry time"))

	// Nothing usable: the earliest automatic end is the next retry, and an
	// exclusion that waits for the user has none.
	standing = map[domain.CredentialID]keyrouting.Standing{
		keys[0].ID(): {Availability: domain.CredentialAvailability{Reason: domain.ExcludedPaused, Until: later}},
		keys[1].ID(): {Availability: domain.CredentialAvailability{Reason: domain.ExcludedProbeInFlight, Until: soon}},
		keys[2].ID(): {Availability: domain.CredentialAvailability{Reason: domain.ExcludedNeedsAttention}},
	}
	r = keyrouting.Rank(grants, standing)
	c.Assert(r.Usable, qt.HasLen, 0)
	c.Assert(r.NextRetry, qt.Equals, soon)

	standing = map[domain.CredentialID]keyrouting.Standing{
		keys[0].ID(): {Availability: domain.CredentialAvailability{Reason: domain.ExcludedDeleted}},
	}
	r = keyrouting.Rank(grants[:1], standing)
	c.Assert(r.NextRetry.IsZero(), qt.IsTrue, qt.Commentf("only the user can bring a deleted key back"))
}

// TestRankAddsNoCredential checks that a standing for a credential the
// decision refused grants nothing.
func TestRankAddsNoCredential(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	var none domain.OrganizationID
	general, acme := w.key(c, 1, none), w.key(c, 2, w.acme)
	d, err := keyrouting.Decide([]domain.CredentialEligibility{general, acme}, w.request(typed(none)))
	c.Assert(err, qt.IsNil)
	usable := keyrouting.Standing{Availability: domain.CredentialAvailability{Usable: true}}
	r := keyrouting.Rank(d.Grants(), map[domain.CredentialID]keyrouting.Standing{general.ID(): usable, acme.ID(): usable})
	c.Assert(r.Usable, qt.HasLen, 1)
	c.Assert(r.Usable[0].CredentialID(), qt.Equals, general.ID(), qt.Commentf("the Acme key was refused for a personal note"))
	c.Assert(r.Excluded, qt.HasLen, 0)
}
