//go:build darwin

package hangup

import (
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"
)

func TestAwaitRetriesAnInterruptedWait(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	waits := 0
	kevent := func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error) {
		if len(events) > 0 {
			waits++
			if waits == 1 {
				return -1, unix.EINTR
			}
		}
		return unix.Kevent(kq, changes, events, timeout)
	}
	hup, err := newGone(c).await(c, func(fd, wake int) (bool, error) { return awaitWith(fd, wake, kevent) })
	c.Assert(err, qt.IsNil)
	c.Assert(hup, qt.IsTrue)
	c.Assert(waits, qt.Equals, 2)
}

func TestAwaitReportsAFailingKevent(t *testing.T) {
	t.Parallel()
	failing := func(register bool) keventFunc {
		return func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error) {
			if (len(changes) > 0) == register {
				return -1, unix.ENOMEM
			}
			return unix.Kevent(kq, changes, events, timeout)
		}
	}
	for name, register := range map[string]bool{"the registration": true, "the wait": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			hup, err := newGone(c).await(c, func(fd, wake int) (bool, error) { return awaitWith(fd, wake, failing(register)) })
			c.Assert(errors.Is(err, unix.ENOMEM), qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(hup, qt.IsFalse)
		})
	}
}
