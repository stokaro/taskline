package main_test

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// latencyWords is the vocabulary of the latency test: English, Czech and
// Russian stems with numbered endings, so the index holds thousands of
// distinct words, as a store of real notes does.
func latencyWords() []string {
	stems := []string{
		"invoice", "meeting", "report", "budget", "travel", "contract", "faktura", "schůzka", "smlouva",
		"cesta", "rozpočet", "счёт", "встреча", "отчёт", "договор", "поездка", "бюджет", "review", "deploy", "release",
	}
	var out []string
	for i := range 150 {
		for _, s := range stems {
			out = append(out, s+strconv.Itoa(i))
		}
	}
	return out
}

// latencyText returns n words of the vocabulary picked by a fixed sequence
// from seed, so every run indexes the same text.
func latencyText(words []string, seed, n int) string {
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(words[(seed*7919+i*104729+i*i*31)%len(words)])
	}
	return b.String()
}

// plantTasks stores n tasks with a 600-word details text each while no
// core runs, and returns the workspace.
func plantTasks(c *qt.C, dataDir string, n int) string {
	c.Helper()
	c.Assert(os.MkdirAll(dataDir, 0o700), qt.IsNil)
	// Indexing the tasks takes longer than the bound of one test step.
	ctx, cancel := context.WithTimeout(c.Context(), 5*time.Minute)
	defer cancel()
	s, err := sqlite.Open(ctx, sqlite.Options{
		Path: filepath.Join(dataDir, core.StoreFile), BuildID: "latency-seed", Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.IsNil)
	start := clock.Real{}.Now()
	c.Assert(s.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		return insertLatencyTasks(ctx, tx, s.Info(), start, n)
	}), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	c.Logf("indexed %d tasks in %v", n, clock.Real{}.Now().Sub(start))
	return s.Info().Workspace.String()
}

// insertLatencyTasks inserts n tasks of the latency vocabulary, created by
// the store's owner at the given time.
func insertLatencyTasks(ctx context.Context, tx application.Tx, info sqlite.Info, at time.Time, n int) error {
	words := latencyWords()
	for i := range n {
		u, err := ids.Random().NewUUID()
		if err != nil {
			return err
		}
		id, err := domain.TaskIDFrom(u)
		if err != nil {
			return err
		}
		task, err := domain.CreateTask(domain.NewTask{
			ID: id, WorkspaceID: info.Workspace, Title: latencyText(words, i, 6), Excerpt: latencyText(words, i+1, 20),
			Details: latencyText(words, i+2, 600), At: at, By: info.Owner,
		})
		if err != nil {
			return err
		}
		if err := tx.InsertTask(ctx, task); err != nil {
			return err
		}
	}
	return nil
}

// latency turns on TestSearchLatency and TestContextLatency. The
// native-check job runs them in a step of its own, with nothing else on
// the runner:
//
//	go test -count=1 -p 1 -run '^Test(Search|Context)Latency$' -v ./cmd/taskline -args -latency
//
// Measured inside go test ./..., beside the other packages' tests, they
// would measure the runner instead of the core.
var latency = flag.Bool("latency", false,
	"measure tasks.search, context.get and context.recent over 10,000 tasks (TestSearchLatency, TestContextLatency)")

// latencyBudget is the 95th percentile within which the measured reads
// answer.
const latencyBudget = 200 * time.Millisecond

// p95 sorts the measured runs of what, logs their nearest-rank
// percentiles and returns the 95th.
func p95(c *qt.C, what string, warmup int, took []time.Duration) time.Duration {
	c.Helper()
	slices.Sort(took)
	// rank returns the nearest-rank percentile p of the runs.
	rank := func(p int) time.Duration { return took[(len(took)*p+99)/100-1] }
	c.Logf("%s: %d runs after %d warm-up round(s): p50 %v, p90 %v, p95 %v, p99 %v, max %v", what, len(took), warmup,
		rank(50), rank(90), rank(95), rank(99), took[len(took)-1])
	return rank(95)
}

