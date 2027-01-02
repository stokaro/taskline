package sqlite

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-extras/errx"
)

// ExportFormat names the format of an export, and ExportVersion its
// version; a reader refuses a version it does not know.
const (
	ExportFormat  = "taskline-export"
	ExportVersion = 1
)

// exportRule says how a table goes into an export: the columns it leaves
// out, if any.
type exportRule struct{ omit []string }

// exportRules classifies every table of the schema. A table is exported,
// with the columns its rule omits left out, or declared derived in
// [derivedTables]: something the store can build again from the exported
// tables. A table that is neither fails the export, so a migration that
// adds a table must decide which it is.
//
// No plain secret is ever stored; the hash of an MCP client's token and
// the hash of a channel's open pairing code are left out as well, and the
// restore generation is a fact of the open store, not of its data, so the
// export header carries it instead. A channel's token and reference key
// are in the secret store alone, so its tables hold nothing to leave out
// beyond that hash. A credential
// eligibility names the credential and where it may be used, never the
// key, so the routing records go out whole. A credential control holds
// the reference of its key in the secret store, never the key, so it and
// its health go out whole too; a store restored on another machine
// finds no key under the reference until the user replaces it. The
// budgets, runs and reservations of model use go out whole as well: they
// hold counts and IDs, never a prompt or a key.
// Collected evidence, the versions seen, the positions and the proposals
// go out whole too: an export is the owner's copy of the store, and a
// restore that lost them would read every source again and propose again
// what was dismissed. The schedules and their runs go out whole as well;
// a run left running in a restored store is fenced when the core starts.
func exportRules() map[string]exportRule {
	return map[string]exportRule{
		"audit_records":                      {},
		"capture_proposals":                  {},
		"change_records":                     {},
		"assistance_preferences":             {},
		"attention_preferences":              {},
		"context_digests":                    {},
		"digest_admissions":                  {},
		"channel_deliveries":                 {},
		"channel_organizations":              {},
		"channel_refusals":                   {},
		"channel_states":                     {omit: []string{"pairing_code_hash"}},
		"channels":                           {},
		"client_kinds":                       {},
		"command_receipts":                   {},
		"contact_methods":                    {},
		"contacts":                           {},
		"context_item_evidence":              {},
		"context_item_versions":              {},
		"context_items":                      {},
		"context_changes":                    {},
		"context_feedback":                   {},
		"context_change_reads":               {},
		"credential_budgets":                 {},
		"credential_controls":                {},
		"credential_eligibilities":           {},
		"credential_endpoints":               {},
		"credential_health":                  {},
		"credential_models":                  {},
		"current_contexts":                   {},
		"deleted_ids":                        {},
		"effect_outbox":                      {},
		"field_overrides":                    {},
		"flow_heads":                         {},
		"flow_versions":                      {},
		"flow_active_scopes":                 {},
		"flow_evaluations":                   {},
		"groups":                             {},
		"inference_reservations":             {},
		"inference_runs":                     {},
		"mcp_clients":                        {omit: []string{"token_hash"}},
		"organizations":                      {},
		"principals":                         {},
		"provenance_edges":                   {},
		"task_identity_decisions":            {},
		"proposal_candidates":                {},
		"proposal_identity_decisions":        {},
		"reminder_occurrences":               {},
		"reminders":                          {},
		"review_conditions":                  {},
		"review_source_checks":               {},
		"schema_migrations":                  {},
		"source_access_profile_capabilities": {},
		"source_access_profiles":             {},
		"source_connection_resources":        {},
		"source_connections":                 {},
		"source_evidence":                    {},
		"source_evidence_revisions":          {},
		"source_evidence_versions":           {},
		"source_interpretations":             {},
		"source_origins":                     {},
		"source_progress":                    {},
		"source_runs":                        {},
		"source_schedules":                   {},
		"store_metadata":                     {omit: []string{"restore_generation"}},
		"task_contacts":                      {},
		"task_links":                         {},
		"tasks":                              {},
		"workspace_members":                  {},
		"workspaces":                         {},
	}
}

