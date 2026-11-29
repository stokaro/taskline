package buildinfo

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
)

// atExecFn is AT_EXECFN of <elf.h>: the entry of the auxiliary vector
// whose value is the address of the path that execve(2) was given.
const atExecFn = 31

// pathMax is PATH_MAX on Linux, the longest path execve(2) takes.
const pathMax = 4096

// execFnPath returns the path that the AT_EXECFN entry of the auxiliary
// vector points to, made absolute against the working directory, or ""
// when the vector has no such entry or the path cannot be read. The
// function auxv returns the vector, open opens the memory of this process,
// and page is its page size. Only Linux has the entry ([executedPath]);
// the code is portable so that the tests of every platform reach it.
func execFnPath(auxv func() ([][2]uintptr, error), open func() (*os.File, error), page int) string {
	vec, err := auxv()
	if err != nil {
		return ""
	}
	for _, kv := range vec {
		if kv[0] != atExecFn {
			continue
		}
		path, err := readExecFn(open, kv[1], page)
		if err != nil || path == "" {
			return ""
		}
		return absolute(path)
	}
	return ""
}

// readExecFn reads the string at addr in the memory that open opens.
func readExecFn(open func() (*os.File, error), addr uintptr, page int) (path string, err error) {
	f, err := open()
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return readCString(f, addr, page)
}

// readCString reads the NUL-terminated string at addr in mem, one page at
// a time, so that no read reaches past the page that holds the end of the
// string, which may be the last page of its mapping. A string longer than
// PATH_MAX is an error.
func readCString(mem io.ReaderAt, addr uintptr, page int) (string, error) {
	var out []byte
	for len(out) < pathMax {
		if addr > math.MaxInt64-uintptr(page) {
			return "", errors.New("the address is out of range")
		}
		buf := make([]byte, page-int(addr%uintptr(page)))
		off := int64(addr) // #nosec G115 -- addr is below math.MaxInt64, checked above
		if _, err := mem.ReadAt(buf, off); err != nil {
			return "", err
		}
		if before, _, found := bytes.Cut(buf, []byte{0}); found {
			return string(append(out, before...)), nil
		}
		out = append(out, buf...)
		addr += uintptr(len(buf))
	}
	return "", errors.New("the path is longer than PATH_MAX")
}

// absolute makes path absolute against the working directory. Current
// runs at startup, before the process changes its directory, so that is
// the directory the path was given in.
func absolute(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return filepath.Join(wd, path)
}
