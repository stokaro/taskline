package procexec

import (
	"errors"

	"golang.org/x/sys/unix"
)

// awaitExit blocks until the child pid has exited and leaves it unreaped.
// Darwin has no waitid in golang.org/x/sys, so a kqueue reports the exit
// (EVFILT_PROC with NOTE_EXIT). Registering for a process that has exited
// already fails with ESRCH, which therefore also means the exit happened.
func awaitExit(pid int) (err error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unix.Close(kq)) }()
	var ev unix.Kevent_t
	unix.SetKevent(&ev, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	ev.Fflags = unix.NOTE_EXIT
	if err := kevent(kq, []unix.Kevent_t{ev}, nil); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		return err
	}
	// Without a timeout the call returns only with the event or an error.
	return kevent(kq, nil, make([]unix.Kevent_t, 1))
}

// kevent calls kevent(2), retrying when a signal interrupts it.
func kevent(kq int, changes, events []unix.Kevent_t) error {
	for {
		_, err := unix.Kevent(kq, changes, events, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
