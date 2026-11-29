package buildinfo_test

import (
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/procexec"
)

// TestCurrentKeepsTheLinkOfAStartThroughProcOrADescriptor starts a copy
// through a path that only the launcher can use, with the link as
// argv[0]: /proc/self/exe, as a process that executes itself again does,
// and /dev/fd/N, as fexecve(3) does, once with the descriptor open in the
// child and once closed on the exec. The kernel gives the child that path
// as the path it was started from, which names another file or none in
// another process, so the launch path is the link that argv[0] names.
// There is no fexecve(3) and no /proc on macOS.
func TestCurrentKeepsTheLinkOfAStartThroughProcOrADescriptor(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"self", "inherit", "cloexec"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			_, link, id := linkedInstall(c)
			release := startWith(c, func(dir string) procexec.Spec {
				return procexec.Spec{Path: link, Args: []string{launchFlag, mode, link, dir}}
			})
			c.Assert(release(), qt.Equals, report{id: id, path: link})
		})
	}
}

// TestCurrentSkipsAStartThroughStandardInput executes a copy as
// /dev/stdin, with the copy as standard input, so that both the path the
// kernel gives and argv[0] are /dev/stdin. That names the copy only while
// standard input is the copy, so the launch path is the resolved path of
// the executable.
func TestCurrentSkipsAStartThroughStandardInput(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir, _, id := linkedInstall(c)
	copied := filepath.Join(dir, "versions", "1", "taskline")
	stdin, err := os.Open(filepath.Clean(copied))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(stdin.Close(), qt.IsNil) })
	release := startWith(c, func(dir string) procexec.Spec {
		return procexec.Spec{Path: "/dev/stdin", Args: []string{childFlag, dir}, Stdin: stdin}
	})
	c.Assert(release(), qt.Equals, report{id: id, path: copied})
}
