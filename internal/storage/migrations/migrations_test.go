package migrations_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/migrations"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestAllBuiltInMigrations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	migs, err := migrations.All()
	c.Assert(err, qt.IsNil, qt.Commentf("the built-in migrations must satisfy the numbering and freezing rules"))
	c.Assert(migs[0].Version, qt.Equals, 1)
	c.Assert(migs[0].Name, qt.Equals, "initial")
	c.Assert(migs[0].File, qt.Equals, "0001_initial.sql")
	content, err := os.ReadFile("0001_initial.sql")
	c.Assert(err, qt.IsNil)
	c.Assert(migs[0].SQL, qt.Equals, string(content))
	c.Assert(migs[0].Sum, qt.Equals, sum(string(content)))
	c.Assert(migrations.SumLine(migs[0]), qt.Equals, "0001_initial.sql "+sum(string(content)))
}

// TestNoStrayFiles catches a misnamed migration that the embed pattern
// would silently skip, such as "1_fix.sql" or "fix.sql".
func TestNoStrayFiles(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	entries, err := os.ReadDir(".")
	c.Assert(err, qt.IsNil)
	migs, err := migrations.All()
	c.Assert(err, qt.IsNil)
	known := map[string]bool{"schema.sql": true}
	for _, m := range migs {
		known[m.File] = true
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			c.Assert(known[e.Name()], qt.IsTrue, qt.Commentf("%s is not a migration", e.Name()))
		}
	}
}

// release makes TestReleasedMigrationsAreFrozen append the unreleased
// migrations to released.sum before it checks the file. Only the release
// step sets it, through make release-migrations.
var release = flag.Bool("release", false, "append every migration that released.sum does not list yet")

// TestReleasedMigrationsAreFrozen reads released.sum from the source tree, so
// it fails when a released migration is edited even if All was not called.
func TestReleasedMigrationsAreFrozen(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	dir, err := os.OpenRoot(".")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(dir.Close(), qt.IsNil) })
	released, err := dir.ReadFile("released.sum")
	c.Assert(err, qt.IsNil)
	migs, err := migrations.Load(dir.FS())
	c.Assert(err, qt.IsNil)
	if *release {
		released, err = migrations.Release(migs, released)
		c.Assert(err, qt.IsNil)
		// The file exists, so WriteFile keeps its mode.
		c.Assert(dir.WriteFile("released.sum", released, 0o600), qt.IsNil)
	}
	c.Assert(migrations.CheckReleased(migs, released), qt.IsNil)
}

// TestReleaseFreezesTheBuiltInMigrations releases a copy of the source tree
// and then edits a migration in the copy, as a change after a release
// would: the check fails and a second release refuses to freeze the edit.
func TestReleaseFreezesTheBuiltInMigrations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	migs, err := migrations.Load(os.DirFS("."))
	c.Assert(err, qt.IsNil)
	tree := fstest.MapFS{}
	for _, m := range migs {
		tree[m.File] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	sum, err := migrations.Release(migs, nil)
	c.Assert(err, qt.IsNil)
	lines := strings.Split(strings.TrimSuffix(string(sum), "\n"), "\n")
	c.Assert(lines, qt.HasLen, len(migs))
	c.Assert(migrations.CheckReleased(migs, sum), qt.IsNil)

	tree[migs[0].File].Data = append(tree[migs[0].File].Data, "\n-- edited after the release\n"...)
	edited, err := migrations.Load(tree)
	c.Assert(err, qt.IsNil)
	err = migrations.CheckReleased(edited, sum)
	c.Assert(err, qt.ErrorIs, migrations.ErrInvalid)
	c.Assert(err, qt.ErrorMatches, "the released migration "+migs[0].File+" was changed; add a new migration instead")
	again, err := migrations.Release(edited, sum)
	c.Assert(err, qt.ErrorIs, migrations.ErrInvalid)
	c.Assert(again, qt.IsNil)
}

func TestRelease(t *testing.T) {
	t.Parallel()
	migs, err := migrations.Load(fstest.MapFS{
		"0001_a.sql": file("A"),
		"0002_b.sql": file("B"),
	})
	qt.New(t).Assert(err, qt.IsNil)
	a, b := migrations.SumLine(migs[0]), migrations.SumLine(migs[1])

	tests := []struct {
		name string
		sum  string
		want string
	}{
		{"first release", "", a + "\n" + b + "\n"},
		{"one released", a + "\n", a + "\n" + b + "\n"},
		{"no final newline", a, a + "\n" + b + "\n"},
		{"comments kept", "# released\n\n" + a + "\n", "# released\n\n" + a + "\n" + b + "\n"},
		{"nothing new", a + "\n" + b + "\n", a + "\n" + b + "\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := migrations.Release(migs, []byte(tc.sum))
			c.Assert(err, qt.IsNil)
			c.Assert(string(got), qt.Equals, tc.want)
			c.Assert(migrations.CheckReleased(migs, got), qt.IsNil)
		})
	}
}

func TestReleaseRefusesAMismatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	migs, err := migrations.Load(fstest.MapFS{"0001_a.sql": file("A")})
	c.Assert(err, qt.IsNil)

	stale := []byte("0001_a.sql " + sum("A before the edit") + "\n")
	got, err := migrations.Release(migs, stale)
	c.Assert(err, qt.ErrorIs, migrations.ErrInvalid)
	c.Assert(err, qt.ErrorMatches, "the released migration 0001_a.sql was changed; add a new migration instead")
	c.Assert(got, qt.IsNil)
}

