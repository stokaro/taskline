package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// searchEnv is a store with the organizations Acme and Beta, the group
// Work of Acme with its subgroup Desk, which inherits Acme, and the group
// Home of no organization.
type searchEnv struct {
	*provenanceEnv
	desk, home domain.GroupID
}

func newSearchEnv(c *qt.C) *searchEnv {
	c.Helper()
	e := &searchEnv{provenanceEnv: newProvenanceEnv(c)}
	e.desk, e.home = e.f.groupID(), e.f.groupID()
	for _, g := range []application.CreateGroup{
		{Workspace: e.ws, Key: e.f.key(), ID: e.desk, Name: "Desk", Parent: e.work},
		{Workspace: e.ws, Key: e.f.key(), ID: e.home, Name: "Home"},
	} {
		_, err := e.svc.CreateGroup(bounded(c), e.owner, g)
		c.Assert(err, qt.IsNil)
	}
	return e
}

// add creates a task in Inbox with the title, excerpt and details, as cmd
// adds them to its other fields, and returns it.
func (e *searchEnv) add(c *qt.C, title, excerpt, details string, cmd application.CreateTask) domain.Task {
	c.Helper()
	cmd.Workspace, cmd.Key, cmd.ID = e.ws, e.f.key(), e.f.taskID()
	cmd.Title, cmd.Excerpt, cmd.Details = title, excerpt, details
	res, err := e.svc.CreateTask(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	return res.Task()
}

// found runs the search and returns each hit as its title and the field
// that matched.
func (e *searchEnv) found(c *qt.C, q application.SearchTasks) []string {
	c.Helper()
	q.Workspace = e.ws
	hits, err := e.svc.SearchTasks(bounded(c), e.owner, q)
	c.Assert(err, qt.IsNil, qt.Commentf("query %q", q.Query))
	out := []string{}
	for i := range hits {
		out = append(out, hits[i].Entity.Task.Record().Title+"/"+string(hits[i].Field))
	}
	return out
}

// checkIndex runs the FTS5 integrity check that compares the index with
// the tasks it was made from.
func checkIndex(c *qt.C, f *fixture) {
	c.Helper()
	_, err := f.raw().ExecContext(bounded(c), `INSERT INTO task_search (task_search, rank) VALUES ('integrity-check', 1)`)
	c.Assert(err, qt.IsNil, qt.Commentf("the search index differs from the tasks"))
}

// TestSearchFoldsCaseAndDiacritics: search ignores case and diacritics in
// Czech, Russian and English text, maps Russian ё to е in the text and in
// the query, takes the last word as a prefix and only the last, and needs
// every word.
func TestSearchFoldsCaseAndDiacritics(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSearchEnv(c)
	none := application.CreateTask{}
	e.add(c, "Zavolat Dvořákovi", "", "Příliš žluťoučký kůň úpěl ďábelské písně", none)
	e.add(c, "Позвонить Ёлкину", "насчёт счёта за ЁЖИКОВ", "", none)
	e.add(c, "Pay the March invoice", "", "", none)
	e.add(c, "Renew passports", "invoice copy for the embassy", "", none)
	e.add(c, "Die Straße fegen", "", "", none)

	tests := []struct {
		query string
		want  []string
	}{
		{"dvorakovi", []string{"Zavolat Dvořákovi/title"}},
		{"DVOŘÁKOVI", []string{"Zavolat Dvořákovi/title"}},
		{"kun", []string{"Zavolat Dvořákovi/details"}},
		{"zlutoucky dabelske", []string{"Zavolat Dvořákovi/details"}},
		{"насчет", []string{"Позвонить Ёлкину/excerpt"}},
		{"НАСЧЁТ", []string{"Позвонить Ёлкину/excerpt"}},
		{"елкину", []string{"Позвонить Ёлкину/title"}},
		{"ёлк", []string{"Позвонить Ёлкину/title"}},
		{"ежиков", []string{"Позвонить Ёлкину/excerpt"}},
		{"позвонить елкину", []string{"Позвонить Ёлкину/title"}},
		// е with a combining diaeresis folds to е as well.
		{"насчёт", []string{"Позвонить Ёлкину/excerpt"}},
		{"INVOICE", []string{"Pay the March invoice/title", "Renew passports/excerpt"}},
		{"inv", []string{"Pay the March invoice/title", "Renew passports/excerpt"}},
		{"march inv", []string{"Pay the March invoice/title"}},
		// Only the last word is a prefix.
		{"mar invoice", []string{}},
		{"invoice embassy", []string{"Renew passports/excerpt"}},
		{"invoice tax", []string{}},
		{"дворак", []string{}},
		// ß is a letter of its own: it is not folded to ss.
		{"STRAẞE", []string{"Die Straße fegen/title"}},
		{"strasse", []string{}},
	}
	for _, tc := range tests {
		c.Run(tc.query, func(c *qt.C) {
			c.Assert(e.found(c, application.SearchTasks{Query: tc.query}), qt.DeepEquals, tc.want)
		})
	}
}

// TestSearchReadsOperatorsAsText: FTS5 syntax in a query is plain text. No
// query fails, and one without a letter or a digit finds nothing.
func TestSearchReadsOperatorsAsText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSearchEnv(c)
	e.add(c, "Pay the invoice", "", "", application.CreateTask{})
	e.add(c, "Pay or wait", "", "", application.CreateTask{})
	found := []string{"Pay the invoice/title"}
	tests := []struct {
		query string
		want  []string
	}{
		{`invoice OR passport`, []string{}},
		{`pay OR`, []string{"Pay or wait/title"}},
		{`pay NOT invoice`, []string{}},
		{`title:invoice`, []string{}},
		// A column filter is the word "title", which the task lacks.
		{`{title}: invoice`, []string{}},
		{`-invoice`, found},
		{`^invoice`, found},
		{`invoice*`, found},
		{`"invoice"`, found},
		{`"pay the" invoice`, found},
		{`in"voice`, []string{}},
		{`NEAR(pay invoice)`, []string{}},
		{`pay+invoice`, []string{}},
		{`"`, []string{}},
		{`""`, []string{}},
		{`* ( ) : ^ -`, []string{}},
		{`'`, []string{}},
	}
	for _, tc := range tests {
		c.Run(tc.query, func(c *qt.C) {
			c.Assert(e.found(c, application.SearchTasks{Query: tc.query}), qt.DeepEquals, tc.want)
		})
	}
}