// TestSearchLatency: over 10,000 tasks with long details, a client of the
// running core gets the answer to tasks.search within 200 ms at the 95th
// percentile (issue #74). One round of every query warms the core's page
// cache and connection first and is not counted; the next five rounds
// are, every run of them, and the percentiles are nearest-rank ones. The
// race detector, which slows the store about tenfold, skips it.
func TestSearchLatency(t *testing.T) {
	if !*latency {
		t.Skip("measured only with -latency, in a step of its own")
	}
	if testlimit.Scale > 1 {
		t.Skip("the race detector slows the store about tenfold; the latency is measured without it")
	}
	c := qt.New(t)
	w := newWorld(c)
	ws := plantTasks(c, w.data, 10_000)
	w.core()
	cl := w.connectCore()

	queries := []string{
		"invoice7", "встреча12", "schuzka3", "отчет99", "faktura1", "budget149 travel3", "i", "in", "inv",
		"invoice", "в", "вс", "встр", "s", "sm", "re", "report5 r", "contract", "договор4 поездка", "nothing",
	}
	const warmup, rounds = 1, 5
	var took []time.Duration
	for round := range warmup + rounds {
		for _, q := range queries {
			var out ipc.SearchTasksResult
			at := clock.Real{}.Now()
			c.Assert(cl.Call(c.Context(), ipc.MethodTasksSearch, ipc.SearchTasksParams{WorkspaceID: ws, Query: q}, &out), qt.IsNil)
			if round >= warmup {
				took = append(took, clock.Real{}.Now().Sub(at))
			}
			if q != "nothing" {
				c.Assert(out.Tasks, qt.Not(qt.HasLen), 0, qt.Commentf("%q found nothing", q))
			}
		}
	}
	got := p95(c, "tasks.search", warmup, took)
	c.Assert(got < latencyBudget, qt.IsTrue, qt.Commentf("p95 %v", got))
}

// history is what plantHistory stored: the workspace, six of the tasks,
// the root groups, and the targets of the resumes.
type history struct {
	ws                    string
	tasks, groups, resume []domain.ContextTarget
}

// plantHistory stores, while no core runs, n tasks spread over four root
// groups, a subgroup of each and Inbox, and an audit history of the
// owner, one commit per command: edits of the tasks, and every so often a
// resume of one of 40 tasks and groups, 400 resumes among the commands.
func plantHistory(c *qt.C, dataDir string, n, commands, resumes int) history {
	c.Helper()
	c.Assert(os.MkdirAll(dataDir, 0o700), qt.IsNil)
	ctx, cancel := context.WithTimeout(c.Context(), 5*time.Minute)
	defer cancel()
	s, err := sqlite.Open(ctx, sqlite.Options{
		Path: filepath.Join(dataDir, core.StoreFile), BuildID: "latency-seed", Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.IsNil)
	start := clock.Real{}.Now()
	var h history
	c.Assert(s.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		var err error
		h, err = insertHistory(ctx, tx, s.Info(), start, n, commands, resumes)
		return err
	}), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	c.Logf("stored %d tasks, %d commands and %d resumes in %v", n, commands, resumes, clock.Real{}.Now().Sub(start))
	return h
}

// newID returns a fresh ID of the kind from makes.
func newID[T any](from func(uuid.UUID) (T, error)) (T, error) {
	u, err := ids.Random().NewUUID()
	if err != nil {
		var zero T
		return zero, err
	}
	return from(u)
}