// derivedTables returns the tables an export leaves out because the store
// derives them from the others: the search index of migration 0016 and
// the tables FTS5 keeps it in, which a rebuild makes again from tasks, and
// model selections that are scoped to the active store generation.
func derivedTables() []string {
	return []string{
		"analysis_cache", "collection_guides", "task_search", "task_search_config", "task_search_data",
		"task_search_docsize", "task_search_idx",
	}
}

// Manifest sums up an export: the store it came from, the change
// sequence of each workspace and, for each exported table, its rows and a
// SHA-256 digest of its columns and rows as the export wrote them. Two
// exports of the same data have the same tables, so a restore can be
// checked against the store it was made from by its manifest.
type Manifest struct {
	StoreID       string                 `json:"store_id"`
	SchemaVersion int                    `json:"schema_version"`
	ChangeSeqs    map[string]int64       `json:"change_seq"`
	Tables        map[string]TableDigest `json:"tables"`
}

// TableDigest is the sum of one exported table.
type TableDigest struct {
	Rows   int    `json:"rows"`
	SHA256 string `json:"sha256"`
}

// exportHeader opens an export.
type exportHeader struct {
	Format            string `json:"format"`
	FormatVersion     int    `json:"format_version"`
	StoreID           string `json:"store_id"`
	SchemaVersion     int    `json:"schema_version"`
	RestoreGeneration int64  `json:"restore_generation"`
	ExportedAt        string `json:"exported_at"`
}

// Export writes every exported table of the store to w as one JSON
// document, read in one snapshot, and returns its manifest, which the
// document ends with. The document holds a header, then each table in
// name order with its column names and its rows in primary key order,
// each row an array of values (docs/migrations-and-sync.md §5). It refuses
// a store with a table the classification does not know.
func (s *Store) Export(ctx context.Context, w io.Writer) (Manifest, error) {
	ctx, stop, err := s.bind(ctx)
	if err != nil {
		return Manifest{}, errx.Wrap("begin the export", err)
	}
	defer stop()
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Manifest{}, errx.Wrap("begin the export", err)
	}
	var m Manifest
	err = finish(tx, func() error {
		m, err = s.export(ctx, tx, w)
		return err
	}())
	return m, err
}