// TestSearchRanksByField: a word in the title ranks above one in the
// excerpt, which ranks above one in the details, whatever the order the
// tasks were created in; equal matches keep creation order.
func TestSearchRanksByField(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSearchEnv(c)
	none := application.CreateTask{}
	e.add(c, "Details first", "", "call the notary", none)
	e.add(c, "Excerpt second", "notary appointment", "", none)
	e.add(c, "Notary third", "", "", none)
	e.add(c, "Notary fourth", "", "", none)
	e.add(c, "Excerpt and details", "notary", "notary", none)
	c.Assert(e.found(c, application.SearchTasks{Query: "notary"}), qt.DeepEquals, []string{
		"Notary third/title", "Notary fourth/title", "Excerpt and details/excerpt", "Excerpt second/excerpt",
		"Details first/details",
	})
	c.Assert(e.found(c, application.SearchTasks{Query: "notary", Limit: 2}), qt.DeepEquals,
		[]string{"Notary third/title", "Notary fourth/title"})
}

// TestSearchFilters: deleted tasks are never found and archived ones only
// on request; statuses, a group with or without its subgroups and an
// effective organization narrow the hits.
func TestSearchFilters(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSearchEnv(c)
	inbox := e.add(c, "Report inbox", "", "", application.CreateTask{})
	e.add(c, "Report work", "", "", application.CreateTask{Group: e.work})
	e.add(c, "Report desk", "", "", application.CreateTask{Group: e.desk})
	e.add(c, "Report home", "", "", application.CreateTask{Group: e.home})
	e.add(c, "Report beta at work", "", "", application.CreateTask{
		Group: e.work, Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta},
	})
	e.add(c, "Report acme at home", "", "", application.CreateTask{
		Group: e.home, Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme},
	})
	e.add(c, "Report personal at work", "", "", application.CreateTask{
		Group: e.work, Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit},
	})
	archived := e.add(c, "Report archived", "", "", application.CreateTask{})
	deleted := e.add(c, "Report deleted", "", "", application.CreateTask{})
	e.transition(c, archived.ID(), archived.Revision(), domain.ActionArchive)
	e.transition(c, deleted.ID(), deleted.Revision(), domain.ActionDelete)
	_, err := e.svc.CompleteTask(bounded(c), e.owner, application.CompleteTask{
		Workspace: e.ws, Key: e.f.key(), ID: inbox.ID(), ExpectedRevision: inbox.Revision(),
	})
	c.Assert(err, qt.IsNil)

	// The titles differ in length, which changes their rank, so the hits
	// are compared in name order.
	titles := func(q application.SearchTasks) []string {
		q.Query = "report"
		var out []string
		for _, h := range e.found(c, q) {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(h, "Report "), "/title"))
		}
		slices.Sort(out)
		return out
	}
	everyActive := []string{"acme at home", "beta at work", "desk", "home", "personal at work", "work"}
	c.Assert(titles(application.SearchTasks{}), qt.DeepEquals, slices.Sorted(slices.Values(append(everyActive, "inbox"))))
	c.Assert(titles(application.SearchTasks{Archived: true}), qt.DeepEquals,
		slices.Sorted(slices.Values(append(everyActive, "inbox", "archived"))))
	c.Assert(titles(application.SearchTasks{Statuses: []domain.Status{domain.StatusOpen, domain.StatusWaiting}}), qt.DeepEquals,
		everyActive)
	c.Assert(titles(application.SearchTasks{Statuses: []domain.Status{domain.StatusCompleted}}), qt.DeepEquals, []string{"inbox"})
	c.Assert(titles(application.SearchTasks{Group: e.work}), qt.DeepEquals, []string{"beta at work", "personal at work", "work"})
	c.Assert(titles(application.SearchTasks{Group: e.work, Subgroups: true}), qt.DeepEquals,
		[]string{"beta at work", "desk", "personal at work", "work"})
	c.Assert(titles(application.SearchTasks{Organization: e.acme}), qt.DeepEquals, []string{"acme at home", "desk", "work"})
	c.Assert(titles(application.SearchTasks{Organization: e.beta}), qt.DeepEquals, []string{"beta at work"})
	c.Assert(titles(application.SearchTasks{Organization: e.acme, Group: e.home}), qt.DeepEquals, []string{"acme at home"})

	hits, err := e.svc.SearchTasks(bounded(c), e.owner, application.SearchTasks{Workspace: e.ws, Query: "desk"})
	c.Assert(err, qt.IsNil)
	c.Assert(hits, qt.HasLen, 1)
	c.Assert(hits[0].Entity.Organization, qt.Equals, e.acme, qt.Commentf("a hit carries its effective organization"))
}

