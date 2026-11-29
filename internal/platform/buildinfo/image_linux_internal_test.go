//go:build linux

package buildinfo

import (
	"os"
	"testing"

	qt "github.com/frankban/quicktest"
)

// TestExecutedPathOfTheTestBinary is a white-box test of the Linux source
// of the path: go test runs the test binary by its absolute path, so the
// path execve(2) was given names the executable. The paths are compared
// as files, because os.Executable resolves symbolic links and the path
// execve(2) was given keeps them.
func TestExecutedPathOfTheTestBinary(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	exe, err := os.Executable()
	c.Assert(err, qt.IsNil)
	want, err := os.Stat(exe)
	c.Assert(err, qt.IsNil)
	got, err := os.Stat(executedPath(""))
	c.Assert(err, qt.IsNil)
	c.Assert(os.SameFile(got, want), qt.IsTrue)
}
