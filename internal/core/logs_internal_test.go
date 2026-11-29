package core

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// jsonLog returns a logger that writes JSON records without times to the
// returned buffer.
func jsonLog() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewJSONHandler(&b, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}})), &b
}

// TestLogOpenedReportsARebuiltSearchIndex is a white-box test: the store
// rebuilds its search index on open only when its file is damaged, and
// only database/sql can damage it, which the core's tests may not import
// (internal/archtest). So the test hands logOpened what Open reports.
func TestLogOpenedReportsARebuiltSearchIndex(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		info sqlite.Info
		want []string
	}{
		{name: "nothing to report", info: sqlite.Info{SchemaVersion: 11}},
		{
			name: "migrated", info: sqlite.Info{SchemaVersion: 11, Backup: "/data/backups/pre-migration.sqlite"},
			want: []string{`{"level":"INFO","msg":"migrated the store","backup":"/data/backups/pre-migration.sqlite","schema":11}`},
		},
		{
			name: "migrated and rebuilt",
			info: sqlite.Info{SchemaVersion: 11, Backup: "/data/backups/pre-migration.sqlite", SearchRebuilt: "the index did not match the tasks"},
			want: []string{
				`{"level":"INFO","msg":"migrated the store","backup":"/data/backups/pre-migration.sqlite","schema":11}`,
				`{"level":"WARN","msg":"rebuilt the search index from the tasks","cause":"the index did not match the tasks"}`,
			},
		},
		{
			name: "rebuilt",
			info: sqlite.Info{SchemaVersion: 11, SearchRebuilt: `the integrity check found: fts5: corruption in table "task_search"`},
			want: []string{
				`{"level":"WARN","msg":"rebuilt the search index from the tasks",` +
					`"cause":"the integrity check found: fts5: corruption in table \"task_search\""}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			log, out := jsonLog()
			logOpened(t.Context(), log, tc.info)
			c.Assert(records(out), qt.DeepEquals, tc.want)
		})
	}
}

// TestLogDailyBackupReportsARebuiltSearchIndex is a white-box test for the
// reason TestLogOpenedReportsARebuiltSearchIndex gives: a backup rebuilds
// the index of its copy only when the store's file is damaged.
func TestLogDailyBackupReportsARebuiltSearchIndex(t *testing.T) {
	t.Parallel()
	made := `{"level":"INFO","msg":"made the daily backup, which a restore check passed","request_id":"b-0.1",` +
		`"backup":"/data/backups/daily.sqlite","pruned":1}`
	for _, tc := range []struct {
		name string
		r    sqlite.DailyBackup
		want []string
	}{
		{name: "not due"},
		{name: "made", r: sqlite.DailyBackup{Path: "/data/backups/daily.sqlite", Pruned: []string{"old.sqlite"}}, want: []string{made}},
		{
			name: "rebuilt",
			r: sqlite.DailyBackup{
				Path: "/data/backups/daily.sqlite", Pruned: []string{"old.sqlite"}, SearchRebuilt: "the integrity check found: x",
			},
			want: []string{made, `{"level":"WARN","msg":"rebuilt the search index of the daily backup; ` +
				`the store rebuilds its own when the core starts again","request_id":"b-0.1",` +
				`"backup":"/data/backups/daily.sqlite","cause":"the integrity check found: x"}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			log, out := jsonLog()
			logDailyBackup(application.WithRequestID(t.Context(), "b-0.1"), log, tc.r)
			c.Assert(records(out), qt.DeepEquals, tc.want)
		})
	}
}

// records splits the log into its records, or returns nil for none.
func records(out *bytes.Buffer) []string {
	if out.Len() == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
}
