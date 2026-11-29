//go:build !linux

package buildinfo

// runningImage returns exe: macOS has no path that opens the executed file
// itself, so the file at the path the process was started from stands in
// for it.
func runningImage(exe string) string { return exe }

// executedPath returns exe: on macOS, [os.Executable] is the path that
// execve(2) was given, made absolute against the working directory at
// start, with symbolic links kept.
func executedPath(exe string) string { return exe }
