package clock_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
)

func TestRealFollowsBubbleTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var clk clock.Clock = clock.Real{}

		start := clk.Now()
		c.Assert(clock.Sleep(t.Context(), clk, 90*time.Second), qt.IsNil)
		c.Assert(clk.Now().Sub(start), qt.Equals, 90*time.Second)
	})
}

func TestSleepStopsAtCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		clk := clock.Real{}
		cause := errors.New("stop waiting")

		ctx, cancel := context.WithCancelCause(t.Context())
		start := clk.Now()
		go func() {
			if err := clock.Sleep(t.Context(), clk, time.Second); err != nil {
				t.Error(err)
			}
			cancel(cause)
		}()
		err := clock.Sleep(ctx, clk, time.Hour)
		c.Assert(err, qt.ErrorIs, cause)
		c.Assert(clk.Now().Sub(start), qt.Equals, time.Second)
	})
}

func TestTimerStopPreventsDelivery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		clk := clock.Real{}

		timer := clk.NewTimer(time.Minute)
		c.Assert(timer.Stop(), qt.IsTrue)
		c.Assert(timer.Stop(), qt.IsFalse, qt.Commentf("a stopped timer reports that it was already stopped"))

		fired := clk.NewTimer(time.Second)
		c.Assert(clock.Sleep(t.Context(), clk, 2*time.Second), qt.IsNil)
		select {
		case <-timer.C():
			c.Fatal("a stopped timer delivered a value")
		case at := <-fired.C():
			c.Assert(at.Before(clk.Now()), qt.IsTrue)
		}
	})
}
