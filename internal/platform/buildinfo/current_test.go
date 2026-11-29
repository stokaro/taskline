package buildinfo_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/testlimit"
)

// childFlag makes the test binary report what Current says about it, once
// the file "go" exists in the directory that follows the flag. It creates
// the file "ready" there first, so the test knows the image runs.
const childFlag = "-buildinfo.child"

// childWait bounds every wait of the child and of the tests for it.
const childWait = 20 * time.Second * testlimit.Scale

// launchFlag makes the test binary execute a child through a path that
// only this process can use, with the path that follows the mode as
// argv[0], and the child flag and the directory that follows the path.
// The mode "self" executes /proc/self/exe, as a process that executes
// itself again does. The other modes start the child the way fexecve(3)
// does: the launcher opens the file at the path and executes /dev/fd/N.
// With the mode "inherit" the child keeps the descriptor, with "cloexec"
// it does not. The kernel gives the child the path it executed.
const launchFlag = "-buildinfo.launch"

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == childFlag {
		os.Exit(child(os.Args[2]))
	}
	if len(os.Args) == 5 && os.Args[1] == launchFlag {
		os.Exit(launch(os.Args[2], os.Args[3], os.Args[4]))
	}
	os.Exit(m.Run())
}

// launch is the launcher of launchFlag. It returns only when it fails.
func launch(mode, path, dir string) int {
	target := "/proc/self/exe"
	if mode != "self" {
		fd, ok := descriptorPath(mode, path)
		if !ok {
			return 5
		}
		target = fd
	}
	// The child gets no environment, as the children of startWith do.
	if procexec.Replace(target, []string{path, childFlag, dir}, nil) != nil {
		return 6
	}
	return 6
}

// descriptorPath opens the file at path for launch and returns /dev/fd/N
// for it. With the mode "inherit" the descriptor stays open on the exec.
func descriptorPath(mode, path string) (string, bool) {
	f, err := os.Open(filepath.Clean(path)) // #nosec G703 -- the test names the copy that the launcher starts
	if err != nil {
		return "", false
	}
	if mode == "inherit" {
		if _, err := unix.FcntlInt(f.Fd(), unix.F_SETFD, 0); err != nil {
			return "", false
		}
	}
	return fmt.Sprintf("/dev/fd/%d", f.Fd()), true
}

// child touches only the directory the test names, through an os.Root.
func child(dir string) int {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 2
	}
	if root.WriteFile("ready", nil, 0o600) != nil || !waitFile(root, "go") || root.Close() != nil {
		return 2
	}
	info, err := buildinfo.Current()
	if err != nil {
		return 3
	}
	if _, err := os.Stdout.WriteString("ID " + info.ID + "\nPATH " + info.Path + "\n"); err != nil {
		return 4
	}
	return 0
}

// waitFile waits for the file name to exist in root, up to childWait.
func waitFile(root *os.Root, name string) bool {
	clk := clock.Real{}
	deadline := clk.Now().Add(childWait)
	for clk.Now().Before(deadline) {
		if _, err := root.Stat(name); err == nil {
			return true
		}
		if clock.Sleep(context.Background(), clk, 5*time.Millisecond) != nil {
			return false
		}
	}
	return false
}

// executable is the mode of an installed copy of the test binary.
var executable fs.FileMode = 0o700

// install puts a copy of the test binary with extra appended at path, the
// way a build replaces a binary: it writes a temporary file and renames it
// over path. It returns the copy's build ID.
func install(c *qt.C, path, extra string) string {
	c.Helper()
	self, err := os.Executable()
	c.Assert(err, qt.IsNil)
	b, err := fs.ReadFile(os.DirFS(filepath.Dir(self)), filepath.Base(self))
	c.Assert(err, qt.IsNil)
	c.Assert(os.MkdirAll(filepath.Dir(path), 0o700), qt.IsNil)
	tmp, err := writeTemp(filepath.Dir(path), append(b, extra...))
	c.Assert(err, qt.IsNil)
	c.Assert(os.Chmod(tmp, executable), qt.IsNil)
	c.Assert(os.Rename(tmp, path), qt.IsNil)
	id, err := buildinfo.IDOf(path)
	c.Assert(err, qt.IsNil)
	return id
}

