package postgres

import (
	"crypto/sha256"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/lib/pq"
)

func TestNoImplicitDatabaseOrInsecureTCP(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	cfg := Config{Host: "db.example.test", Database: "owner", Port: 5432, User: "service", RootCA: "/private/ca.pem", Password: "synthetic"}
	for _, edit := range []func(*Config){
		func(x *Config) { x.Host = "" }, func(x *Config) { x.Port = 0 }, func(x *Config) { x.Database = "" }, func(x *Config) { x.User = "" },
		func(x *Config) { x.Host = "host1,host2" }, func(x *Config) { x.Host = "@local" }, func(x *Config) { x.Password = "" },
		func(x *Config) { x.RootCA = "ca.pem" }, func(x *Config) { x.User += "\x00" },
	} {
		bad := cfg
		edit(&bad)
		_, err := bad.Pool(Writer)
		c.Assert(err, qt.ErrorIs, errConfig)
	}
	db, err := cfg.Pool(Writer)
	c.Assert(err, qt.IsNil)
	c.Assert(db.Stats().MaxOpenConnections, qt.Equals, 1)
	c.Assert(db.Close(), qt.IsNil)
	cfg.Host = t.TempDir()
	cfg.RootCA, cfg.Password = "", ""
	db, err = cfg.Pool(Reader)
	c.Assert(err, qt.IsNil)
	c.Assert(db.Stats().MaxOpenConnections, qt.Equals, 8)
	c.Assert(db.PingContext(t.Context()), qt.ErrorIs, errConnect)
	c.Assert(db.Close(), qt.IsNil)
}

func TestDialectKeepsParametersSeparate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct{ in, out string }{
		{"SELECT 1", "SELECT 1"},
		{"VALUES (?, '?', ?, 'it''s ?')", "VALUES ($1, '?', $2, 'it''s ?')"},
		{"WHERE task_id IS ?3 AND name=?1 AND before=?3", "WHERE task_id IS NOT DISTINCT FROM $3 AND name=$1 AND before=$3"},
		{"SELECT json_extract(payload,'$.revision')", "SELECT ((payload::json->>'revision')::bigint)"},
		{"SELECT json_extract(a.affected, '$[0].kind')", "SELECT (a.affected::json->0->>'kind')"},
		{"SELECT ifnull(last, ?)", "SELECT coalesce(last, $1)"},
		{"SELECT max(generation) FROM x WHERE id=?", "SELECT max(generation) FROM x WHERE id=$1"},
		{"SELECT max(v.recorded_at, ?4)", "SELECT greatest(v.recorded_at, $4)"},
		{"SELECT value FROM json_each(d.considered)", "SELECT value FROM taskline.integer_list(d.considered)"},
	} {
		c.Assert(dialect(tc.in), qt.Equals, tc.out)
	}
	args := []driver.NamedValue{{Value: true}, {Value: false}, {Value: nil}, {Value: "?"}}
	integers(args)
	c.Assert(args, qt.DeepEquals, []driver.NamedValue{{Value: int64(1)}, {Value: int64(0)}, {Value: nil}, {Value: "?"}})
	query, bound := Search([]string{"'quoted'", "ёлк"}, "workspace")
	c.Assert(strings.Contains(query, "quoted"), qt.IsFalse)
	c.Assert(bound, qt.DeepEquals, []any{"'quoted'", "ёлк", "workspace"})
	c.Assert(strings.Count(query, "?"), qt.Equals, len(bound))
	// All complete words require an end boundary. Only the last term can
	// match a prefix (including when there is a single search term).
	c.Assert(query, qt.Contains, `VALUES (' ' || taskline.search_words(?) || ' '),(' ' || taskline.search_words(?) || '')`)
	single, args1 := Search([]string{"ёлк"}, "workspace")
	c.Assert(single, qt.Contains, `VALUES (' ' || taskline.search_words(?) || '')`)
	c.Assert(args1, qt.DeepEquals, []any{"ёлк", "workspace"})
}

func TestPrivateDigestsAndConstraintTypes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	seen := map[string]bool{}
	for _, v := range []any{nil, "", "AQ==", []byte{1}, []byte{}, "0", int64(0)} {
		h := sha256.New()
		c.Assert(hashRow(h, []any{v}), qt.IsNil)
		key := string(h.Sum(nil))
		c.Assert(seen[key], qt.IsFalse)
		seen[key] = true
	}
	c.Assert(UniqueViolation(errors.Join(errors.New("outer"), &pq.Error{Code: "23505"})), qt.IsTrue)
	c.Assert(UniqueViolation(&pq.Error{Code: "23514"}), qt.IsFalse)
	c.Assert(Purged(&pq.Error{Code: "TL001"}), qt.IsTrue)
	c.Assert(Purged(&pq.Error{Code: "23514"}), qt.IsFalse)
	c.Assert(Purged(nil), qt.IsFalse)
	c.Assert(len(checksum()), qt.Equals, 64)
}
