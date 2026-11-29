package buildinfo_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/buildinfo"
)

func TestIDOfHashesTheFileContents(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	dir := t.TempDir()
	content := []byte("synthetic executable bytes")
	path := filepath.Join(dir, "probe")
	c.Assert(os.WriteFile(path, content, 0o600), qt.IsNil)

	sum := sha256.Sum256(content)
	id, err := buildinfo.IDOf(path)
	c.Assert(err, qt.IsNil)
	c.Assert(id, qt.Equals, "sha256:"+hex.EncodeToString(sum[:]))

	c.Assert(os.WriteFile(path, append(content, '!'), 0o600), qt.IsNil)
	changed, err := buildinfo.IDOf(path)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.Not(qt.Equals), id, qt.Commentf("a changed file must have a different build ID"))
}

func TestIDOfMissingFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, err := buildinfo.IDOf(filepath.Join(t.TempDir(), "missing"))
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
}

func TestIDOfUnreadableFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	// A directory opens but cannot be read as a stream of bytes.
	_, err := buildinfo.IDOf(t.TempDir())
	c.Assert(err, qt.ErrorMatches, "hash the executable: .*")
}

func TestCurrentDescribesTheTestBinary(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	info, err := buildinfo.Current()
	c.Assert(err, qt.IsNil)
	c.Assert(filepath.IsAbs(info.Path), qt.IsTrue)
	c.Assert(strings.HasPrefix(info.ID, buildinfo.Prefix), qt.IsTrue)
	c.Assert(len(info.ID), qt.Equals, len(buildinfo.Prefix)+64)

	again, err := buildinfo.IDOf(info.Path)
	c.Assert(err, qt.IsNil)
	c.Assert(again, qt.Equals, info.ID)
}
