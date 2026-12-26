package keyrouting

import (
	"cmp"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// Standing is what the pool knows of one credential when it ranks the
// grants of a decision: whether the user's state and the health let it
// serve an attempt now ([domain.AvailabilityAt]) and its routing priority,
// lower first.
type Standing struct {
	Availability domain.CredentialAvailability
	Priority     int
}

// Excluded is a granted credential that cannot serve the attempt now.
type Excluded struct {
	Credential domain.CredentialID
	Reason     domain.CredentialExclusion
	// Until is when it may serve again on its own, and zero when only the
	// user can make it usable.
	Until time.Time
}

// Ranking is the order in which a dispatch tries the grants of one
// decision, and why the others wait.
type Ranking struct {
	// Usable lists the grants to try, in order: credentials with no
	// restriction first, then those that may serve only as the one probe
	// of their recovery, each by priority and then by ID.
	Usable []Grant
	// Excluded lists the granted credentials that cannot serve now, by ID.
	Excluded []Excluded
	// NextRetry is the earliest time an excluded credential may serve on
	// its own, when no grant is usable; zero when one is, or when every
	// exclusion waits for the user.
	NextRetry time.Time
}

// Rank orders the grants of a decision by their standing. It only orders
// and filters: a credential the decision refused has no grant, so no
// standing can bring it back. A grant whose credential has no standing is
// unmanaged, with no secret, state or health, and is excluded.
func Rank(grants []Grant, standing map[domain.CredentialID]Standing) Ranking {
	type entry struct {
		g     Grant
		probe bool
		prio  int
	}
	var (
		usable []entry
		out    Ranking
	)
	for i := range grants {
		g := &grants[i]
		s, ok := standing[g.CredentialID()]
		switch {
		case !ok:
			out.Excluded = append(out.Excluded, Excluded{Credential: g.CredentialID(), Reason: domain.ExcludedUnmanaged})
		case !s.Availability.Usable:
			out.Excluded = append(out.Excluded, Excluded{
				Credential: g.CredentialID(), Reason: s.Availability.Reason, Until: s.Availability.Until,
			})
		default:
			usable = append(usable, entry{g: *g, probe: s.Availability.Probe, prio: s.Priority})
		}
	}
	slices.SortStableFunc(usable, func(a, b entry) int {
		if a.probe != b.probe {
			if a.probe {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.prio, b.prio), cmp.Compare(a.g.CredentialID().String(), b.g.CredentialID().String()))
	})
	for i := range usable {
		out.Usable = append(out.Usable, usable[i].g)
	}
	slices.SortFunc(out.Excluded, func(a, b Excluded) int {
		return cmp.Compare(a.Credential.String(), b.Credential.String())
	})
	if len(out.Usable) == 0 {
		for _, e := range out.Excluded {
			if !e.Until.IsZero() && (out.NextRetry.IsZero() || e.Until.Before(out.NextRetry)) {
				out.NextRetry = e.Until
			}
		}
	}
	return out
}
