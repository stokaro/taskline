// Package runtime manages the endpoint of the core (docs/architecture.md §2):
// the Unix socket that clients connect to, in a private per-user runtime
// directory, and the single-instance lock, in the data directory.
//
// The runtime directory is <base>/taskline-<uid>/<key>, where key is derived
// from the device and inode of the data directory. Every client of one store,
// whatever path it used to name the store, therefore finds the same socket,
// and two stores never share one. Nothing in the chain is trusted because of
// its name: each directory is checked with Lstat for its type, owner and
// mode, and the base must not be writable by others unless it is sticky.
// On macOS [Prepare] also removes the extended ACL of each directory below
// the base, since the mode does not limit one.
//
// The lock lives next to the store rather than next to the socket, because
// the base comes from the environment: two processes with different bases
// still find the same lock, so they cannot both serve one store.
//
// A core that replaces itself with the binary at its launch path (the
// handoff in docs/architecture.md §5) keeps the lock across the exec and
// leaves a marker next to the socket; clients that find the marker while
// the lock is held wait for the socket instead of reporting the core down
// ([HandoffPending]).
package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/platform/privfile"
)

// File names: in the runtime directory the socket, the path that [Listen]
// binds the socket under before it publishes it, and the handoff marker;
// in the data directory the lock. BindName is as long as SocketName, so a
// socket path that [Locate] accepts leaves room for the bind path.
const (
	SocketName = "core.sock"
	BindName   = "core.bind"
	MarkerName = "core.handoff"
	LockName   = "core.lock"
)

const (
	dirMode    fs.FileMode = 0o700
	socketMode fs.FileMode = 0o600
	keyBytes               = 8
)

// Classifications of runtime directory failures.
var (
	// ErrNotFound reports that the data directory or the runtime directory
	// does not exist, so no core can be serving the store.
	ErrNotFound = errx.NewSentinel("not found")
	// ErrInsecure reports a path that other users could modify, or an entry
	// that is not what Taskline created.
	ErrInsecure = errx.NewSentinel("insecure runtime path")
	// ErrSocketMode reports a socket of the current user whose mode is not
	// the owner-only mode. It is an [ErrInsecure]. [Listen] publishes a
	// socket only once it is restricted, but a core of an earlier build
	// restricted its socket right after it bound it, so a client can meet
	// this for an instant while such a core starts, as the new image of a
	// handoff.
	ErrSocketMode = errx.NewSentinel("the socket is not restricted to its owner", ErrInsecure)
	// ErrPathTooLong reports a socket path over the platform's sun_path limit.
	ErrPathTooLong = errx.NewSentinel("socket path too long")
)

// Layout names the runtime paths of one store.
type Layout struct {
	// Base is the resolved base directory.
	Base string
	// Dir is the private runtime directory.
	Dir string
	// Socket is the Unix socket path.
	Socket string
	// Marker is the handoff marker next to the socket ([WriteMarker]).
	Marker string
	// Lock is the single-instance lock file in the resolved data directory.
	Lock string
}

// MaxSocketPath returns the longest socket path the platform accepts: the
// size of sockaddr_un.sun_path minus its terminating NUL (103 bytes on
// darwin, 107 on Linux).
func MaxSocketPath() int { return len(syscall.RawSockaddrUnix{}.Path) - 1 }

