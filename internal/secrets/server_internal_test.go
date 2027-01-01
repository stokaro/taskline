package secrets

import (
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/privfile"
)

func TestVaultPublicationLimitIncludesEnvelope(t *testing.T) {
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "vault")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	v := vault{dir: dir}
	file := filepath.Join(v.dir, vaultName)
	data := make([]byte, vaultLimit+1)
	data[vaultLimit-1] = 1
	c.Assert(v.publish(data[:vaultLimit]), qt.IsNil)
	data[vaultLimit-1] = 2
	c.Assert(v.publish(data), qt.ErrorIs, ErrUnavailable)
	info, err := os.Stat(file)
	c.Assert(err, qt.IsNil)
	c.Assert(info.Size(), qt.Equals, int64(vaultLimit))
	kept, err := privfile.Read(file, vaultLimit)
	c.Assert(err, qt.IsNil)
	c.Assert(kept[len(kept)-1], qt.Equals, byte(1))
}
