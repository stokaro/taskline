package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"
)

// TestFTS5FoldsCaseAndDiacritics records how the driver's FTS5 tokenizer
// treats Czech and Russian text (ADR 0002). No product table uses FTS5 yet.
// Unicode61 folds case in both scripts, but remove_diacritics only covers
// Latin letters: Czech diacritics fold away, while Russian "ё" stays apart
// from "е" (and "й" from "и"). Search that should find "насчёт" when the
// person types "насчет" needs its own normalization.
func TestFTS5FoldsCaseAndDiacritics(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	db, err := sql.Open("sqlite", filepath.Join(c.TempDir(), "fts.sqlite"))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	db.SetMaxOpenConns(1)

	options := column[string](c, db, `PRAGMA compile_options`)
	c.Assert(slices.Contains(options, "ENABLE_FTS5"), qt.IsTrue, qt.Commentf("%v", options))

	_, err = db.ExecContext(bounded(t),
		`CREATE VIRTUAL TABLE docs USING fts5(body, tokenize = 'unicode61 remove_diacritics 2')`)
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(bounded(t), `CREATE VIRTUAL TABLE terms USING fts5vocab(docs, 'row')`)
	c.Assert(err, qt.IsNil)
	bodies := []string{
		"Zavolat Dvořákovi ohledně účtenky",        // 1
		"Příliš žluťoučký kůň úpěl ďábelské písně", // 2
		"Позвонить Ёлкину насчёт счёта",            // 3
		"Мой отчёт",  // 4
		"Мои отчеты", // 5
		"Novák",      // 6
	}
	for _, b := range bodies {
		_, err := db.ExecContext(bounded(t), `INSERT INTO docs (body) VALUES (?)`, b)
		c.Assert(err, qt.IsNil)
	}

	tests := []struct {
		query string
		want  []int
	}{
		{"dvorakovi", []int{1}},
		{"DVOŘÁKOVI", []int{1}},
		{"uctenky", []int{1}},
		{"ohledne", []int{1}},
		{"dvo*", []int{1}},
		{"kun", []int{2}},
		{"dabelske", []int{2}},
		{"zlutoucky", []int{2}},
		{"позвонить", []int{3}},
		{"ПОЗВОНИТЬ", []int{3}},
		{"ёлкину", []int{3}},
		{"ЁЛКИНУ", []int{3}},
		{"елкину", nil},
		{"насчёт", []int{3}},
		{"насчет", nil},
		{"счета", nil},
		{"отчёт", []int{4}},
		{"отчет", nil},
		{"отчеты", []int{5}},
		{"мой", []int{4}},
		{"МОЙ", []int{4}},
		{"мои", []int{5}},
		{"novak", []int{6}},
		{"dvorak", nil},
	}
	for _, tc := range tests {
		got := column[int](c, db, `SELECT rowid FROM docs WHERE docs MATCH ? ORDER BY rowid`, tc.query)
		c.Assert(got, qt.DeepEquals, tc.want, qt.Commentf("query %q", tc.query))
	}

	// The vocabulary is what the tokenizer stored, in byte order: Czech
	// words lose their diacritics, Russian words keep "ё" and "й".
	c.Assert(column[string](c, db, `SELECT term FROM terms ORDER BY term`), qt.DeepEquals, []string{
		"dabelske", "dvorakovi", "kun", "novak", "ohledne", "pisne", "prilis", "uctenky", "upel", "zavolat", "zlutoucky",
		"мои", "мой", "насчёт", "отчеты", "отчёт", "позвонить", "счёта", "ёлкину",
	})
}
