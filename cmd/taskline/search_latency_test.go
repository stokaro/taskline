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

// latency turns on TestSearchLatency. The native-check job runs it in a
// step of its own, with nothing else on the runner:
//
//	go test -count=1 -p 1 -run '^TestSearchLatency$' -v ./cmd/taskline -args -latency
//
// Measured inside go test ./..., beside the other packages' tests, it would
// measure the runner instead of the search.
var latency = flag.Bool("latency", false, "measure tasks.search over 10,000 tasks (TestSearchLatency)")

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
	slices.Sort(took)
	// rank returns the nearest-rank percentile p of the runs.
	rank := func(p int) time.Duration { return took[(len(took)*p+99)/100-1] }
	c.Logf("%d runs after %d warm-up round(s): p50 %v, p90 %v, p95 %v, p99 %v, max %v", len(took), warmup,
		rank(50), rank(90), rank(95), rank(99), took[len(took)-1])
	c.Assert(rank(95) < 200*time.Millisecond, qt.IsTrue, qt.Commentf("p95 %v", rank(95)))
}
