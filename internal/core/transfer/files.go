package transfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/privfile"
)

// An older binary that does not read the journal also refuses this file.
func fence() []byte {
	return bytes.Repeat([]byte("Taskline authority transfer in progress or retired.\n"), 32)
}

func isFence(path string) bool {
	b, err := privfile.Read(path, 4096)
	return err == nil && bytes.Equal(b, fence())
}

func checkSidecars(path string) error {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
			return errors.New("stop the writer and checkpoint its journal before handoff")
		}
	}
	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func digest(path string) (string, int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", 0, errors.New("expected a private regular file")
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	size, copyErr := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), size, errors.Join(copyErr, f.Close())
}

func enough(dir string, size int64) error {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return err
	}
	return checkSpace(size, st.Bsize, st.Bavail)
}

// Reserve one extra block per copy for growth and metadata.
func checkSpace[B int64 | uint32 | int32](size int64, block B, available uint64) error {
	if size <= 0 || block <= 0 || uint64(size)/uint64(block)+1 > available/3 {
		return errors.New("need space for three copies of the store")
	}
	return nil
}

// Install uses a rename in the same directory. On restart after the
// rename, the hash of the installed file proves which step completed.
func (m *machine) install(file, want string) error {
	live := m.file(StoreFile)
	if err := checkSidecars(live); err != nil {
		return err
	}
	path := live
	if isFence(live) {
		path = file
	}
	hash, _, err := digest(path)
	if err != nil || hash != want {
		return errors.New("staged database missing or changed")
	}
	if path != live {
		return errors.Join(os.Rename(path, live), syncDir(m.Dir))
	}
	return syncDir(m.Dir)
}

func (m *machine) stage() string    { return m.file("prepared-" + m.last.Plan.ID + ".sqlite") }
func (m *machine) recovery() string { return m.file("retained-" + m.last.Plan.ID + ".sqlite") }
