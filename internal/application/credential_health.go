package application

import (
	"context"
	"encoding/binary"
	"io"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// CredentialLease is a credential reserved for one attempt: the
// generation the attempt runs under, which its outcome must name
// ([Service.RecordCredentialOutcome]), and whether it is the one probe of
// the credential's recovery.
type CredentialLease struct {
	Credential domain.CredentialID
	Generation int64
	Probe      bool
}

// LeaseCredential reserves a credential for one attempt at the current
// time, from its stored state and health in one write transaction. A
// credential that the user's state or its health excludes is refused with
// an error classified [ErrCredentialUnavailable] that carries the reason
// and the time it may serve again ([CredentialUnavailableError]). A
// credential due for a probe serves it alone: its lease starts now, so
// a concurrent attempt finds the probe in flight and is refused until the
// probe ends or its lease does. The core's dispatch calls it for each
// ranked grant in turn; it runs for no actor.
func (s *Service) LeaseCredential(ctx context.Context, ws domain.WorkspaceID, id domain.CredentialID) (CredentialLease, error) {
	var out CredentialLease
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		m, err := tx.ManagedCredential(ctx, ws, id)
		if err != nil {
			return err
		}
		now := s.now()
		a := domain.AvailabilityAt(m.Control, m.Health, now)
		if !a.Usable {
			return errx.Classify(&CredentialUnavailableError{Reason: a.Reason, Until: a.Until}, ErrCredentialUnavailable)
		}
		out = CredentialLease{Credential: id, Generation: m.Control.Generation(), Probe: a.Probe}
		if !a.Probe {
			return nil
		}
		h, err := m.Health.TakeProbe(now, s.healthPolicy().ProbeLease)
		if err != nil {
			return err
		}
		return tx.UpdateCredentialHealth(ctx, h, m.Health.Revision())
	})
	if err != nil {
		return CredentialLease{}, err
	}
	return out, nil
}

// RecordCredentialOutcome applies the outcome of an attempt to the
// credential's health ([domain.CredentialHealth.Apply]) and returns the
// credential as it is then. An outcome of an earlier generation changes
// nothing, so an attempt that began before the user paused, disabled,
// deleted, retried or replaced the key cannot undo that. The user's state
// is never changed here: health recovery never enables a disabled or
// deleted credential. It runs for no actor and writes no receipt or audit
// record; the health is observed state.
func (s *Service) RecordCredentialOutcome(
	ctx context.Context, ws domain.WorkspaceID, id domain.CredentialID, o domain.CredentialOutcome,
) (ManagedCredential, error) {
	u, jerr := s.jitter()
	if jerr != nil {
		return ManagedCredential{}, jerr
	}
	var out ManagedCredential
	err := s.store.Update(ctx, func(ctx context.Context, tx Tx) error {
		m, err := tx.ManagedCredential(ctx, ws, id)
		if err != nil {
			return err
		}
		if o.At.IsZero() {
			o.At = s.now()
		}
		h, changed, err := m.Health.Apply(o, s.healthPolicy(), u)
		if err != nil {
			return err
		}
		out = ManagedCredential{Control: m.Control, Health: h}
		if !changed {
			return nil
		}
		return tx.UpdateCredentialHealth(ctx, h, m.Health.Revision())
	})
	if err != nil {
		return ManagedCredential{}, err
	}
	return out, nil
}

// ErrCredentialUnavailable classifies a credential that cannot serve an
// attempt now ([CredentialUnavailableError]).
var ErrCredentialUnavailable = errx.NewSentinel("credential unavailable")

// CredentialUnavailableError says why a credential cannot serve an
// attempt and when it may serve again on its own; Until is zero when only
// the user can make it usable.
type CredentialUnavailableError struct {
	Reason domain.CredentialExclusion
	Until  time.Time
}

func (e *CredentialUnavailableError) Error() string {
	msg := "the credential is unavailable: " + string(e.Reason)
	if !e.Until.IsZero() {
		msg += " until " + e.Until.UTC().Format("2006-01-02T15:04:05Z")
	}
	return msg
}

// healthPolicy returns the configured policy, or the default one.
func (s *Service) healthPolicy() domain.HealthPolicy {
	if s.health.Check() != nil {
		return domain.DefaultHealthPolicy()
	}
	return s.health
}

// jitter returns a point in [0, 1) from the service's random source,
// which chooses a backoff delay inside its window.
func (s *Service) jitter() (float64, error) {
	var b [8]byte
	if _, err := io.ReadFull(s.random, b[:]); err != nil {
		return 0, errx.Wrap("read the backoff jitter", err)
	}
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53), nil
}