func (s *Store) export(ctx context.Context, tx *sql.Tx, w io.Writer) (Manifest, error) {
	tables, err := queryAll(ctx, tx, "list the tables", scanString,
		`SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return Manifest{}, err
	}
	rules := exportRules()
	for _, table := range tables {
		_, ok := rules[table]
		if !ok && !slices.Contains(derivedTables(), table) {
			return Manifest{}, errors.New("the table " + table + " is neither exported nor declared derived")
		}
	}
	m := Manifest{StoreID: s.info.StoreID, SchemaVersion: s.info.SchemaVersion, Tables: map[string]TableDigest{}}
	h := exportHeader{
		Format: ExportFormat, FormatVersion: ExportVersion, StoreID: s.info.StoreID, SchemaVersion: s.info.SchemaVersion,
		ExportedAt: formatTime(s.clock.Now()),
	}
	err = tx.QueryRowContext(ctx, `SELECT restore_generation FROM store_metadata WHERE singleton = 1`).Scan(&h.RestoreGeneration)
	if err != nil {
		return Manifest{}, errx.Wrap("read the store identity", err)
	}
	if m.ChangeSeqs, err = workspaceSeqs(ctx, tx); err != nil {
		return Manifest{}, err
	}
	out := &exportWriter{w: bufio.NewWriter(w)}
	out.raw(`{"header":`)
	out.value(h)
	out.raw(",\n\"tables\":[")
	first := true
	for _, table := range tables {
		rule, ok := rules[table]
		if !ok {
			continue
		}
		if !first {
			out.raw(",")
		}
		first = false
		d, err := exportTable(ctx, tx, out, table, rule)
		if err != nil {
			return Manifest{}, err
		}
		m.Tables[table] = d
	}
	out.raw("],\n\"manifest\":")
	out.value(m)
	out.raw("}\n")
	if out.err == nil {
		out.err = out.w.Flush()
	}
	if out.err != nil {
		return Manifest{}, errx.Wrap("write the export", out.err)
	}
	return m, nil
}

// exportTable writes one table, with its digest over what it wrote of the
// columns and the rows.
func exportTable(ctx context.Context, tx *sql.Tx, out *exportWriter, table string, rule exportRule) (d TableDigest, err error) {
	what := "export the table " + table
	cols, err := queryAll(ctx, tx, what, scanString, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return TableDigest{}, err
	}
	// A rule that names a column the table lacks no longer leaves out what
	// it was written for, so it fails the export.
	for _, c := range rule.omit {
		if !slices.Contains(cols, c) {
			return TableDigest{}, errors.New(what + ": it has no column " + c + " to leave out")
		}
	}
	cols = slices.DeleteFunc(cols, func(c string) bool { return slices.Contains(rule.omit, c) })
	order, err := queryAll(ctx, tx, what, scanString, `SELECT name FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk`, table)
	if err != nil {
		return TableDigest{}, err
	}
	// A table without a primary key is ordered by all of its columns.
	if len(order) == 0 {
		order = cols
	}
	// #nosec G202 -- the table and column names come from sqlite_schema, not from input, and are quoted
	rows, err := tx.QueryContext(ctx,
		`SELECT `+quoted(cols, ", ")+` FROM `+quote(table)+` ORDER BY `+quoted(order, " NULLS FIRST, ")+" NULLS FIRST")
	if err != nil {
		return TableDigest{}, errx.Wrap(what, err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	sum := sha256.New()
	out.raw("\n{\"name\":")
	out.value(table)
	out.raw(",\"columns\":")
	out.digested(sum, cols)
	out.raw(",\"rows\":[")
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return TableDigest{}, errx.Wrap(what, err)
		}
		if d.Rows > 0 {
			out.raw(",")
		}
		out.raw("\n")
		out.digested(sum, values)
		d.Rows++
	}
	if err := rows.Err(); err != nil {
		return TableDigest{}, errx.Wrap(what, err)
	}
	out.raw("]}")
	d.SHA256 = hex.EncodeToString(sum.Sum(nil))
	return d, nil
}

// quote quotes an identifier for SQL.
func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func quoted(names []string, sep string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = quote(n)
	}
	return strings.Join(q, sep)
}

// exportWriter writes an export and keeps the first error, so the writes
// read in order and the error is checked once.
type exportWriter struct {
	w   *bufio.Writer
	err error
}

func (e *exportWriter) raw(s string) {
	if e.err == nil {
		_, e.err = e.w.WriteString(s)
	}
}

// value writes v as JSON.
func (e *exportWriter) value(v any) {
	if e.err == nil {
		e.err = json.MarshalWrite(e.w, v, json.Deterministic(true))
	}
}

// digested writes v as JSON and adds what it wrote, and a line end, to
// sum.
func (e *exportWriter) digested(sum hash.Hash, v any) {
	if e.err != nil {
		return
	}
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		e.err = err
		return
	}
	sum.Write(data)
	sum.Write([]byte{'\n'})
	_, e.err = e.w.Write(data)
}

// ExportFile writes an export ([Store.Export]) to a temporary file next to
// dst, syncs it and then links it to dst, as [Store.Backup] does: dst is
// never replaced, and it is either absent or complete. The file has mode
// 0600 and the directory of dst must exist.
func (s *Store) ExportFile(ctx context.Context, dst string) (Manifest, error) {
	dst = filepath.Clean(dst)
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".export-*.json")
	if err != nil {
		return Manifest{}, errx.Wrap("create the export file", err)
	}
	m, err := s.Export(ctx, tmp)
	err = errors.Join(err, errx.Wrap("write the export", errors.Join(tmp.Sync(), tmp.Close())))
	if err == nil {
		err = errx.Wrap("publish the export", publish(tmp.Name(), dst, os.Link))
	}
	err = errors.Join(err, errx.Wrap("remove the temporary export file", os.Remove(tmp.Name())))
	if err == nil {
		err = syncPath(dir)
	}
	if err != nil {
		return Manifest{}, err
	}
	return m, nil
}
