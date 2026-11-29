package buildinfo

import (
	"os"

	"golang.org/x/sys/unix"
)

// runningImage returns a path that opens the image the kernel runs for
// this process: /proc/self/exe opens the executed file even after the
// path it was started from was renamed over or removed.
func runningImage(string) string { return "/proc/self/exe" }

// executedPath returns the path that execve(2) was given for this
// process, the same path that [os.Executable] reports on macOS: the path
// of a link that a shell found on PATH, or a relative path made absolute
// against the working directory, with symbolic links kept.
// /proc/self/exe and os.Executable resolve them on Linux. The path is
// read through /proc/self/mem, which needs no unsafe code. It returns ""
// when the path cannot be read.
func executedPath(string) string {
	return execFnPath(unix.Auxv, openMemory, os.Getpagesize())
}

// openMemory opens the memory of this process.
func openMemory() (*os.File, error) { return os.Open("/proc/self/mem") }
