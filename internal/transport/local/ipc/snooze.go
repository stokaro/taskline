package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// The core takes the end of a snooze only as an instant. The Go clients,
// the command line and the MCP bridge, resolve what a person or an agent
// gives with [SnoozeUntil], the one place that holds their preset
// (docs/notifications.md).

// SnoozePresetHour is the hour on the local clock at which a snooze that
// names no end ends, on the next day.
const SnoozePresetHour = 9

// SnoozeForPattern is the grammar of a snooze duration as a regular
// expression: a whole number from 1 to 9999 and a unit, m for minutes, h
// for hours or d for days of 24 hours, such as 30m, 2h or 3d.
const SnoozeForPattern = `^[1-9]\d{0,3}[mhd]$`

// SnoozePreset returns the end of a snooze that names none: 09:00 on the
// day after now, on the clock of loc. When a clock change skips that time,
// it is the instant [time.Date] gives for it.
func SnoozePreset(now time.Time, loc *time.Location) time.Time {
	y, m, d := now.In(loc).Date()
	return time.Date(y, m, d+1, SnoozePresetHour, 0, 0, 0, loc)
}

// ParseSnoozeFor parses a snooze duration written as [SnoozeForPattern]
// describes. Its error is a field error on for.
func ParseSnoozeFor(s string) (time.Duration, error) {
	invalid := domain.Invalid("for", domain.ReasonInvalidValue,
		"the duration must be a whole number from 1 to 9999 and m, h or d, such as 30m, 2h or 3d")
	if len(s) < len("1m") || len(s) > len("9999m") || s[0] < '1' || s[0] > '9' {
		return 0, invalid
	}
	n := 0
	for _, c := range []byte(s[:len(s)-1]) {
		if c < '0' || c > '9' {
			return 0, invalid
		}
		n = n*10 + int(c-'0')
	}
	var unit time.Duration
	switch s[len(s)-1] {
	case 'm':
		unit = time.Minute
	case 'h':
		unit = time.Hour
	case 'd':
		unit = 24 * time.Hour
	default:
		return 0, invalid
	}
	return time.Duration(n) * unit, nil
}

// SnoozeUntil resolves the end of a snooze into the until member of
// tasks.snooze; a nil until or forDur was not given. An until goes to the
// core as it is, and the core judges it; an empty one is refused. A
// duration forDur ends the snooze that long after now. With neither, the
// snooze ends at [SnoozePreset] in the zone that zone returns, which is
// asked for only then. Both together are refused. Each error is a field
// error on until or for.
func SnoozeUntil(until, forDur *string, now time.Time, zone func() (*time.Location, error)) (string, error) {
	if until != nil && forDur != nil {
		return "", domain.Invalid("for", domain.ReasonInvalidValue, "a snooze takes until or for, not both")
	}
	if until != nil && *until == "" {
		return "", domain.Invalid("until", domain.ReasonInvalidValue,
			"the until must be an RFC 3339 instant with an offset, such as 2026-12-04T09:00:00+01:00")
	}
	if until != nil {
		return *until, nil
	}
	if forDur != nil {
		d, err := ParseSnoozeFor(*forDur)
		if err != nil {
			return "", err
		}
		return now.Add(d).UTC().Format(time.RFC3339), nil
	}
	loc, err := zone()
	if err != nil {
		return "", domain.Invalid("until", domain.ReasonRequired,
			"the local time zone is unknown, so the snooze has no default end of 09:00 tomorrow ("+err.Error()+"); give until or for")
	}
	return SnoozePreset(now, loc).UTC().Format(time.RFC3339), nil
}
