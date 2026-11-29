package hangup

// The internal tests are white-box: a signal cannot be aimed at the thread
// that waits, so an interrupted or failing wait is a stand-in that wraps
// the real call, handed to awaitWith.

import (
	"errors"
	"os"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/testlimit"
)

// limit bounds every wait for awaitWith to return.
var limit = 2 * time.Second * testlimit.Scale

// gone is the writing end of a pipe without a reader, and a wake pipe that
// nothing wakes until a wait outlives limit.
type gone struct {
	w, wakeR, wakeW *os.File
}

func newGone(c *qt.C) gone {
	c.Helper()
	r, w, err := os.Pipe()
	c.Assert(err, qt.IsNil)
	c.Assert(r.Close(), qt.IsNil)
	wakeR, wakeW, err := os.Pipe()
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() {
		c.Check(w.Close(), qt.IsNil)
		c.Check(wakeR.Close(), qt.IsNil)
		if err := wakeW.Close(); !errors.Is(err, os.ErrClosed) {
			c.Check(err, qt.IsNil)
		}
	})
	return gone{w: w, wakeR: wakeR, wakeW: wakeW}
}

// await runs wait on g's descriptors on its own goroutine and returns its
// result. A wait that has not returned within limit is woken through the
// wake pipe, so that it does not outlive the test, and the test fails.
func (g gone) await(c *qt.C, wait func(fd, wake int) (bool, error)) (bool, error) {
	c.Helper()
	type result struct {
		hup bool
		err error
	}
	fd, wake := int(g.w.Fd()), int(g.wakeR.Fd())
	done := make(chan result, 1)
	go func() {
		hup, err := wait(fd, wake)
		done <- result{hup, err}
	}()
	timer := clock.Real{}.NewTimer(limit)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.hup, r.err
	case <-timer.C():
		c.Check(g.wakeW.Close(), qt.IsNil)
		c.Fatalf("the wait did not return within %v", limit)
		return false, nil
	}
}
