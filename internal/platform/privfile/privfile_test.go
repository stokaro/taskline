package privfile_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/privfile"
)

func mode(c *qt.C, path string) fs.FileMode {
	c.Helper()
	fi, err := os.Lstat(path)
	c.Assert(err, qt.IsNil)
	return fi.Mode().Perm()
}

// entries lists the names in dir, so a test sees a leftover temporary file.
func entries(c *qt.C, dir string) []string {
	c.Helper()
	des, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	var out []string
	for _, de := range des {
		out = append(out, de.Name())
	}
	return out
}

func TestStageAndPublish(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "clients")

	s, err := privfile.Stage(dir, "a.token", []byte("one"))
	c.Assert(err, qt.IsNil)
	c.Assert(mode(c, dir), qt.Equals, privfile.DirMode)
	// Nothing is visible under the target name before Publish.
	_, err = os.Stat(filepath.Join(dir, "a.token"))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	c.Assert(s.Publish(), qt.IsNil)
	c.Assert(entries(c, dir), qt.DeepEquals, []string{"a.token"})
	c.Assert(mode(c, filepath.Join(dir, "a.token")), qt.Equals, privfile.FileMode)

	got, err := privfile.Read(filepath.Join(dir, "a.token"), 10)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, "one")

	// A second publish replaces the file and leaves nothing else behind.
	s, err = privfile.Stage(dir, "a.token", []byte("two"))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Publish(), qt.IsNil)
	c.Assert(s.Publish(), qt.ErrorMatches, ".*already published or discarded")
	c.Assert(s.Discard(), qt.IsNil)
	got, err = privfile.Read(filepath.Join(dir, "a.token"), 10)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, "two")
	c.Assert(entries(c, dir), qt.DeepEquals, []string{"a.token"})
}

// privateDir returns a new directory with mode 0700; the directories of
// t.TempDir are open to others.
func privateDir(c *qt.C) string {
	c.Helper()
	dir := filepath.Join(c.TempDir(), "private")
	c.Assert(os.Mkdir(dir, privfile.DirMode), qt.IsNil)
	return dir
}

func TestDiscardKeepsTheOldFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := privateDir(c)

	s, err := privfile.Stage(dir, "a.token", []byte("old"))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Publish(), qt.IsNil)
	s, err = privfile.Stage(dir, "a.token", []byte("new"))
	c.Assert(err, qt.IsNil)
	c.Assert(len(entries(c, dir)), qt.Equals, 2)
	c.Assert(s.Discard(), qt.IsNil)
	c.Assert(s.Discard(), qt.IsNil)
	c.Assert(s.Publish(), qt.IsNotNil)
	c.Assert(entries(c, dir), qt.DeepEquals, []string{"a.token"})
	got, err := privfile.Read(filepath.Join(dir, "a.token"), 10)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, "old")
}

func TestStageRefusesAnUnsafeDirectory(t *testing.T) {
	t.Parallel()
	tests := map[string]func(c *qt.C, dir string) string{
		"open to others": func(c *qt.C, dir string) string {
			d := filepath.Join(dir, "open")
			c.Assert(os.Mkdir(d, 0o700), qt.IsNil)
			setMode(c, d, 0o755)
			return d
		},
		"symbolic link": func(c *qt.C, dir string) string {
			target := filepath.Join(dir, "real")
			c.Assert(os.Mkdir(target, 0o700), qt.IsNil)
			link := filepath.Join(dir, "link")
			c.Assert(os.Symlink(target, link), qt.IsNil)
			return link
		},
		"a file": func(c *qt.C, dir string) string {
			f := filepath.Join(dir, "file")
			c.Assert(os.WriteFile(f, nil, 0o600), qt.IsNil)
			return f
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			_, err := privfile.Stage(setup(c, t.TempDir()), "a.token", []byte("x"))
			c.Assert(err, qt.ErrorIs, privfile.ErrInsecure)
		})
	}
}

func TestStageRefusesAPath(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", ".", "..", "../a", "a/b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			dir := t.TempDir()

			_, err := privfile.Stage(dir, name, []byte("x"))
			c.Assert(err, qt.ErrorIs, privfile.ErrInsecure)
			c.Assert(entries(c, dir), qt.HasLen, 0)
		})
	}
}

func TestStageFailsInAMissingParent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, err := privfile.Stage(filepath.Join(t.TempDir(), "missing", "clients"), "a.token", []byte("x"))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	c.Assert(err, qt.ErrorMatches, "create .*", qt.Commentf("the failed step is named"))
}

func TestDiscardReportsFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := privateDir(c)
	s, err := privfile.Stage(dir, "a.token", []byte("x"))
	c.Assert(err, qt.IsNil)
	// Without write permission on the directory, nothing in it can be
	// removed.
	setMode(c, dir, 0o500)
	c.Cleanup(func() { setMode(c, dir, privfile.DirMode) })

	c.Assert(s.Discard(), qt.ErrorIs, fs.ErrPermission)
	c.Assert(s.Discard(), qt.IsNil, qt.Commentf("a second discard does nothing"))
}

func TestRemoveReportsAFailedSync(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := privateDir(c)
	s, err := privfile.Stage(dir, "a.token", []byte("x"))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Publish(), qt.IsNil)
	// Removing an entry needs write and search permission; opening the
	// directory to sync it needs read permission.
	setMode(c, dir, 0o300)
	c.Cleanup(func() { setMode(c, dir, privfile.DirMode) })

	err = privfile.Remove(dir, "a.token")
	c.Assert(err, qt.ErrorIs, fs.ErrPermission)
	c.Assert(err, qt.ErrorMatches, "sync .*")
}

func TestReadRefuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		setup func(c *qt.C, dir string) string
		class error
	}{
		"group readable": {func(c *qt.C, dir string) string {
			p := filepath.Join(dir, "f")
			c.Assert(os.WriteFile(p, []byte("x"), 0o600), qt.IsNil)
			setMode(c, p, 0o640)
			return p
		}, privfile.ErrInsecure},
		"world writable": {func(c *qt.C, dir string) string {
			p := filepath.Join(dir, "f")
			c.Assert(os.WriteFile(p, []byte("x"), 0o600), qt.IsNil)
			setMode(c, p, 0o602)
			return p
		}, privfile.ErrInsecure},
		"symbolic link": {func(c *qt.C, dir string) string {
			p := filepath.Join(dir, "f")
			c.Assert(os.WriteFile(p, []byte("x"), 0o600), qt.IsNil)
			link := filepath.Join(dir, "link")
			c.Assert(os.Symlink(p, link), qt.IsNil)
			return link
		}, privfile.ErrInsecure},
		"directory": {func(c *qt.C, dir string) string {
			p := filepath.Join(dir, "d")
			c.Assert(os.Mkdir(p, 0o700), qt.IsNil)
			return p
		}, privfile.ErrInsecure},
		"too long": {func(c *qt.C, dir string) string {
			p := filepath.Join(dir, "f")
			c.Assert(os.WriteFile(p, []byte(strings.Repeat("x", 11)), 0o600), qt.IsNil)
			return p
		}, privfile.ErrTooLarge},
		"missing": {func(_ *qt.C, dir string) string { return filepath.Join(dir, "none") }, fs.ErrNotExist},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := privfile.Read(tc.setup(c, t.TempDir()), 10)
			c.Assert(err, qt.ErrorIs, tc.class)
			c.Assert(got, qt.IsNil)
		})
	}
}

func TestReadAcceptsTheLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := filepath.Join(t.TempDir(), "f")
	c.Assert(os.WriteFile(p, []byte(strings.Repeat("x", 10)), 0o600), qt.IsNil)

	got, err := privfile.Read(p, 10)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.HasLen, 10)
}

func TestRemove(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := privateDir(c)
	s, err := privfile.Stage(dir, "a.token", []byte("x"))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Publish(), qt.IsNil)

	c.Assert(privfile.Remove(dir, "a.token"), qt.IsNil)
	c.Assert(entries(c, dir), qt.HasLen, 0)
	// Removing what is not there is not an error.
	c.Assert(privfile.Remove(dir, "a.token"), qt.IsNil)
	c.Assert(privfile.Remove(filepath.Join(dir, "missing"), "a.token"), qt.IsNil)
}

func TestRemoveReportsFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := t.TempDir()
	// A non-empty directory under the name cannot be removed.
	c.Assert(os.MkdirAll(filepath.Join(dir, "a.token", "inner"), 0o700), qt.IsNil)

	c.Assert(privfile.Remove(dir, "a.token"), qt.ErrorMatches, "remove .*")
}

// setMode changes the mode of path, to make the unsafe files and
// directories that the code must refuse.
func setMode(c *qt.C, path string, mode fs.FileMode) {
	c.Helper()
	c.Assert(os.Chmod(path, mode), qt.IsNil)
}
