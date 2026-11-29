//go:build unix && !darwin

package hangup

import (
	"errors"

	"github.com/go-extras/errx"
	"golang.org/x/sys/unix"
)

// pollFunc is the signature of [unix.Poll].
type pollFunc func(fds []unix.PollFd, timeout int) (int, error)

// await blocks until fd, the writing end of a pipe or a socket, has no
// reader, and reports true, or until wake is readable, and reports false.
// Other Unix systems than Linux and macOS are not supported targets; poll
// keeps the package building there.
func await(fd, wake int) (bool, error) { return awaitWith(fd, wake, unix.Poll) }

// awaitWith is await on poll.
func awaitWith(fd, wake int, poll pollFunc) (bool, error) {
	fds := []unix.PollFd{
		{Fd: pollFD(fd), Events: unix.POLLHUP},
		{Fd: pollFD(wake), Events: unix.POLLIN},
	}
	for {
		_, err := poll(fds, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		if fds[0].Revents&unix.POLLNVAL != 0 {
			return false, errx.Classify(errors.New("the system cannot poll it"), ErrUnsupported)
		}
		if fds[0].Revents&(unix.POLLHUP|unix.POLLERR) != 0 {
			return true, nil
		}
		if fds[1].Revents != 0 {
			return false, nil
		}
	}
}

// pollFD returns fd as poll(2) takes it.
func pollFD(fd int) int32 {
	return int32(fd) // #nosec G115 -- the kernel hands out descriptors as C ints, which int32 holds
}
