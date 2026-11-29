// Package clock is the one place in Taskline that reads the wall clock and
// creates timers. Everything else receives a [Clock], so tests can run the
// same code inside a testing/synctest bubble, where the real implementation
// sees the bubble's fake time.
package clock

import (
	"context"
	"time"
)

// Clock reads the current time and creates timers.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// NewTimer returns a timer that fires once after d.
	NewTimer(d time.Duration) Timer
}

// Timer is a single-shot timer created by a [Clock].
type Timer interface {
	// C returns the channel on which the timer delivers its time.
	C() <-chan time.Time
	// Stop prevents the timer from firing. It reports whether the call
	// stopped the timer, as [time.Timer.Stop] does.
	Stop() bool
}

// Real is the [Clock] backed by the time package.
type Real struct{}

// Now returns time.Now().
func (Real) Now() time.Time { return time.Now() }

// NewTimer wraps time.NewTimer.
func (Real) NewTimer(d time.Duration) Timer { return realTimer{t: time.NewTimer(d)} }

type realTimer struct{ t *time.Timer }

func (r realTimer) C() <-chan time.Time { return r.t.C }

func (r realTimer) Stop() bool { return r.t.Stop() }

// Sleep waits until d has elapsed on c or ctx is done, whichever comes first.
// It returns the context's error when ctx ends the wait.
func Sleep(ctx context.Context, c Clock, d time.Duration) error {
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
