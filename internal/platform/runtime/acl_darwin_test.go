package runtime_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/testlimit"
)

// The tests in this file start /bin/ls and /bin/chmod, so they do not run
// in parallel with the other tests of the package. A forked child holds a
// copy of every descriptor of the test binary until it execs, so for that
// moment a listener that a parallel test closed still accepts connections,
// and a lock that a test closes without unlocking it stays held.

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

// chain returns the directories that Prepare creates for l: the per-user
// directory and the store's directory.
func chain(l runtime.Layout) []string { return []string{filepath.Dir(l.Dir), l.Dir} }

// TestPrepareRemovesInheritedACLs gives the runtime base an inheritable
// ACL and checks that neither the directories that Prepare creates in it
// nor the socket that Listen publishes keep it.
func TestPrepareRemovesInheritedACLs(t *testing.T) {
	c := qt.New(t)
	l := locate(c)
	c.Assert(os.Mkdir(l.Base, 0o700), qt.IsNil)
	openToEveryone(c, l.Base)

	c.Assert(runtime.Prepare(l), qt.IsNil)
	for _, dir := range chain(l) {
		c.Assert(hasACL(c, dir), qt.IsFalse, qt.Commentf("%s keeps an inherited ACL", dir))
	}
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	c.Assert(hasACL(c, l.Socket), qt.IsFalse, qt.Commentf("the socket inherits an ACL"))
	c.Assert(runtime.Verify(l), qt.IsNil)
}

// TestPrepareRemovesTheACLOfExistingDirectories checks that directories
// of the chain that have an ACL, such as ones an earlier build created
// under a base with an inheritable ACL, lose it at the next Prepare.
func TestPrepareRemovesTheACLOfExistingDirectories(t *testing.T) {
	c := qt.New(t)
	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	for _, dir := range chain(l) {
		openToEveryone(c, dir)
	}

	c.Assert(runtime.Prepare(l), qt.IsNil)
	for _, dir := range chain(l) {
		c.Assert(hasACL(c, dir), qt.IsFalse, qt.Commentf("%s keeps its ACL", dir))
	}
}

// TestPrepareStopsWhenTheACLCannotBeRemoved checks that Prepare fails, and
// names that step, when the ACL of the store's directory cannot be
// removed. The user immutable flag keeps the owner from removing it.
func TestPrepareStopsWhenTheACLCannotBeRemoved(t *testing.T) {
	c := qt.New(t)
	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	openToEveryone(c, l.Dir)
	c.Assert(unix.Chflags(l.Dir, unix.UF_IMMUTABLE), qt.IsNil)
	c.Cleanup(func() { c.Check(unix.Chflags(l.Dir, 0), qt.IsNil) })

	err := runtime.Prepare(l)
	c.Assert(err, qt.ErrorMatches, `remove the access control list of `+regexp.QuoteMeta(l.Dir)+`: operation not permitted`)
	c.Assert(err, qt.ErrorIs, unix.EPERM)
}