// TestSearchFollowsTheTasks: the index changes in the transaction that
// changes a task's text, a change of anything else leaves it alone, and
// the purge removes a task from it; the index matches the tasks after
// each step.
func TestSearchFollowsTheTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSearchEnv(c)
	task := e.add(c, "Book the venue", "for the spring party", "deposit by Friday", application.CreateTask{})
	checkIndex(c, e.f)
	find := func(query string) []string { return e.found(c, application.SearchTasks{Query: query, Archived: true}) }

	res, err := e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Title: domain.Set("Book the hall"), Details: domain.Clear[string]()},
	})
	c.Assert(err, qt.IsNil)
	task = res.Task()
	checkIndex(c, e.f)
	c.Assert(find("venue"), qt.DeepEquals, []string{})
	c.Assert(find("deposit"), qt.DeepEquals, []string{})
	c.Assert(find("hall"), qt.DeepEquals, []string{"Book the hall/title"})
	c.Assert(find("spring"), qt.DeepEquals, []string{"Book the hall/excerpt"})

	// A change of the excerpt alone, then of the details alone, each
	// replaces the task's row in the index.
	res, err = e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Excerpt: domain.Set("for the summer party")},
	})
	c.Assert(err, qt.IsNil)
	task = res.Task()
	checkIndex(c, e.f)
	c.Assert(find("spring"), qt.DeepEquals, []string{})
	c.Assert(find("summer"), qt.DeepEquals, []string{"Book the hall/excerpt"})
	res, err = e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Details: domain.Set("deposit by Monday")},
	})
	c.Assert(err, qt.IsNil)
	task = res.Task()
	checkIndex(c, e.f)
	c.Assert(find("monday"), qt.DeepEquals, []string{"Book the hall/details"})
	c.Assert(find("summer"), qt.DeepEquals, []string{"Book the hall/excerpt"})

	task = e.transition(c, task.ID(), task.Revision(), domain.ActionArchive)
	checkIndex(c, e.f)
	c.Assert(find("hall"), qt.DeepEquals, []string{"Book the hall/title"})

	e.transition(c, task.ID(), task.Revision(), domain.ActionDelete)
	e.f.clock.advance(window + time.Minute)
	r, err := e.svc.PurgeDeleted(bounded(c), e.owner.Principal, window)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Tasks, qt.Equals, 1)
	checkIndex(c, e.f)
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM task_search WHERE task_search MATCH 'hall'`), qt.DeepEquals, []int{0})
}

// TestSearchMigrationIndexesExistingTasks: the migration that adds the
// index indexes the tasks a store already has.
func TestSearchMigrationIndexesExistingTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	all := builtIn(c)
	before := slicesIndex(c, all, "_task_search.sql")
	f.base = all[:before]
	s := f.open()
	ws, owner := s.Info().Workspace.String(), s.Info().Owner.String()
	c.Assert(s.Close(), qt.IsNil)
	// The task is written with the columns of the schema before the index.
	_, err := f.raw().ExecContext(bounded(c), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency, created_at,
		created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind, sort_key, organization_assignment)
		VALUES (?, ?, 1, 'Water the насчёт plants', 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', 'V', 'inherited')`,
		ws, f.taskID().String(), "2026-11-26T08:00:00.000000Z", owner, "2026-11-26T08:00:00.000000Z", owner)
	c.Assert(err, qt.IsNil)

	f.base = nil
	upgraded := f.open()
	checkIndex(c, f)
	hits, err := f.service(upgraded).SearchTasks(bounded(c), application.Actor{Principal: upgraded.Info().Owner, LocalClient: "taskline-cli"},
		application.SearchTasks{Workspace: upgraded.Info().Workspace, Query: "насчет"})
	c.Assert(err, qt.IsNil)
	c.Assert(hits, qt.HasLen, 1)
	c.Assert(hits[0].Entity.Task.Record().Title, qt.Equals, "Water the насчёт plants")
}