func TestLoadOrdersAndHashes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	migs, err := migrations.Load(fstest.MapFS{
		"0002_second.sql": file("CREATE TABLE b (x INTEGER);"),
		"0001_first.sql":  file("CREATE TABLE a (x INTEGER);"),
		"README.md":       file("not a migration"),
		"schema.sql":      file("not a migration either"),
		"sub/0003_x.sql":  file("ignored: not at the root"),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(migs, qt.DeepEquals, []migrations.Migration{
		{Version: 1, Name: "first", File: "0001_first.sql", SQL: "CREATE TABLE a (x INTEGER);", Sum: sum("CREATE TABLE a (x INTEGER);")},
		{Version: 2, Name: "second", File: "0002_second.sql", SQL: "CREATE TABLE b (x INTEGER);", Sum: sum("CREATE TABLE b (x INTEGER);")},
	})
}

func TestLoadRejects(t *testing.T) {
	t.Parallel()
	ok := file("SELECT 1;")
	tests := []struct {
		name string
		fsys fstest.MapFS
		msg  string
	}{
		{"empty set", fstest.MapFS{}, "no migrations"},
		{"short version", fstest.MapFS{"001_a.sql": ok}, "the file name 001_a.sql is not NNNN_name.sql"},
		{"no name", fstest.MapFS{"0001.sql": ok}, "the file name 0001.sql is not NNNN_name.sql"},
		{"uppercase name", fstest.MapFS{"0001_Init.sql": ok}, "the file name 0001_Init.sql is not NNNN_name.sql"},
		{"double underscore", fstest.MapFS{"0001_a__b.sql": ok}, "the file name 0001_a__b.sql is not NNNN_name.sql"},
		{"version zero", fstest.MapFS{"0000_a.sql": ok}, "the file name 0000_a.sql has no valid version"},
		{"gap", fstest.MapFS{"0001_a.sql": ok, "0003_c.sql": ok}, "expected migration 2, found 0003_c.sql"},
		{"version starting with 9", fstest.MapFS{"0001_a.sql": ok, "9001_z.sql": ok}, "expected migration 2, found 9001_z.sql"},
		{"does not start at 1", fstest.MapFS{"0002_b.sql": ok}, "expected migration 1, found 0002_b.sql"},
		{"duplicate version", fstest.MapFS{"0001_a.sql": ok, "0001_b.sql": ok}, "expected migration 2, found 0001_b.sql"},
		{"empty file", fstest.MapFS{"0001_a.sql": file(" \n\t")}, "0001_a.sql is empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			migs, err := migrations.Load(tc.fsys)
			c.Assert(err, qt.ErrorIs, migrations.ErrInvalid)
			c.Assert(err, qt.ErrorMatches, tc.msg)
			c.Assert(migs, qt.IsNil)
		})
	}
}

func TestCheckReleased(t *testing.T) {
	t.Parallel()
	migs, err := migrations.Load(fstest.MapFS{
		"0001_a.sql": file("A"),
		"0002_b.sql": file("B"),
	})
	qt.New(t).Assert(err, qt.IsNil)
	a, b := migrations.SumLine(migs[0]), migrations.SumLine(migs[1])

	tests := []struct {
		name string
		sum  string
		msg  string
	}{
		{"nothing released", "", ""},
		{"comments and blank lines", "# released\n\n" + a + "\n", ""},
		{"all released", a + "\n" + b + "\n", ""},
		{"surrounding space", "  " + a + "  \n", ""},
		{"changed", "0001_a.sql " + sum("A edited"), "the released migration 0001_a.sql was changed; add a new migration instead"},
		{"missing", a + "\n" + b + "\n0003_c.sql " + sum("C"), "the released migration 0003_c.sql is missing"},
		{"out of order", b, "released.sum lists 0002_b.sql out of order"},
		{"swapped", b + "\n" + a, "released.sum lists 0002_b.sql out of order"},
		{"malformed", "0001_a.sql", `released.sum line 1 is not "<file> <sha256>"`},
		{"extra field", a + " extra", `released.sum line 1 is not "<file> <sha256>"`},
		{"malformed after comments", "# released\n" + a + "\nbroken", `released.sum line 3 is not "<file> <sha256>"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			err := migrations.CheckReleased(migs, []byte(tc.sum))
			if tc.msg == "" {
				c.Assert(err, qt.IsNil)
				return
			}
			c.Assert(err, qt.ErrorIs, migrations.ErrInvalid)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

func TestCheckReleasedReportsAnUnreadableSum(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	migs, err := migrations.Load(fstest.MapFS{"0001_a.sql": file("A")})
	c.Assert(err, qt.IsNil)

	// A line longer than the scanner's buffer stops the scan with an error.
	err = migrations.CheckReleased(migs, []byte("0001_a.sql "+strings.Repeat("f", 70_000)))
	c.Assert(err, qt.ErrorIs, bufio.ErrTooLong)
	c.Assert(err, qt.ErrorMatches, "read released.sum: .*")
}