// Locate returns the layout for the store in dataDir under base without
// creating anything. The data directory must exist, because its identity
// selects the runtime directory.
func Locate(base, dataDir string) (Layout, error) {
	fi, err := os.Stat(dataDir)
	if err == nil {
		// Resolved, so every path to the store names the same lock file.
		dataDir, err = filepath.EvalSymlinks(dataDir)
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Layout{}, errx.Wrap("locate the runtime directory", err, ErrNotFound)
		}
		return Layout{}, errx.Wrap("locate the runtime directory", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.IsDir() {
		return Layout{}, errx.Classify(errors.New("the data directory "+dataDir+" is not a directory"), ErrInsecure)
	}
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return Layout{}, errx.Wrap("resolve the runtime base", err)
		}
		resolved = filepath.Clean(base)
	}
	// The Stat_t field types differ between platforms, so format them
	// generically rather than convert.
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d", st.Dev, st.Ino))
	dir := filepath.Join(resolved, "taskline-"+strconv.Itoa(os.Geteuid()), hex.EncodeToString(sum[:keyBytes]))
	l := Layout{
		Base:   resolved,
		Dir:    dir,
		Socket: filepath.Join(dir, SocketName),
		Marker: filepath.Join(dir, MarkerName),
		Lock:   filepath.Join(dataDir, LockName),
	}
	if n := len(l.Socket); n > MaxSocketPath() {
		return Layout{}, errx.Classify(errors.New("the socket path "+l.Socket+" has "+strconv.Itoa(n)+
			" bytes, over the limit of "+strconv.Itoa(MaxSocketPath())+"; choose a shorter runtime base"), ErrPathTooLong)
	}
	return l, nil
}

// Prepare creates the runtime directory of l, or verifies the existing one.
// It refuses to use a directory owned by another user or open to others.
// On macOS it removes the extended ACL of the per-user directory and of
// the store's directory, which the mode does not limit: one inherited
// from the base, or one an earlier build left, would open the directories
// and the socket and marker created in them to other users
// ([privfile.ClearACL]).
func Prepare(l Layout) error {
	if err := os.MkdirAll(l.Base, dirMode); err != nil {
		return errx.Wrap("create the runtime base", err)
	}
	if err := checkBase(l.Base); err != nil {
		return err
	}
	for _, dir := range []string{filepath.Dir(l.Dir), l.Dir} {
		if err := os.Mkdir(dir, dirMode); err != nil && !errors.Is(err, fs.ErrExist) {
			return errx.Wrap("create the runtime directory", err)
		}
		if err := checkPrivateDir(dir); err != nil {
			return err
		}
		// Defense in depth: an ACL that the Mkdir inherited applies until
		// it is removed here, so removing it before the socket and the
		// marker exist shortens the window in which it opens them, but
		// does not close it.
		if err := privfile.ClearACL(dir); err != nil {
			return err
		}
	}
	return nil
}

// Verify checks the runtime directory of l and its socket without creating
// anything, the way Prepare and Listen check what they create: the base,
// the per-user directory, the store's directory and the socket. A client
// calls it before it dials, so it never talks to a socket that another
// user could have put in place. A missing entry is reported as
// [ErrNotFound], anything unsafe as [ErrInsecure].
func Verify(l Layout) error {
	if err := checkBase(l.Base); err != nil {
		return err
	}
	for _, dir := range []string{filepath.Dir(l.Dir), l.Dir} {
		if err := checkPrivateDir(dir); err != nil {
			return err
		}
	}
	return checkSocketMode(l.Socket)
}

// checkBase accepts a directory owned by root or the current user that
// others cannot write to, or that has the sticky bit so they cannot replace
// entries they do not own (/tmp).
func checkBase(path string) error {
	fi, st, err := lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return insecure(path, "is not a directory")
	}
	if !slices.Contains([]int{0, os.Geteuid()}, int(st.Uid)) {
		return insecure(path, "is owned by another user")
	}
	if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&fs.ModeSticky == 0 {
		return insecure(path, "is writable by other users and not sticky")
	}
	return nil
}

func checkPrivateDir(path string) error {
	fi, st, err := lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return insecure(path, "is a symbolic link")
	}
	if !fi.IsDir() {
		return insecure(path, "is not a directory")
	}
	if int(st.Uid) != os.Geteuid() {
		return insecure(path, "is owned by another user")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return insecure(path, "is accessible to other users (mode "+fi.Mode().Perm().String()+")")
	}
	return nil
}

func lstat(path string) (fs.FileInfo, *syscall.Stat_t, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, errx.Wrap("inspect "+path, err, ErrNotFound)
	}
	if err != nil {
		return nil, nil, errx.Wrap("inspect "+path, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, nil, insecure(path, "has no Unix ownership information")
	}
	return fi, st, nil
}

func insecure(path, why string) error {
	return errx.Classify(errors.New(path+" "+why), ErrInsecure)
}
