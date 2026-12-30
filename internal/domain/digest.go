package domain

import (
	"slices"
	"time"
)

// DigestCadence is the minimum elapsed time between a channel's digests.
// The zero value preserves channels registered without this option.
type DigestCadence string

const digestField = "digest_cadence"

// DigestCadences lists the supported explicit settings.
func DigestCadences() []DigestCadence { return []DigestCadence{"off", "hourly", "daily", "weekly"} }

// Valid accepts unset or an explicit cadence.
func (d DigestCadence) Valid() bool { return d == "" || slices.Contains(DigestCadences(), d) }

// Interval returns zero for channels without digest delivery.
func (d DigestCadence) Interval() time.Duration {
	switch d {
	case "hourly":
		return time.Hour
	case "daily":
		return 24 * time.Hour
	case "weekly":
		return 7 * 24 * time.Hour
	default:
		return 0
	}
}
