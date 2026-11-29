package main_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

// TestSearchLatency: over 10,000 tasks with long details, a client of the
// running core gets the answer to tasks.search within 200 ms at the 95th
// percentile (issue #74). Each query runs five times and counts with its
// fastest run, so another process that holds the CPU for a moment does not
// fail the test; the slowest runs are logged. The test does not run in
// parallel with the other tests of the package, and the race detector,
// which slows the store about tenfold, skips it.
func TestSearchLatency(t *testing.T) {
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
	best := make([]time.Duration, len(queries))
	var all []time.Duration
	for round := range 5 {
		for i, q := range queries {
			var out ipc.SearchTasksResult
			at := clock.Real{}.Now()
			c.Assert(cl.Call(c.Context(), ipc.MethodTasksSearch, ipc.SearchTasksParams{WorkspaceID: ws, Query: q}, &out), qt.IsNil)
			took := clock.Real{}.Now().Sub(at)
			all = append(all, took)
			if round == 0 || took < best[i] {
				best[i] = took
			}
			if q != "nothing" {
				c.Assert(out.Tasks, qt.Not(qt.HasLen), 0, qt.Commentf("%q found nothing", q))
			}
		}
	}
	slices.Sort(best)
	slices.Sort(all)
	p95 := best[len(best)*95/100]
	c.Logf("fastest runs: p50 %v, p95 %v; all runs: p50 %v, p95 %v, max %v", best[len(best)/2], p95,
		all[len(all)/2], all[len(all)*95/100], all[len(all)-1])
	c.Assert(p95 < 200*time.Millisecond, qt.IsTrue, qt.Commentf("p95 %v", p95))
}