// slicesIndex returns the index of the migration whose file name ends with
// suffix.
func slicesIndex(c *qt.C, migs []migrations.Migration, suffix string) int {
	c.Helper()
	for i, m := range migs {
		if strings.HasSuffix(m.File, suffix) {
			return i
		}
	}
	c.Fatalf("no migration ends with %s", suffix)
	return -1
}

// TestRestoreRebuildsTheSearchIndex: a backup whose index does not match
// its tasks, which the integrity check does not notice, is restored with
// the index made again, the restore says so, and a restored store finds
// its tasks.
func TestRestoreRebuildsTheSearchIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	commitTask(c, f, s, "Renew the lease")
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	c.Assert(s.Close(), qt.IsNil)
	broken := &fixture{c: c, path: backup}
	broken.exec(`INSERT INTO task_search (task_search) VALUES ('delete-all')`)
	c.Assert(column[string](c, broken.raw(), `PRAGMA integrity_check`), qt.DeepEquals, []string{"ok"})

	r, err := sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Info.SearchRebuilt, qt.Matches, differentIdx)
	checkIndex(c, f)
	restored := f.open()
	hits, err := f.service(restored).SearchTasks(bounded(c), application.Actor{Principal: restored.Info().Owner, LocalClient: "taskline-cli"},
		application.SearchTasks{Workspace: restored.Info().Workspace, Query: "lease"})
	c.Assert(err, qt.IsNil)
	c.Assert(hits, qt.HasLen, 1)
}

// TestSearchStopsWithItsContext: a search whose context has ended fails
// with the context's error.
func TestSearchStopsWithItsContext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSearchEnv(c)
	ctx, cancel := context.WithCancel(bounded(c))
	cancel()
	_, err := e.svc.SearchTasks(ctx, e.owner, application.SearchTasks{Workspace: e.ws, Query: "anything"})
	c.Assert(err, qt.ErrorIs, context.Canceled)
}

func TestSearchInsideWriteTransaction(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	db := f.open()
	task := f.newTask(db, "Подготовить договор")
	query := application.SearchFilter{Words: []string{"дого"}}
	abort := errors.New("cancel after preview")
	err := db.Update(bounded(c), func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertTask(ctx, task); err != nil {
			return err
		}
		hits, err := tx.SearchTasks(ctx, db.Info().Workspace, query, 5)
		c.Assert(err, qt.IsNil)
		c.Assert(hits, qt.HasLen, 1)
		c.Assert(hits[0].Task.ID(), qt.Equals, task.ID())
		return abort
	})
	c.Assert(err, qt.ErrorIs, abort)
	err = db.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		hits, searchErr := tx.SearchTasks(ctx, db.Info().Workspace, query, 5)
		c.Assert(searchErr, qt.IsNil)
		c.Assert(hits, qt.HasLen, 0)
		return nil
	})
	c.Assert(err, qt.IsNil)
}
