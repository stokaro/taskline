// Package privfile writes and reads small files that only their owner may
// read, such as the token file of an MCP client. A file is replaced
// atomically: it is written and synced under a temporary name in the same
// directory, renamed over the old one, and the directory is synced, so a
// crash leaves either the old file or the new one, never a mix.
//
// On macOS the directory and the file this package writes carry no
// extended ACL: one the directory inherited from its parent is removed
// before a file is created in it. [Read] cannot see an ACL, because
// reading one takes getattrlist or acl_get_file, which golang.org/x/sys
// does not wrap and which this module cannot call without cgo or unsafe.
// A file or directory that someone gave an ACL after this package wrote
// it is therefore read all the same; the next [Stage] in that directory
// removes the directory's ACL.
package privfile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/go-extras/errx"
)

// Modes of what this package creates.
const (
	DirMode  fs.FileMode = 0o700
	FileMode fs.FileMode = 0o600
)

// ErrInsecure classifies a file or directory that another user owns or may
// reach, or that is not the kind of file it should be.
var ErrInsecure = errx.NewSentinel("insecure file")

// ErrTooLarge classifies a file longer than the limit given to [Read].
var ErrTooLarge = errx.NewSentinel("file too large")

// Staged is a file written under a temporary name that waits to replace
// its target.
type Staged struct {
	dir, tmp, target string
	done             bool
}

// Stage writes data to a new file in dir with mode 0600 and syncs it. It
// creates dir with mode 0700 when it is missing, and refuses one that is a
// symbolic link, belongs to another user or is open to others. On macOS
// it removes any extended ACL of dir before it creates the file, so the
// file inherits none. The target name is a plain file name in dir.
func Stage(dir, name string, data []byte) (*Staged, error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return nil, errx.Classify(errors.New("the file name "+strconv.Quote(name)+" is not a plain name"), ErrInsecure)
	}
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, "."+name+".*.tmp")
	if err != nil {
		return nil, errx.Wrap("create a file in "+dir, err)
	}
	s := &Staged{dir: dir, tmp: f.Name(), target: filepath.Join(dir, name)}
	// CreateTemp already uses 0600; the explicit mode does not depend on
	// that detail. The directory has no ACL by now, so the file inherits
	// none. A failed step does not skip the later ones, which are harmless
	// on a file that is then removed.
	chmodErr := f.Chmod(FileMode)
	_, writeErr := f.Write(data)
	if err = errors.Join(chmodErr, writeErr, f.Sync(), f.Close()); err != nil {
		return nil, errors.Join(errx.Wrap("write "+s.tmp, err), s.Discard())
	}
	return s, nil
}

// Publish renames the file over its target and syncs the directory, so the
// new file survives a crash.
func (s *Staged) Publish() error {
	if s.done {
		return errors.New("the staged file " + s.tmp + " is already published or discarded")
	}
	s.done = true
	if err := os.Rename(s.tmp, s.target); err != nil {
		return errors.Join(errx.Wrap("replace "+s.target, err), os.Remove(s.tmp))
	}
	return syncDir(s.dir)
}

// Discard removes the temporary file. It does nothing after [Staged.Publish]
// or a previous Discard.
func (s *Staged) Discard() error {
	if s.done {
		return nil
	}
	s.done = true
	if err := os.Remove(s.tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errx.Wrap("remove "+s.tmp, err)
	}
	return nil
}

// Remove deletes the file name in dir and syncs dir. A missing file or
// directory is not an error.
func Remove(dir, name string) error {
	path := filepath.Join(dir, name)
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errx.Wrap("remove "+path, err)
	}
	return syncDir(dir)
}

// Read returns the contents of the file at path. It refuses a symbolic
// link, anything but a regular file, a file of another user, a file that
// others may read or write, and a file longer than limit bytes.
func Read(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, insecure(path, "is a symbolic link")
	}
	if err != nil {
		return nil, errx.Wrap("open "+path, err)
	}
	data, err := readPrivate(f, path, limit)
	return data, errors.Join(err, f.Close())
}

func readPrivate(f *os.File, path string, limit int64) ([]byte, error) {
	if err := checkOpened(f, path); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errx.Wrap("read "+path, err)
	}
	if int64(len(data)) > limit {
		return nil, errx.Classify(errors.New(path+" is longer than "+strconv.FormatInt(limit, 10)+" bytes"), ErrTooLarge)
	}
	return data, nil
}

// ensureDir creates dir with [DirMode], or checks the one that exists, and
// removes its extended ACL, if any.
func ensureDir(dir string) error {
	err := os.Mkdir(dir, DirMode)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return errx.Wrap("create "+dir, err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return errx.Wrap("inspect "+dir, err)
	}
	if err := checkOwned(dir, fi, fs.ModeDir); err != nil {
		return err
	}
	return ClearACL(dir)
}

// checkOwned checks that fi describes a file of the wanted kind,
// [fs.ModeDir] or 0 for a regular file, that only the effective user of
// this process owns and may reach.
func checkOwned(path string, fi fs.FileInfo, want fs.FileMode) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if fi.Mode()&fs.ModeSymlink != 0 {
		return insecure(path, "is a symbolic link")
	}
	if fi.Mode().Type() != want {
		kinds := map[fs.FileMode]string{fs.ModeDir: "directory", 0: "regular file"}
		return insecure(path, "is not a "+kinds[want])
	}
	if !ok || int(st.Uid) != os.Geteuid() {
		return insecure(path, "is owned by another user")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return insecure(path, "is open to other users (mode "+strconv.FormatUint(uint64(fi.Mode().Perm()), 8)+")")
	}
	return nil
}

func insecure(path, why string) error {
	return errx.Classify(errors.New(path+" "+why), ErrInsecure)
}

func syncDir(dir string) error {
	f, err := os.Open(filepath.Clean(dir))
	if err != nil {
		return errx.Wrap("sync "+dir, err)
	}
	return errors.Join(errx.Wrap("sync "+dir, f.Sync()), f.Close())
}

// checkOpened checks the file that f opened, so the check and the read
// see the same file.
func checkOpened(f *os.File, path string) error {
	fi, err := f.Stat()
	if err != nil {
		return errx.Wrap("inspect "+path, err)
	}
	return checkOwned(path, fi, 0)
}
