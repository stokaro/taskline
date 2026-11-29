package hangup

import (
	"errors"

	"golang.org/x/sys/unix"
)

// keventFunc is the signature of [unix.Kevent].
type keventFunc func(kq int, changes, events []unix.Kevent_t, timeout *unix.Timespec) (int, error)

// await blocks until fd, the writing end of a pipe or a socket, has no
// reader, and reports true, or until wake is readable, and reports false.
func await(fd, wake int) (bool, error) { return awaitWith(fd, wake, unix.Kevent) }

// awaitWith is await on kevent.
func awaitWith(fd, wake int, kevent keventFunc) (hup bool, err error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, unix.Close(kq)) }()
	// The write filter fires while fd is writable; EV_CLEAR makes it fire
	// only when that changes, as a reader frees buffer space or the last
	// one goes, so the wait does not spin. With no room for events, a
	// change the kernel refuses fails the call.
	changes := []unix.Kevent_t{
		{Ident: ident(fd), Filter: unix.EVFILT_WRITE, Flags: unix.EV_ADD | unix.EV_CLEAR},
		{Ident: ident(wake), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD},
	}
	if _, err := kevent(kq, changes, nil, nil); err != nil {
		return false, err
	}
	events := make([]unix.Kevent_t, len(changes))
	for {
		n, err := kevent(kq, nil, events, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		woken := false
		for _, ev := range events[:n] {
			switch ev.Ident {
			case ident(fd):
				if ev.Flags&unix.EV_EOF != 0 {
					return true, nil
				}
			case ident(wake):
				woken = true
			}
		}
		if woken {
			return false, nil
		}
	}
}

// ident returns fd as kevent(2) names it.
func ident(fd int) uint64 {
	return uint64(fd) // #nosec G115 -- a descriptor the kernel handed out is not negative
}
