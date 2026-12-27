package application

import (
	"encoding/binary"
	"io"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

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
