package sqlite_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"
	msqlite "modernc.org/sqlite"

	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// TestMain records the memory map size of every connection the driver
// opens in this test binary, before any test runs, so that registering
// the hook races with no connection.
func TestMain(m *testing.M) {
	msqlite.RegisterConnectionHook(recordConnection)
	os.Exit(m.Run())
}

// opened maps the DSN of each connection the driver opened to the
// mmap_size values its connections reported.
var opened struct {
	sync.Mutex
	sizes map[string][]string
}

// recordConnection records the mmap_size of a new connection. It never
// fails the connection: a test that opens a damaged file expects the
// store's own error, so a failed read is recorded as the value instead.
func recordConnection(conn msqlite.ExecQuerierContext, dsn string) error {
	size := mmapSizeOf(conn)
	opened.Lock()
	defer opened.Unlock()
	if opened.sizes == nil {
		opened.sizes = map[string][]string{}
	}
	if !slices.Contains(opened.sizes[dsn], size) {
		opened.sizes[dsn] = append(opened.sizes[dsn], size)
	}
	return nil
}

// mmapSizeOf reads the connection's mmap_size, or says why it could not.
func mmapSizeOf(conn msqlite.ExecQuerierContext) string {
	rows, err := conn.QueryContext(context.Background(), "PRAGMA mmap_size", nil)
	if err != nil {
		return "unread: " + err.Error()
	}
	v := make([]driver.Value, 1)
	err = rows.Next(v)
	if err = errors.Join(err, rows.Close()); err != nil {
		return "unread: " + err.Error()
	}
	return fmt.Sprint(v[0])
}

// TestEveryConnectionMapsTheFile: every connection the store opens maps
// up to 256 MiB of the database file (ADR 0002). Those are the store's
// writer and readers, the backup's connections to the copy it makes,
// read-write and read-only, and the restore's connections to the backup,
// to the staged copy and to the store it replaces.
func TestEveryConnectionMapsTheFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	c.Assert(s.Backup(bounded(t), backup), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	_, err := sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)

	seen := map[string]bool{}
	opened.Lock()
	defer opened.Unlock()
	for dsn, sizes := range opened.sizes {
		u, err := url.Parse(dsn)
		c.Assert(err, qt.IsNil)
		kind := connectionKind(u, f.path, backup)
		if kind == "" {
			continue
		}
		seen[kind] = true
		c.Check(sizes, qt.DeepEquals, []string{"268435456"}, qt.Commentf("%s: %s", kind, dsn))
	}
	c.Assert(seen, qt.DeepEquals, map[string]bool{
		"writer": true, "readers": true, "store read-only": true, "backup copy": true, "backup copy read-only": true,
		"backup read-only": true, "staging": true,
	})
}

// connectionKind names the connection a DSN opened, or returns "" for a
// connection of another test.
func connectionKind(u *url.URL, store, backup string) string {
	q := u.Query()
	switch {
	case strings.HasPrefix(filepath.Base(filepath.Dir(u.Path)), ".restore-"):
		return "staging"
	case u.Path == backup:
		return "backup read-only"
	case filepath.Dir(u.Path) == filepath.Dir(backup) && q.Get("mode") == "ro":
		return "backup copy read-only"
	case filepath.Dir(u.Path) == filepath.Dir(backup):
		return "backup copy"
	case u.Path != store:
		return ""
	case q.Get("_txlock") == "immediate":
		return "writer"
	case q.Get("_query_only") == "1":
		return "readers"
	case q.Get("mode") == "ro":
		return "store read-only"
	}
	return "store"
}
