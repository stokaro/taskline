//go:build darwin

package privfile

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"
)

// TestACLResult is a white-box test: a volume whose setattrlist answers
// ENOTSUP, such as a FAT disk, exists only after mounting a disk image,
// which a unit test should not do. The black-box tests in
// acl_darwin_test.go cover the other answers through [Stage]. The
// build constraint keeps it to macOS, which a file name ending in
// _internal_test.go cannot.
func TestACLResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"removed", nil, ""},
		{"ENOTSUP", unix.ENOTSUP, ""},
		{"EOPNOTSUPP", unix.EOPNOTSUPP, ""},
		{"refused", unix.EPERM, "remove the access control list of /data/mcp-clients: operation not permitted"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			err := aclResult("/data/mcp-clients", tc.err)
			if tc.want == "" {
				c.Assert(err, qt.IsNil)
				return
			}
			c.Assert(err, qt.ErrorMatches, tc.want)
			c.Assert(err, qt.ErrorIs, tc.err)
		})
	}
}
