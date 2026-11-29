//go:build unix && !darwin

package hangup

import (
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"
)

func TestAwaitRetriesAnInterruptedPoll(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var timeouts []int
	poll := func(fds []unix.PollFd, timeout int) (int, error) {
		timeouts = append(timeouts, timeout)
		if len(timeouts) == 1 {
			return -1, unix.EINTR
		}
		return unix.Poll(fds, timeout)
	}
	hup, err := newGone(c).await(c, func(fd, wake int) (bool, error) { return awaitWith(fd, wake, poll) })
	c.Assert(err, qt.IsNil)
	c.Assert(hup, qt.IsTrue)
	// Both polls wait without a timeout, so an idle wait never wakes on
	// its own.
	c.Assert(timeouts, qt.DeepEquals, []int{-1, -1})
}

func TestAwaitReportsAFailingPoll(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	failing := func([]unix.PollFd, int) (int, error) { return -1, unix.ENOMEM }
	hup, err := newGone(c).await(c, func(fd, wake int) (bool, error) { return awaitWith(fd, wake, failing) })
	c.Assert(errors.Is(err, unix.ENOMEM), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(hup, qt.IsFalse)
}