// writeTemp writes b to a new file in dir and returns the file's path.
// It holds syscall.ForkLock for reading from the open to the close, so
// that no child another test forks copies the descriptor: Linux refuses
// to execute a file that any process holds open for writing (ETXTBSY),
// close-on-exec or not, until that child executes its own program. Once
// writeTemp returns the file has no writer, so its exec needs no retry.
// TestWriteTempLeavesNoWriterForAConcurrentStart in cmd/taskline shows
// the race.
func writeTemp(dir string, b []byte) (string, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	f, err := os.CreateTemp(dir, "copy-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	return f.Name(), errors.Join(err, f.Close())
}

// report is what a child said about itself.
type report struct{ id, path string }

// startChild starts the copy at path and waits until it runs. The
// returned function lets it call Current and returns what it reported.
func startChild(c *qt.C, path string) (release func() report) {
	c.Helper()
	return startWith(c, func(dir string) procexec.Spec {
		return procexec.Spec{Path: path, Args: []string{childFlag, dir}}
	})
}

// startFromShell starts a child the way a shell does: /bin/sh runs script
// with the child's directory as $1, with env as its environment and in the
// working directory wd.
func startFromShell(c *qt.C, script string, env []string, wd string) (release func() report) {
	c.Helper()
	return startWith(c, func(dir string) procexec.Spec {
		return procexec.Spec{Path: "/bin/sh", Args: []string{"-c", script, "sh", dir}, Env: env, Dir: wd}
	})
}

// startWith starts the child that spec describes for the child's
// directory, like startChild.
func startWith(c *qt.C, spec func(dir string) procexec.Spec) (release func() report) {
	c.Helper()
	dir := c.TempDir()
	out := procexec.NewBuffer(1 << 12)
	s := spec(dir)
	s.Stdout = out
	p, err := procexec.Start(c.Context(), s)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() {
		c.Check(p.Kill(), qt.IsNil)
		<-p.Done()
	})
	root, err := os.OpenRoot(dir)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(root.Close(), qt.IsNil) })
	c.Assert(waitFile(root, "ready"), qt.IsTrue, qt.Commentf("the child did not start"))
	return func() report {
		c.Helper()
		c.Assert(root.WriteFile("go", nil, 0o600), qt.IsNil)
		timer := clock.Real{}.NewTimer(childWait)
		defer timer.Stop()
		select {
		case <-p.Done():
		case <-timer.C():
			c.Fatalf("the child did not report within %v", childWait)
		}
		c.Assert(p.Wait(), qt.IsNil)
		var r report
		for line := range strings.Lines(out.String()) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ID "); ok {
				r.id = v
			}
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "PATH "); ok {
				r.path = v
			}
		}
		return r
	}
}

// TestCurrentNamesTheRunningImage replaces the file a process was started
// from before the process takes its build ID. On Linux the ID is of the
// image that runs; macOS offers no handle on it, so there the ID is of the
// file at the launch path, as docs/architecture.md says.
func TestCurrentNamesTheRunningImage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	bin := filepath.Join(c.TempDir(), "taskline")
	running := install(c, bin, "build A")
	release := startChild(c, bin)
	replaced := install(c, bin, "build B")

	r := release()
	c.Assert(r.path, qt.Equals, bin)
	want := running
	if runtime.GOOS != "linux" {
		want = replaced
	}
	c.Assert(r.id, qt.Equals, want)
}

// TestCurrentKeepsASymlinkedLaunchPath starts a copy through a symbolic
// link, the way a package manager links a versioned install into a bin
// directory. The launch path is the link on both platforms, so a core
// hands off to whatever the link points to when it drains.
func TestCurrentKeepsASymlinkedLaunchPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := c.TempDir()
	id := install(c, filepath.Join(dir, "versions", "1", "taskline"), "build 1")
	link := filepath.Join(dir, "taskline")
	c.Assert(os.Symlink(filepath.Join("versions", "1", "taskline"), link), qt.IsNil)

	c.Assert(startChild(c, link)(), qt.Equals, report{id: id, path: link})
}

// linkedInstall installs a copy at versions/1/taskline under a new
// directory without symbolic links in its path, and links bin/taskline to
// it, the way a package manager links a versioned install into a bin
// directory. It returns the directory, the link and the copy's build ID.
func linkedInstall(c *qt.C) (dir, link, id string) {
	c.Helper()
	dir, err := filepath.EvalSymlinks(c.TempDir())
	c.Assert(err, qt.IsNil)
	id = install(c, filepath.Join(dir, "versions", "1", "taskline"), "build 1")
	link = filepath.Join(dir, "bin", "taskline")
	c.Assert(os.Mkdir(filepath.Dir(link), 0o700), qt.IsNil)
	c.Assert(os.Symlink(filepath.Join("..", "versions", "1", "taskline"), link), qt.IsNil)
	return dir, link, id
}

// TestCurrentKeepsALinkFoundOnPATH: a shell that finds the command on PATH
// runs the link in the PATH directory, and the first argument is the bare
// name. The launch path is still the link.
func TestCurrentKeepsALinkFoundOnPATH(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, link, id := linkedInstall(c)

	release := startFromShell(c, `exec taskline `+childFlag+` "$1"`, []string{"PATH=" + filepath.Dir(link)}, "")
	c.Assert(release(), qt.Equals, report{id: id, path: link})
}

// TestCurrentKeepsARelativeLaunchPath: a link given as a relative path is
// made absolute against the working directory the process started in.
func TestCurrentKeepsARelativeLaunchPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir, link, id := linkedInstall(c)

	release := startFromShell(c, `exec ./bin/taskline `+childFlag+` "$1"`, nil, dir)
	c.Assert(release(), qt.Equals, report{id: id, path: link})
}
