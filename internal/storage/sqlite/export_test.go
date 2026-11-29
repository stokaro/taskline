package sqlite_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// exportDoc is an export as a reader decodes it.
type exportDoc struct {
	Header struct {
		Format            string `json:"format"`
		FormatVersion     int    `json:"format_version"`
		StoreID           string `json:"store_id"`
		SchemaVersion     int    `json:"schema_version"`
		RestoreGeneration int64  `json:"restore_generation"`
		ExportedAt        string `json:"exported_at"`
	} `json:"header"`
	Tables []struct {
		Name    string           `json:"name"`
		Columns jsontext.Value   `json:"columns"`
		Rows    []jsontext.Value `json:"rows"`
	} `json:"tables"`
	Manifest sqlite.Manifest `json:"manifest"`
}

// export exports the store and decodes the document.
func export(c *qt.C, s *sqlite.Store) (exportDoc, sqlite.Manifest) {
	c.Helper()
	var buf bytes.Buffer
	m, err := s.Export(bounded(c), &buf)
	c.Assert(err, qt.IsNil)
	var doc exportDoc
	c.Assert(json.Unmarshal(buf.Bytes(), &doc), qt.IsNil, qt.Commentf("%s", buf.String()))
	return doc, m
}

// seed writes an organization, a group and a task in it, each of the
// two with a resume note, the task as the owner's current context, and an
// MCP client.
func seed(c *qt.C, f *fixture, s *sqlite.Store) {
	c.Helper()
	svc := application.New(application.Config{
		Store: s, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage, Tokens: &memTokens{files: map[string]string{}},
		Random: bytes.NewReader(bytes.Repeat([]byte("export-entropy-"), 64)),
	})
	c.Cleanup(svc.Close)
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace
	_, err := svc.CreateOrganization(bounded(c), owner,
		application.CreateOrganization{Workspace: ws, Key: f.key(), ID: f.orgID(), Name: "Acme"})
	c.Assert(err, qt.IsNil)
	group := f.groupID()
	_, err = svc.CreateGroup(bounded(c), owner, application.CreateGroup{Workspace: ws, Key: f.key(), ID: group, Name: "Work"})
	c.Assert(err, qt.IsNil)
	task := f.taskID()
	_, err = svc.CreateTask(bounded(c), owner,
		application.CreateTask{Workspace: ws, Key: f.key(), ID: task, Title: "Exported", Group: group})
	c.Assert(err, qt.IsNil)
	// Resume notes and a current context.
	_, err = svc.ParkContext(bounded(c), owner, application.ParkContext{
		Workspace: ws, Key: f.key(), Target: domain.TaskContext(task), ExpectedRevision: 1, Note: "Check the totals",
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.ParkContext(bounded(c), owner, application.ParkContext{
		Workspace: ws, Key: f.key(), Target: domain.GroupContext(group), ExpectedRevision: 1, Note: "Plan the quarter\nthen the budget",
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.ResumeContext(bounded(c), owner,
		application.ResumeContext{Workspace: ws, Key: f.key(), Target: domain.TaskContext(task)})
	c.Assert(err, qt.IsNil)
	_, err = svc.RegisterClient(bounded(c), owner, application.RegisterClient{Name: "codex-personal"})
	c.Assert(err, qt.IsNil)
}

// TestExportHoldsEveryTable: an export names its format and the store,
// holds every table of the schema in name order with its columns and
// rows, leaves out the token hashes and the restore generation, and ends
// with the manifest it returns, whose digests a reader computes again from
// the document. Two exports of the same data have the same manifest.
func TestExportHoldsEveryTable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	doc, m := export(c, s)
	info := s.Info()

	c.Assert([]any{doc.Header.Format, doc.Header.FormatVersion, doc.Header.StoreID, doc.Header.SchemaVersion},
		qt.DeepEquals, []any{sqlite.ExportFormat, sqlite.ExportVersion, info.StoreID, newest(c)})
	c.Assert(doc.Header.RestoreGeneration, qt.Not(qt.Equals), int64(0))
	c.Assert(doc.Header.ExportedAt, qt.Not(qt.Equals), "")
	c.Assert(doc.Manifest, qt.DeepEquals, m)
	c.Assert([]any{m.StoreID, m.SchemaVersion, m.ChangeSeqs}, qt.DeepEquals,
		[]any{info.StoreID, newest(c), map[string]int64{info.Workspace.String(): 6}})

	tables := column[string](c, f.raw(), `SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite%' ORDER BY name`)
	// The search index and the tables FTS5 keeps it in are derived: the
	// store rebuilds them from tasks, so the export leaves them out.
	derived := []string{"task_search", "task_search_config", "task_search_data", "task_search_docsize", "task_search_idx"}
	for _, table := range derived {
		c.Assert(slices.Contains(tables, table), qt.IsTrue, qt.Commentf("the schema has no table %s", table))
	}
	tables = slices.DeleteFunc(tables, func(table string) bool { return slices.Contains(derived, table) })
	var names []string
	for _, table := range doc.Tables {
		names = append(names, table.Name)
		var cols []string
		c.Assert(json.Unmarshal(table.Columns, &cols), qt.IsNil)
		want := column[string](c, f.raw(), `SELECT name FROM pragma_table_info(?) ORDER BY cid`, table.Name)
		want = slices.DeleteFunc(want, func(col string) bool {
			return col == "token_hash" || col == "restore_generation" || col == "pairing_code_hash"
		})
		c.Assert(cols, qt.DeepEquals, want, qt.Commentf("%s", table.Name))
		count := column[int](c, f.raw(), `SELECT count(*) FROM "`+table.Name+`"`)
		c.Assert(table.Rows, qt.HasLen, count[0], qt.Commentf("%s", table.Name))

		sum := sha256.New()
		for _, v := range append([]jsontext.Value{table.Columns}, table.Rows...) {
			sum.Write(v)
			sum.Write([]byte{'\n'})
		}
		c.Assert(m.Tables[table.Name], qt.Equals, sqlite.TableDigest{Rows: count[0], SHA256: hex.EncodeToString(sum.Sum(nil))},
			qt.Commentf("%s", table.Name))
	}
	c.Assert(names, qt.DeepEquals, tables)
	c.Assert(slices.Sorted(maps.Keys(m.Tables)), qt.DeepEquals, tables)
	for _, table := range []string{
		"tasks", "groups", "organizations", "mcp_clients", "provenance_edges", "change_records", "current_contexts",
	} {
		c.Assert(m.Tables[table].Rows > 0, qt.IsTrue, qt.Commentf("%s", table))
	}

	_, again := export(c, s)
	c.Assert(again, qt.DeepEquals, m, qt.Commentf("the same data, the same manifest"))
}

// TestExportRefusesAnUnclassifiedTable: a table that is neither exported
// nor declared derived fails the export, so a migration that adds one
// must classify it.
func TestExportRefusesAnUnclassifiedTable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	extra := fmt.Sprintf("%04d_unclassified.sql", newest(c)+1)
	fsys := fstest.MapFS{extra: &fstest.MapFile{Data: []byte(`CREATE TABLE attachments (id TEXT PRIMARY KEY) STRICT;`)}}
	for _, m := range builtIn(c) {
		fsys[m.File] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	migs, err := migrations.Load(fsys)
	c.Assert(err, qt.IsNil)
	s, err := sqlite.Open(bounded(t), f.options(migs))
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(s.Close(), qt.IsNil) }()
	var buf bytes.Buffer
	_, err = s.Export(bounded(t), &buf)
	c.Assert(err, qt.ErrorMatches, "the table attachments is neither exported nor declared derived")
	c.Assert(buf.Len(), qt.Equals, 0, qt.Commentf("nothing is written"))
}

// failingWriter accepts n bytes, then fails.
type failingWriter struct{ n int }

var errFull = errors.New("no space left on device")

func (w *failingWriter) Write(p []byte) (int, error) {
	if len(p) > w.n {
		k := w.n
		w.n = 0
		return k, errFull
	}
	w.n -= len(p)
	return len(p), nil
}

// TestExportReportsAFailedWrite: a writer that fails, at the start or in
// the middle of the document, fails the export with its error.
func TestExportReportsAFailedWrite(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	for _, n := range []int{0, 5000} {
		_, err := s.Export(bounded(t), &failingWriter{n: n})
		c.Assert(err, qt.ErrorIs, errFull, qt.Commentf("after %d bytes", n))
		c.Assert(err, qt.ErrorMatches, "write the export: .*")
	}
}

// TestExportFile: an export file has the export, mode 0600, and replaces
// nothing; a failure leaves no file.
func TestExportFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	dir := c.TempDir()
	dst := filepath.Join(dir, "export.json")
	m, err := s.ExportFile(bounded(t), dst)
	c.Assert(err, qt.IsNil)
	data, err := os.ReadFile(filepath.Clean(dst))
	c.Assert(err, qt.IsNil)
	var doc exportDoc
	c.Assert(json.Unmarshal(data, &doc), qt.IsNil)
	c.Assert(doc.Manifest, qt.DeepEquals, m)
	fi, err := os.Stat(dst)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, os.FileMode(0o600))

	_, err = s.ExportFile(bounded(t), dst)
	c.Assert(err, qt.ErrorIs, os.ErrExist)
	again, err := os.ReadFile(filepath.Clean(dst))
	c.Assert(err, qt.IsNil)
	c.Assert(string(again), qt.Equals, string(data), qt.Commentf("the file is not replaced"))
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 1, qt.Commentf("no temporary file is left"))

	_, err = s.ExportFile(bounded(t), filepath.Join(dir, "missing", "export.json"))
	c.Assert(err, qt.ErrorMatches, "create the export file: .*")
}
