package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func TestDigestCadences(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for value, hours := range map[domain.DigestCadence]int{"": 0, "off": 0, "hourly": 1, "daily": 24, "weekly": 168, "sometimes": -1} {
		c.Assert(value.Valid(), qt.Equals, hours >= 0)
		c.Assert(value.Interval(), qt.Equals, time.Duration(max(0, hours))*time.Hour)
	}
}
