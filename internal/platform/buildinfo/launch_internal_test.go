package buildinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"
)

// TestLaunchPath is a white-box test: the paths a process was executed
// from and the image it runs are fixed for the test process, so only a
// call with chosen inputs reaches every case. The tests in current_test.go
// cover the same rule end to end in child processes.
func TestLaunchPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	image := filepath.Join(dir, "versions", "1", "taskline")
	other := filepath.Join(dir, "other")
	link := filepath.Join(dir, "taskline")
	for _, p := range []string{image, other} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("versions", "1", "taskline"), link); err != nil {
		t.Fatal(err)
	}
	// An open descriptor of the image: /dev/fd/N names the image in this
	// process, as it does in a process started through fexecve(3) with
	// a descriptor that it inherits.
	f, err := os.Open(filepath.Clean(image))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cerr := f.Close(); cerr != nil {
			t.Error(cerr)
		}
	})
	devFd := fmt.Sprintf("/dev/fd/%d", f.Fd())
	procFd := fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	// A process started through fexecve(3) with a close-on-exec
	// descriptor gets the path of a descriptor it does not have.
	closedFd := "/dev/fd/1000000"
	// On Linux, /proc/self/exe and /proc/<pid>/exe name the image of the
	// test binary in this process.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	selfExe := "/proc/self/exe"
	pidExe := fmt.Sprintf("/proc/%d/exe", os.Getpid())
	const exe = "/resolved/taskline"
	tests := []struct {
		name  string
		paths []string
		image string
		want  string
	}{
		{name: "no path", paths: nil, image: image, want: exe},
		{name: "an empty path", paths: []string{""}, image: image, want: exe},
		{name: "relative path", paths: []string{"taskline"}, image: image, want: exe},
		{name: "missing file", paths: []string{filepath.Join(dir, "missing")}, image: image, want: exe},
		{name: "another file", paths: []string{other}, image: image, want: exe},
		{name: "image cannot be read", paths: []string{image}, image: filepath.Join(dir, "gone"), want: exe},
		{name: "the image", paths: []string{image}, image: image, want: image},
		{name: "a link to the image", paths: []string{link}, image: image, want: link},
		{name: "an unclean path", paths: []string{dir + "/./taskline"}, image: image, want: link},
		{name: "the first path that names the image", paths: []string{other, link, image}, image: image, want: link},
		{name: "a later path after a relative one", paths: []string{"taskline", image}, image: image, want: image},
		{name: "an inherited descriptor", paths: []string{devFd, link}, image: image, want: link},
		{name: "an inherited descriptor through /proc", paths: []string{procFd, link}, image: image, want: link},
		{name: "an unclean descriptor path", paths: []string{"/dev//fd/../fd/" + filepath.Base(devFd), link}, image: image, want: link},
		{name: "a close-on-exec descriptor", paths: []string{closedFd, link}, image: image, want: link},
		{name: "only a descriptor", paths: []string{devFd, devFd}, image: image, want: exe},
		{name: "a self re-exec", paths: []string{selfExe}, image: self, want: exe},
		{name: "a self re-exec with a link as argv[0]", paths: []string{selfExe, link}, image: image, want: link},
		{name: "the image of a process", paths: []string{pidExe}, image: self, want: exe},
		{name: "standard input", paths: []string{"/dev/stdin", "/dev/stdout", "/dev/stderr", link}, image: image, want: link},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qt.New(t).Assert(launchPath(tc.paths, exe, tc.image), qt.Equals, tc.want)
		})
	}
}

// TestCandidates is a white-box test: os.Args of the test process always
// has argv[0], and a child started with no arguments cannot be told to
// report, so only a call with chosen arguments reaches an empty argv,
// which macOS passes on to os.Args.
func TestCandidates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "no arguments", args: nil, want: []string{"/exe"}},
		{name: "empty arguments", args: []string{}, want: []string{"/exe"}},
		{name: "argv[0] only", args: []string{"/bin/taskline"}, want: []string{"/exe", "/bin/taskline"}},
		{name: "argv[0] and more", args: []string{"/bin/taskline", "version"}, want: []string{"/exe", "/bin/taskline"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qt.New(t).Assert(candidates("/exe", tc.args), qt.DeepEquals, tc.want)
		})
	}
}
