package privfile_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/testlimit"
)

// run runs a macOS tool and returns its output.
func run(c *qt.C, path string, args ...string) string {
	c.Helper()
	out := procexec.NewBuffer(1 << 16)
	p, err := procexec.Start(c.Context(), procexec.Spec{Path: path, Args: args, Stdout: out, Stderr: out})
	c.Assert(err, qt.IsNil)
	timer := clock.Real{}.NewTimer(10 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case <-p.Done():
	case <-timer.C():
		c.Fatalf("%s did not exit", path)
	}
	c.Assert(p.Wait(), qt.IsNil, qt.Commentf("%s %v: %s", path, args, out))
	return out.String()
}

// aclEntry is a line of `ls -le` that lists an ACL entry, such as
// " 0: group:everyone allow read".
var aclEntry = regexp.MustCompile(`(?m)^ \d+: `)

// hasACL reports whether path carries an extended ACL.
func hasACL(c *qt.C, path string) bool {
	c.Helper()
	return aclEntry.MatchString(run(c, "/bin/ls", "-lde", path))
}

// openToEveryone gives dir an ACL entry that lets everyone read and that
// new files and directories in it inherit.
func openToEveryone(c *qt.C, dir string) {
	c.Helper()
	run(c, "/bin/chmod", "+a", "everyone allow read,list,search,file_inherit,directory_inherit", dir)
	c.Assert(hasACL(c, dir), qt.IsTrue, qt.Commentf("the test could not set an ACL"))
}

// TestStageRemovesInheritedACLs checks that an inheritable ACL on the
// parent of the directory, such as one on the data directory, opens
// neither the directory nor the token file to other users.
func TestStageRemovesInheritedACLs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	data := t.TempDir()
	openToEveryone(c, data)
	dir := filepath.Join(data, "clients")

	s, err := privfile.Stage(dir, "a.token", []byte("secret"))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Publish(), qt.IsNil)
	c.Assert(hasACL(c, dir), qt.IsFalse, qt.Commentf("the directory keeps an inherited ACL"))
	c.Assert(hasACL(c, filepath.Join(dir, "a.token")), qt.IsFalse, qt.Commentf("the file keeps an inherited ACL"))
	c.Assert(mode(c, dir), qt.Equals, privfile.DirMode)
	c.Assert(mode(c, filepath.Join(dir, "a.token")), qt.Equals, privfile.FileMode)
	got, err := privfile.Read(filepath.Join(dir, "a.token"), 10)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, "secret")
}

// TestStageRemovesTheACLOfAnExistingDirectory checks that a directory
// that gained an ACL after it was created loses it at the next Stage, and
// that the ACL does not reach the new file.
func TestStageRemovesTheACLOfAnExistingDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "clients")
	c.Assert(os.Mkdir(dir, privfile.DirMode), qt.IsNil)
	openToEveryone(c, dir)

	s, err := privfile.Stage(dir, "a.token", []byte("secret"))
	c.Assert(err, qt.IsNil)
	c.Assert(hasACL(c, dir), qt.IsFalse)
	c.Assert(s.Publish(), qt.IsNil)
	c.Assert(hasACL(c, filepath.Join(dir, "a.token")), qt.IsFalse)
}

// TestStageStopsWhenTheACLCannotBeRemoved checks that Stage writes no file
// into a directory whose ACL it could not remove, and names that step. The
// user immutable flag keeps the owner from removing the ACL too.
func TestStageStopsWhenTheACLCannotBeRemoved(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "clients")
	c.Assert(os.Mkdir(dir, privfile.DirMode), qt.IsNil)
	openToEveryone(c, dir)
	c.Assert(unix.Chflags(dir, unix.UF_IMMUTABLE), qt.IsNil)
	t.Cleanup(func() { c.Check(unix.Chflags(dir, 0), qt.IsNil) })

	_, err := privfile.Stage(dir, "a.token", []byte("secret"))
	c.Assert(err, qt.ErrorMatches, `remove the access control list of .*/clients: operation not permitted`)
	c.Assert(entries(c, dir), qt.HasLen, 0)
}

// TestClearACLDoesNotFollowALink checks that ClearACL, given a symbolic
// link, leaves the ACL of the directory that the link names.
func TestClearACLDoesNotFollowALink(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	c.Assert(os.Mkdir(target, privfile.DirMode), qt.IsNil)
	openToEveryone(c, target)
	link := filepath.Join(dir, "link")
	c.Assert(os.Symlink(target, link), qt.IsNil)

	c.Assert(privfile.ClearACL(link), qt.IsNil)
	c.Assert(hasACL(c, target), qt.IsTrue, qt.Commentf("the ACL of the link's target was removed"))
}
