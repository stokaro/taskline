// Package migrations holds the numbered, checksummed SQLite schema
// migrations (docs/migrations-and-sync.md §3) and the rules every set of
// migrations must follow. Applying them is the storage adapter's job.
//
// A migration is a file NNNN_name.sql. Versions start at 1 and have no gaps.
// A released migration is listed in released.sum with its checksum and must
// never change again; a correction is a new migration. The release step,
// make release-migrations, appends the migrations a release adds
// (docs/release-operations.md §3).
package migrations

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/go-extras/errx"
)

//go:embed [0-9]*.sql
var files embed.FS

//go:embed released.sum
var releasedSum []byte

// ErrInvalid classifies a migration set that breaks the numbering or
// freezing rules.
var ErrInvalid = errx.NewSentinel("invalid migrations")

var namePattern = regexp.MustCompile(`^(\d{4})_([a-z0-9]+(?:_[a-z0-9]+)*)\.sql$`)

// Migration is one schema migration.
type Migration struct {
	Version int
	// Name is the part of the file name after the version.
	Name string
	// File is the file name.
	File string
	SQL  string
	// Sum is the lowercase hex SHA-256 of the file contents.
	Sum string
}

// All returns the migrations built into the binary in version order, after
// checking them against released.sum.
func All() ([]Migration, error) {
	migs, err := Load(files)
	if err != nil {
		return nil, err
	}
	if err := CheckReleased(migs, releasedSum); err != nil {
		return nil, err
	}
	return migs, nil
}

// Load reads every .sql file at the root of fsys whose name starts with a
// digit as a migration and checks the numbering: valid names, unique
// versions, starting at 1, no gaps.
func Load(fsys fs.FS) ([]Migration, error) {
	// ReadDir returns the entries sorted by name, and the version is a
	// fixed-width prefix, so the files arrive in version order.
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, errx.Wrap("read migrations", err)
	}
	var migs []Migration
	for _, e := range entries {
		// The same selection as the embed pattern: a migration starts with
		// its version. Other .sql files, such as the schema snapshot, are
		// not migrations; a test catches misnamed ones.
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") || e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		m, err := load(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		migs = append(migs, m)
	}
	for i, m := range migs {
		if m.Version != i+1 {
			return nil, invalid("expected migration " + strconv.Itoa(i+1) + ", found " + m.File)
		}
	}
	if len(migs) == 0 {
		return nil, invalid("no migrations")
	}
	return migs, nil
}

func load(fsys fs.FS, name string) (Migration, error) {
	parts := namePattern.FindStringSubmatch(name)
	if parts == nil {
		return Migration{}, invalid("the file name " + name + " is not NNNN_name.sql")
	}
	version, err := strconv.Atoi(parts[1])
	if err != nil || version < 1 {
		return Migration{}, invalid("the file name " + name + " has no valid version")
	}
	content, err := fs.ReadFile(fsys, name)
	if err != nil {
		return Migration{}, errx.Wrap("read "+name, err)
	}
	if len(bytes.TrimSpace(content)) == 0 {
		return Migration{}, invalid(name + " is empty")
	}
	sum := sha256.Sum256(content)
	return Migration{Version: version, Name: parts[2], File: name, SQL: string(content), Sum: hex.EncodeToString(sum[:])}, nil
}

// CheckReleased checks that every migration listed in sum, the contents of a
// released.sum file, exists with the same checksum. Released migrations must
// be the first ones, in order. Each line of sum is "<file> <sha256>"; blank
// lines and lines starting with # are ignored.
func CheckReleased(migs []Migration, sum []byte) error {
	_, err := released(migs, sum)
	return err
}

// Release returns the contents of released.sum after a release: sum as it
// is, followed by a line for every migration of migs that it does not list
// yet. It runs [CheckReleased] first, so a released migration that changed
// is refused rather than frozen again with its new checksum. The release
// step writes the result with make release-migrations.
func Release(migs []Migration, sum []byte) ([]byte, error) {
	n, err := released(migs, sum)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(sum)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	for _, m := range migs[n:] {
		out = append(out, SumLine(m)+"\n"...)
	}
	return out, nil
}

// released checks sum against migs and returns how many migrations it
// lists.
func released(migs []Migration, sum []byte) (int, error) {
	byFile := make(map[string]Migration, len(migs))
	for _, m := range migs {
		byFile[m.File] = m
	}
	sc := bufio.NewScanner(bytes.NewReader(sum))
	n := 0
	for line := 1; sc.Scan(); line++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		file, want, ok := strings.Cut(text, " ")
		if !ok || strings.ContainsAny(want, " \t") {
			return 0, invalid("released.sum line " + strconv.Itoa(line) + " is not \"<file> <sha256>\"")
		}
		m, found := byFile[file]
		switch {
		case !found:
			return 0, invalid("the released migration " + file + " is missing")
		case m.Sum != want:
			return 0, invalid("the released migration " + file + " was changed; add a new migration instead")
		case m.Version != n+1:
			return 0, invalid("released.sum lists " + file + " out of order")
		}
		n++
	}
	if err := sc.Err(); err != nil {
		return 0, errx.Wrap("read released.sum", err)
	}
	return n, nil
}

// SumLine returns the released.sum line for m.
func SumLine(m Migration) string { return m.File + " " + m.Sum }

func invalid(msg string) error { return errx.Classify(errors.New(msg), ErrInvalid) }
