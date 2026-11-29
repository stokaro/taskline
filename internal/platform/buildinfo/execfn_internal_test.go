package buildinfo

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
)

// The tests in this file are white-box: the auxiliary vector and the
// memory of the test process are fixed, and only Linux has AT_EXECFN, so
// only chosen inputs put a path on the next page, past PATH_MAX or out of
// reach. The tests in current_test.go cover the rule end to end on Linux.

// testPage is the page size of the memory the tests make up.
const testPage = 16

// memoryFile writes mem to a file and returns the function that opens it,
// a stand-in for /proc/self/mem.
func memoryFile(c *qt.C, mem []byte) func() (*os.File, error) {
	c.Helper()
	path := filepath.Join(c.TempDir(), "mem")
	c.Assert(os.WriteFile(path, mem, 0o600), qt.IsNil)
	return func() (*os.File, error) { return os.Open(filepath.Clean(path)) }
}

// pages pads s with NUL bytes to whole pages, as a mapping ends at a page
// boundary.
func pages(s string) []byte {
	b := []byte(s)
	return append(b, make([]byte, testPage-len(b)%testPage)...)
}

func TestReadCString(t *testing.T) {
	t.Parallel()
	crossing := pages(string(bytes.Repeat([]byte{'-'}, testPage-3)) + "/bin/taskline\x00")
	long := bytes.Repeat([]byte{'a'}, pathMax+2*testPage)
	tests := []struct {
		name string
		mem  []byte
		addr uintptr
		want string
		err  string
	}{
		{name: "within a page", mem: pages("--/bin/taskline\x00"), addr: 2, want: "/bin/taskline"},
		{name: "across pages", mem: crossing, addr: testPage - 3, want: "/bin/taskline"},
		{name: "on the last byte of a page", mem: pages("---------------\x00"), addr: testPage - 1, want: ""},
		{name: "empty", mem: pages("\x00"), addr: 0, want: ""},
		{name: "longer than PATH_MAX", mem: long, addr: 0, err: "the path is longer than PATH_MAX"},
		{
			name: "PATH_MAX without its NUL", mem: append(bytes.Repeat([]byte{'a'}, pathMax), pages("\x00")...), addr: 0,
			err: "the path is longer than PATH_MAX",
		},
		{
			name: "PATH_MAX with its NUL", mem: pages(strings.Repeat("a", pathMax-1) + "\x00"), addr: 0,
			want: strings.Repeat("a", pathMax-1),
		},
		{name: "unreadable", mem: []byte("/bin"), addr: 0, err: "EOF"},
		{name: "out of range", mem: nil, addr: math.MaxInt64 - testPage + 1, err: "the address is out of range"},
		{name: "at the end of the range", mem: nil, addr: math.MaxInt64 - testPage, err: "EOF"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			got, err := readCString(bytes.NewReader(tc.mem), tc.addr, testPage)
			if tc.err != "" {
				c.Assert(err, qt.ErrorMatches, tc.err)
				return
			}
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

func TestExecFnPath(t *testing.T) {
	t.Parallel()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	const atPageSize = 6 // AT_PAGESZ, an entry that is not AT_EXECFN
	refused := func() (*os.File, error) { return nil, errors.New("refused") }
	tests := []struct {
		name string
		vec  [][2]uintptr
		err  error
		mem  []byte
		open func() (*os.File, error)
		want string
	}{
		{
			name: "an absolute path", vec: [][2]uintptr{{atPageSize, 4096}, {atExecFn, testPage}},
			mem: pages(string(make([]byte, testPage)) + "/usr/bin/taskline\x00"), want: "/usr/bin/taskline",
		},
		{
			name: "a relative path", vec: [][2]uintptr{{atExecFn, 2}}, mem: pages("--./bin/taskline\x00"),
			want: filepath.Join(wd, "bin", "taskline"),
		},
		{name: "no entry", vec: [][2]uintptr{{atPageSize, 4096}}, mem: pages("/usr/bin/taskline\x00")},
		{name: "no vector", err: errors.New("unsupported"), vec: [][2]uintptr{{atExecFn, 0}}, mem: pages("/usr/bin/taskline\x00")},
		{name: "an empty path", vec: [][2]uintptr{{atExecFn, 0}}, mem: pages("\x00")},
		{name: "an unreadable path", vec: [][2]uintptr{{atExecFn, 0}}, mem: []byte("/usr")},
		{name: "memory that cannot be opened", vec: [][2]uintptr{{atExecFn, 0}}, open: refused},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			open := tc.open
			if open == nil {
				open = memoryFile(c, tc.mem)
			}
			auxv := func() ([][2]uintptr, error) { return tc.vec, tc.err }
			c.Assert(execFnPath(auxv, open, testPage), qt.Equals, tc.want)
		})
	}
}

func TestReadExecFnReportsAFailedClose(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	open := memoryFile(c, pages("/usr/bin/taskline\x00"))
	closed := func() (*os.File, error) {
		f, err := open()
		if err == nil {
			err = f.Close()
		}
		return f, err
	}
	_, err := readExecFn(closed, 0, testPage)
	c.Assert(err, qt.ErrorMatches, `(?s).*file already closed.*`)
}

func TestAbsolute(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	wd, err := os.Getwd()
	c.Assert(err, qt.IsNil)
	c.Assert(absolute("./bin/taskline"), qt.Equals, filepath.Join(wd, "bin", "taskline"))
	c.Assert(absolute("/usr/bin/taskline"), qt.Equals, "/usr/bin/taskline")
}
