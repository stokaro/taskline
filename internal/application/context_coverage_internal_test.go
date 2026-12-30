package application

import (
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
)

func TestCompactCoverageExplainsOnlyRealOverflow(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	check := coverageCheck{}
	for i := range MaxContextGaps {
		check.add(ContextGap{Resource: strconv.Itoa(i), Reason: "paused"})
	}
	c.Assert(check.compact()[5].Resource, qt.Equals, "5")
	check.add(ContextGap{Reason: "queued"})
	c.Assert(check.compact(), qt.HasLen, 6)
	c.Assert(check.compact()[4].Resource, qt.Equals, "4")
	c.Assert(check.compact()[5], qt.Equals, ContextGap{Reason: "more"})
	run := SourceRun{FinishedAt: time.Unix(1, 0), Coverage: CoverageComplete, Failure: "blocked"}
	c.Assert(collectionGap(&run), qt.Equals, "blocked")
	run.InFlight = true
	c.Assert(collectionGap(&run), qt.Equals, "checking")
}
