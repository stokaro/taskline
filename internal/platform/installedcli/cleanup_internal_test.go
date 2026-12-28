package installedcli

import (
	"context"
	"os"
	"testing"

	qt "github.com/frankban/quicktest"
)

func TestWorkingDirectoryCleanupPreservesTheFirstFailure(t *testing.T) {
	t.Parallel()
	const message = "could not clean up"
	version, err := afterCleanup("1.2.3", nil, os.ErrPermission, message)
	qt.Assert(t, version, qt.Equals, "")
	qt.Assert(t, err, qt.ErrorMatches, message)

	indexes, err := afterCleanup([]int{1}, nil, os.ErrPermission, message)
	qt.Assert(t, indexes, qt.IsNil)
	qt.Assert(t, err, qt.ErrorMatches, message)
	for _, cleanupErr := range []error{nil, os.ErrPermission} {
		_, err = afterCleanup("", context.Canceled, cleanupErr, message)
		qt.Assert(t, err, qt.ErrorIs, context.Canceled)
	}
}
