package servercmd

import (
	"io"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"
)

func TestRestoreRequiresRegisteredInstallation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	root := shortRoot(c)
	data := filepath.Join(root, "server")
	args := []string{"restore", "-data", data, "-in", filepath.Join(root, "unknown.sqlite")}
	c.Assert(run(t.Context(), args, io.Discard), qt.IsNotNil)
	c.Assert(run(t.Context(), []string{"init", "-data", data}, io.Discard), qt.IsNil)
	c.Assert(run(t.Context(), args, io.Discard), qt.ErrorMatches, ".*registered server workspace.*")
}
