package runtime

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/platform/privfile"
)

// maxMarker bounds the handoff marker; a valid one is about 150 bytes.
const maxMarker = 4 << 10

// ErrBadMarker classifies a handoff marker that does not decode.
var ErrBadMarker = errx.NewSentinel("invalid handoff marker")

// Marker is the handoff marker: the core with process ID PID is replacing
// itself with the binary whose build ID is Target, since Time. The new
// image has the same process ID.
type Marker struct {
	Target string    `json:"target_build_id"`
	PID    int       `json:"pid"`
	Time   time.Time `json:"time"`
}

// WriteMarker writes m to the marker of l atomically, readable by the
// owner only ([privfile.Stage]).
func WriteMarker(l Layout, m Marker) error {
	b, err := json.Marshal(m)
	if err != nil {
		return errx.Wrap("encode the handoff marker", err)
	}
	staged, err := privfile.Stage(l.Dir, MarkerName, append(b, '\n'))
	if err != nil {
		return err
	}
	return staged.Publish()
}

// ReadMarker reads the marker of l. A missing marker is reported as
// [ErrNotFound], one that does not decode as [ErrBadMarker].
func ReadMarker(l Layout) (Marker, error) {
	b, err := privfile.Read(l.Marker, maxMarker)
	if errors.Is(err, fs.ErrNotExist) {
		return Marker{}, errx.Wrap("read the handoff marker", err, ErrNotFound)
	}
	if err != nil {
		return Marker{}, err
	}
	var m Marker
	if err := json.Unmarshal(b, &m); err != nil {
		return Marker{}, errx.Wrap("decode the handoff marker "+l.Marker, err, ErrBadMarker)
	}
	return m, nil
}

// RemoveMarker removes the marker of l; a missing one is not an error.
func RemoveMarker(l Layout) error {
	return privfile.Remove(l.Dir, MarkerName)
}

// LockHeld reports whether a process holds the single-instance lock at
// path. It takes the lock shared without waiting and lets go of it at
// once. That is a probe: it learns whether the lock is held without being
// able to keep a starting core from taking it, because [Acquire] waits for
// probes. A missing lock file means that no core has run.
func LockHeld(path string) (bool, error) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errx.Wrap("open the lock file", err)
	}
	return probe(f, path)
}

// probe reports whether a process holds the lock that f opens, and closes
// f. It unlocks f before it closes it, as [Lock.Release] does: a child
// forked at that moment holds a copy of the descriptor until it runs its
// program, and closing alone would leave the shared lock to that copy.
func probe(f *os.File, path string) (bool, error) {
	held, err := probeLock(f, path)
	return held, errors.Join(err, errx.Wrap("end the probe of the lock", flock(f, syscall.LOCK_UN)), f.Close())
}

func probeLock(f *os.File, path string) (bool, error) {
	if err := checkLockFile(f); err != nil {
		return false, err
	}
	err := flock(f, syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, errx.Wrap("probe the lock "+path, err)
}

// HandoffPending reports whether a core of the store in l is replacing
// itself: the handoff marker lies next to the socket and a process holds
// the lock in the data directory. This is the client rule of the handoff
// (docs/architecture.md §5): while it holds, a missing socket or a core
// that drains does not mean that the store has no core, so a client waits
// for the socket instead of starting one. A marker without a held lock is
// stale, left by a core that is gone; the next core removes it.
func HandoffPending(l Layout) (bool, error) {
	if _, err := os.Lstat(l.Marker); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, errx.Wrap("inspect "+l.Marker, err)
	}
	return LockHeld(l.Lock)
}

// Adopt takes over the single-instance lock that the previous image of this
// process held on the descriptor fd, which it kept open across the exec
// ([Lock.Inheritable]). Adopt owns fd from then on and closes it when it
// fails. It refuses a descriptor that is not the lock file at path: not
// open, not a regular file of this user, or another file than the one at
// path (device and inode). It does not open path, so it cannot end the
// lock by closing a second descriptor of it. It then takes the lock on the
// descriptor without waiting, which succeeds at once when the descriptor
// holds it already and fails with [ErrLocked] when another process holds
// it. The returned lock is close-on-exec again.
func Adopt(fd int, path string) (*Lock, error) {
	f := os.NewFile(uintptr(fd), path)
	if f == nil {
		return nil, insecure(path, "is not open on descriptor "+strconv.Itoa(fd))
	}
	if err := adopt(f, fd, path); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return &Lock{f: f}, nil
}

func adopt(f *os.File, fd int, path string) error {
	fi, err := f.Stat()
	if err != nil {
		return errx.Wrap("inspect the inherited descriptor "+strconv.Itoa(fd), err, ErrInsecure)
	}
	pi, err := os.Lstat(path)
	if err != nil {
		return errx.Wrap("inspect the lock file", err)
	}
	if !os.SameFile(fi, pi) {
		return insecure(path, "is not the file on the inherited descriptor "+strconv.Itoa(fd))
	}
	err = checkLockFile(f)
	if err != nil {
		return err
	}
	syscall.CloseOnExec(fd)
	err = flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errx.Wrap("adopt the lock "+path, err, ErrLocked)
	}
	return wrapLock(path, err)
}
