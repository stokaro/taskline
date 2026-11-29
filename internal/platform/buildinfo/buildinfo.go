// Package buildinfo identifies the running executable. The build ID is the
// SHA-256 digest of the executable file, so two binaries have the same ID
// exactly when they have the same bytes. Signing changes the bytes and
// therefore the ID, which is intended: the ID names what actually runs.
package buildinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-extras/errx"
)

// Prefix starts every build ID and names the digest algorithm.
const Prefix = "sha256:"

// Info identifies an executable.
type Info struct {
	// Path is the launch path: the absolute path the executable was
	// started from, with symbolic links kept.
	Path string
	// ID is Prefix followed by the lowercase hex SHA-256 of the file.
	ID string
}

// Current returns the launch path and build ID of the running executable.
// The digest is taken when Current is called, so callers take it once at
// startup.
//
// On Linux the digest is of the image the kernel runs (/proc/self/exe),
// even when the file at the launch path has been replaced or removed since
// the exec. There is no such handle on macOS, so there it is the digest
// of the file at the launch path when Current is called.
//
// The launch path keeps symbolic links, so a core started through a link
// that a package manager retargets on upgrade hands off to the new
// version. It is the path that execve(2) was given, made absolute against
// the working directory at start: on Linux the AT_EXECFN entry of the
// auxiliary vector, on macOS [os.Executable]. So a link that a shell found
// on PATH or was given as a relative path is kept too. A path through
// /proc or a descriptor does not count, such as the /proc/self/exe that a
// process that executes itself again runs or the /dev/fd/N that a start
// through fexecve(3) gives: in another process it names another file or
// none. When the path does not count, no longer names the running image
// or cannot be read, the launch path is an absolute argv[0] that names
// the running image, and otherwise [os.Executable], which resolves links
// on Linux.
func Current() (Info, error) {
	exe, err := os.Executable()
	if err != nil {
		return Info{}, errx.Wrap("locate the running executable", err)
	}
	image := runningImage(exe)
	id, err := IDOf(image)
	if err != nil {
		return Info{}, err
	}
	return Info{Path: launchPath(candidates(executedPath(exe), os.Args), exe, image), ID: id}, nil
}

// candidates returns the paths this process may have been executed from:
// executed, then argv[0] when args, the arguments of the process, has
// one. A process can be started with no arguments at all, which macOS
// passes on as an empty os.Args.
func candidates(executed string, args []string) []string {
	paths := []string{executed}
	if len(args) > 0 {
		paths = append(paths, args[0])
	}
	return paths
}

// launchPath returns the first of paths, the paths this process may have
// been executed from, that is absolute, does not go through /proc or a
// descriptor and names the file that image names, and exe when none does.
func launchPath(paths []string, exe, image string) string {
	running, err := os.Stat(image)
	if err != nil {
		return exe
	}
	for _, path := range paths {
		if path = filepath.Clean(path); namesImage(path, running) {
			return path
		}
	}
	return exe
}

// namesImage reports whether the clean path is a launch path for the
// running image.
func namesImage(path string, running fs.FileInfo) bool {
	if !filepath.IsAbs(path) || throughProcOrDescriptor(path) {
		return false
	}
	// #nosec G703 -- AT_EXECFN and argv[0] come from whoever started this process, and are kept only when they name the running image
	got, err := os.Stat(path)
	return err == nil && os.SameFile(got, running)
}

// throughProcOrDescriptor reports whether the clean path names a file
// through /proc or a descriptor of the process that opens it: anything
// under /proc, such as the /proc/self/exe that a process that executes
// itself again runs, /proc/<pid>/exe and the /proc/self/fd/N that
// fexecve(3) fallbacks run; /dev/fd/N, which a start through fexecve(3)
// gives; and /dev/stdin, /dev/stdout and /dev/stderr. In another process,
// or once the descriptor is closed, such a path names another file or
// none.
func throughProcOrDescriptor(path string) bool {
	return strings.HasPrefix(path, "/proc/") || strings.HasPrefix(path, "/dev/fd/") || strings.HasPrefix(path, "/dev/std")
}

// IDOf returns the build ID of the executable file at path.
func IDOf(path string) (id string, err error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", errx.Wrap("open the executable", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", errx.Wrap("hash the executable", err)
	}
	return Prefix + hex.EncodeToString(h.Sum(nil)), nil
}