// insertHistory inserts the groups, the tasks and the audit history of
// plantHistory.
func insertHistory(
	ctx context.Context, tx application.Tx, info sqlite.Info, at time.Time, n, commands, resumes int,
) (history, error) {
	h := history{ws: info.Workspace.String()}
	var places []domain.Group
	for i, name := range []string{"Work", "Home", "Clients", "Paperwork"} {
		root, err := latencyGroup(ctx, tx, info, at, domain.Group{}, name, domain.SortKey(string(rune('V'+i))))
		if err != nil {
			return history{}, err
		}
		subgroup, err := latencyGroup(ctx, tx, info, at, root, name+" archive", "V")
		if err != nil {
			return history{}, err
		}
		places = append(places, root, subgroup)
		h.groups = append(h.groups, domain.GroupContext(root.ID()))
	}
	all, err := latencyPlacedTasks(ctx, tx, info, at, n, places)
	if err != nil {
		return history{}, err
	}
	for i := range 6 {
		h.tasks = append(h.tasks, domain.TaskContext(all[i*n/6]))
	}
	for i := range 40 {
		if i%4 == 0 {
			h.resume = append(h.resume, domain.GroupContext(places[i/4%len(places)].ID()))
		} else {
			h.resume = append(h.resume, domain.TaskContext(all[(i*7919)%n]))
		}
	}
	for i := range commands + resumes {
		command, entry := application.CommandUpdateTask, application.AuditEntry{
			Kind: application.KindTask, ID: all[(i*104729)%n].String(), Before: 1, After: 2,
			Fields: []string{"title"},
		}
		if i%((commands+resumes)/resumes) == 0 {
			target := h.resume[(i*31)%len(h.resume)]
			command, entry = application.CommandResumeContext, application.AuditEntry{
				Kind: target.Kind(), ID: target.ID(), Before: 1, After: 1,
			}
		}
		if err := latencyAudit(ctx, tx, info, at.Add(time.Duration(i)*time.Millisecond), command, entry); err != nil {
			return history{}, err
		}
	}
	return h, nil
}

// latencyPlacedTasks inserts n tasks of the latency vocabulary with
// shorter details than TestSearchLatency's, one in nine in Inbox and the
// others in the groups and subgroups of places, each subgroup after its
// root group, and returns their IDs.
func latencyPlacedTasks(
	ctx context.Context, tx application.Tx, info sqlite.Info, at time.Time, n int, places []domain.Group,
) ([]domain.TaskID, error) {
	words := latencyWords()
	all := make([]domain.TaskID, 0, n)
	for i := range n {
		id, err := newID(domain.TaskIDFrom)
		if err != nil {
			return nil, err
		}
		in := domain.NewTask{
			ID: id, WorkspaceID: info.Workspace, Title: latencyText(words, i, 6), Excerpt: latencyText(words, i+1, 20),
			Details: latencyText(words, i+2, 100), At: at, By: info.Owner,
		}
		if p := i % (len(places) + 1); p < len(places) {
			in.Group = places[p]
			if p%2 == 1 {
				in.Parent = places[p-1]
			}
		}
		task, err := domain.CreateTask(in)
		if err != nil {
			return nil, err
		}
		if err := tx.InsertTask(ctx, task); err != nil {
			return nil, err
		}
		all = append(all, id)
	}
	return all, nil
}

// latencyGroup inserts a group under parent, or a root group when parent
// is zero.
func latencyGroup(
	ctx context.Context, tx application.Tx, info sqlite.Info, at time.Time, parent domain.Group, name string, key domain.SortKey,
) (domain.Group, error) {
	id, err := newID(domain.GroupIDFrom)
	if err != nil {
		return domain.Group{}, err
	}
	g, err := domain.CreateGroup(domain.NewGroup{
		ID: id, WorkspaceID: info.Workspace, Parent: parent, Name: name, SortKey: key, At: at, By: info.Owner,
	})
	if err != nil {
		return domain.Group{}, err
	}
	return g, tx.InsertGroup(ctx, g)
}

