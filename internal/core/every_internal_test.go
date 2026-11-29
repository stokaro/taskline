package core

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
)

// TestEveryRunsOncePerIntervalAndStopsPromptly is a white-box test: every
// is the unexported timer behind the purge and backup passes, and the core
// starts it only with intervals of minutes or hours, which its exported API
// cannot shorten.
func TestEveryRunsOncePerIntervalAndStopsPromptly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		stop := every(t.Context(), clock.Real{}, time.Minute, func(ctx context.Context) {
			qt.Check(t, ctx.Err(), qt.IsNil)
			runs.Add(1)
		})
		time.Sleep(3*time.Minute + time.Second)
		synctest.Wait()
		qt.Check(t, runs.Load(), qt.Equals, int32(3))

		start := time.Now()
		stop()
		qt.Check(t, time.Since(start), qt.Equals, time.Duration(0))
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		qt.Check(t, runs.Load(), qt.Equals, int32(3), qt.Commentf("run after stop"))
	})
}

// TestEveryEndsWhenItsContextEnds checks that a canceled parent context
// ends the loop without another run, so stop returns at once.
func TestEveryEndsWhenItsContextEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var runs atomic.Int32
		stop := every(ctx, clock.Real{}, time.Minute, func(context.Context) { runs.Add(1) })
		cancel()
		synctest.Wait()
		stop()
		qt.Check(t, runs.Load(), qt.Equals, int32(0))
	})
}