// latencyAudit records an applied command of the owner through the CLI in
// a commit of its own.
func latencyAudit(
	ctx context.Context, tx application.Tx, info sqlite.Info, at time.Time, command string, entry application.AuditEntry,
) error {
	seq, err := tx.BumpCommitSeq(ctx, info.Workspace)
	if err != nil {
		return err
	}
	id, err := newID(domain.AuditIDFrom)
	if err != nil {
		return err
	}
	key, err := newID(domain.IdempotencyKeyFrom)
	if err != nil {
		return err
	}
	return tx.InsertAudit(ctx, application.AuditRecord{
		ID: id, Workspace: info.Workspace, CommitSeq: seq, CommandType: command, Outcome: application.OutcomeApplied,
		Actor: info.Owner, ClientKind: application.ClientLocal, ClientName: "taskline-cli", Key: key,
		Affected: []application.AuditEntry{entry}, CreatedAt: at,
	})
}

// TestContextLatency: over 10,000 tasks and an audit history of 40,000
// commands with 400 resumes among them, a client of the running core gets
// a context card within 200 ms at the 95th percentile, and the recent
// contexts too (issue #52). The card is the one Open Quickly shows after a
// switch: that of the current context, of a task, of a root group, which
// covers its subgroup and their tasks. Three warm-up rounds are not
// counted, and the next 30 rounds are, as the interaction budgets of
// docs/ux.md §8 ask; the percentiles are nearest-rank ones. The race
// detector skips it, as it does TestSearchLatency.
func TestContextLatency(t *testing.T) {
	if !*latency {
		t.Skip("measured only with -latency, in a step of its own")
	}
	if testlimit.Scale > 1 {
		t.Skip("the race detector slows the store about tenfold; the latency is measured without it")
	}
	c := qt.New(t)
	w := newWorld(c)
	h := plantHistory(c, w.data, 10_000, 40_000, 400)
	w.core()
	cl := w.connectCore()
	current := h.tasks[0]
	c.Assert(cl.Call(c.Context(), ipc.MethodContextResume, ipc.ResumeContextParams{
		WorkspaceID: h.ws, IdempotencyKey: "dddddddd-0000-4000-8000-000000000052", TaskID: current.ID(),
	}, new(ipc.MutationResult)), qt.IsNil)

	gets := []ipc.GetContextParams{{WorkspaceID: h.ws}}
	for _, t := range h.tasks[1:] {
		gets = append(gets, ipc.GetContextParams{WorkspaceID: h.ws, TaskID: t.ID()})
	}
	for _, g := range h.groups {
		gets = append(gets, ipc.GetContextParams{WorkspaceID: h.ws, GroupID: g.ID()})
	}
	const warmup, rounds = 3, 30
	var cards, recents []time.Duration
	for round := range warmup + rounds {
		for _, p := range gets {
			var out ipc.GetContextResult
			at := clock.Real{}.Now()
			c.Assert(cl.Call(c.Context(), ipc.MethodContextGet, p, &out), qt.IsNil)
			if round >= warmup {
				cards = append(cards, clock.Real{}.Now().Sub(at))
			}
			c.Assert(out.Card, qt.IsNotNil)
			c.Assert(out.Card.Recent, qt.Not(qt.HasLen), 0, qt.Commentf("%+v has no recent activity", p))
		}
		var out ipc.RecentContextsResult
		at := clock.Real{}.Now()
		c.Assert(cl.Call(c.Context(), ipc.MethodContextRecent, ipc.RecentContextsParams{WorkspaceID: h.ws}, &out), qt.IsNil)
		if round >= warmup {
			recents = append(recents, clock.Real{}.Now().Sub(at))
		}
		c.Assert(out.Contexts, qt.HasLen, application.MaxRecentContexts)
		c.Assert([]any{out.Contexts[0].ID, out.Contexts[0].Current}, qt.DeepEquals, []any{current.ID(), true})
	}
	card := p95(c, "context.get", warmup, cards)
	recent := p95(c, "context.recent", warmup, recents)
	c.Assert(card < latencyBudget, qt.IsTrue, qt.Commentf("context.get p95 %v", card))
	c.Assert(recent < latencyBudget, qt.IsTrue, qt.Commentf("context.recent p95 %v", recent))
}
