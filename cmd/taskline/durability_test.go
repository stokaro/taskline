package main_test

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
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
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ledger records what the writers sent and what the core acknowledged.
type ledger struct {
	mu       sync.Mutex
	attempts map[string]string // task ID -> title
	acked    map[string]string
}

func (l *ledger) attempt(id, title string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[id] = title
}

func (l *ledger) ack(id, title string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.acked[id] = title
}

// write creates tasks until the connection breaks and calls acked after
// each acknowledgment. Each task has a client-chosen ID, so even an
// unacknowledged attempt is identifiable.
func write(ctx context.Context, socket, name string, l *ledger, acked func()) int {
	cl, err := local.Dial(ctx, socket, ipc.ClientInfo{Name: name}, clock.Real{})
	if err != nil {
		return 0
	}
	ws := cl.Hello().Workspaces[0].ID
	n := 0
	for ; ; n++ {
		id, key := uuid.New().String(), uuid.New().String()
		title := name + " task " + strconv.Itoa(n)
		l.attempt(id, title)
		var res ipc.MutationResult
		err := cl.Call(ctx, ipc.MethodTasksCreate, ipc.CreateTaskParams{
			WorkspaceID: ws, IdempotencyKey: key, ID: id, Title: title,
		}, &res)
		if err != nil {
			return n
		}
		l.ack(id, title)
		acked()
	}
}

// TestKilledCoreLosesNoAcknowledgedTask kills the core with SIGKILL while
// several clients commit tasks, restarts it on the same data, and repeats.
// Afterwards the store passes integrity_check and foreign_key_check, holds
// every acknowledged task, and holds nothing that was not attempted.
func TestKilledCoreLosesNoAcknowledgedTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	l := &ledger{attempts: map[string]string{}, acked: map[string]string{}}

	const rounds, writers = 10, 4
	for round := range rounds {
		p := w.core()
		var wg sync.WaitGroup
		counts := make([]int, writers)
		var once sync.Once
		flowing := make(chan struct{})
		for i := range writers {
			wg.Go(func() {
				counts[i] = write(t.Context(), p.socket, "r"+strconv.Itoa(round)+"w"+strconv.Itoa(i), l, func() { once.Do(func() { close(flowing) }) })
			})
		}
		// Kill once commits are flowing, at a moment that varies from
		// round to round.
		timer := clock.Real{}.NewTimer(startTimeout)
		select {
		case <-flowing:
			timer.Stop()
		case <-p.p.Done():
			c.Fatalf("round %d: the core exited: %v\n%s", round, p.p.Wait(), p.log())
		case <-timer.C():
			c.Fatalf("round %d: no commit was acknowledged within %v", round, startTimeout)
		}
		c.Assert(clock.Sleep(t.Context(), clock.Real{}, time.Duration(5+13*round)*time.Millisecond), qt.IsNil)
		c.Assert(p.p.Kill(), qt.IsNil)
		c.Assert(p.wait(), qt.ErrorMatches, "process ended by signal killed")
		wg.Wait()
		total := 0
		for _, n := range counts {
			total += n
		}
		c.Assert(total > 0, qt.IsTrue, qt.Commentf("round %d acknowledged nothing", round))
	}

	store, err := sqlite.Open(t.Context(), sqlite.Options{
		Path: filepath.Join(w.data, core.StoreFile), BuildID: "sha256:verifier", Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.IsNil, qt.Commentf("opening runs integrity_check and foreign_key_check"))
	c.Cleanup(func() { c.Check(store.Close(), qt.IsNil) })
	c.Assert(store.Check(t.Context()), qt.IsNil)

	svc := application.New(application.Config{Store: store, Clock: clock.Real{}, IDs: ids.Random(), Lineage: store.Info().AuthorityLineage})
	actor := application.Actor{Principal: store.Info().Owner}
	stored := map[string]domain.Task{}
	q := application.ListTasks{Workspace: store.Info().Workspace, Limit: application.MaxPageSize}
	listed := 0
	for {
		page, err := svc.ListTasks(t.Context(), actor, q)
		c.Assert(err, qt.IsNil, qt.Commentf("every stored row must restore as a valid task"))
		// The store holds at most the attempted tasks, so a cursor that does
		// not advance fails here instead of paging forever.
		listed += len(page.Tasks)
		c.Assert(listed <= len(l.attempts), qt.IsTrue, qt.Commentf("%d listed, %d attempted", listed, len(l.attempts)))
		for _, task := range page.Tasks {
			stored[task.Task.ID().String()] = task.Task
		}
		if !page.More {
			break
		}
		q.After = q.CursorAfter(page.Tasks[len(page.Tasks)-1].Task)
	}

	c.Assert(len(l.acked) > 0, qt.IsTrue)
	for id, title := range l.acked {
		task, ok := stored[id]
		c.Assert(ok, qt.IsTrue, qt.Commentf("acknowledged task %s (%s) is missing", id, title))
		c.Assert(task.Record().Title, qt.Equals, title)
	}
	for id, task := range stored {
		title, ok := l.attempts[id]
		c.Assert(ok, qt.IsTrue, qt.Commentf("task %s was never attempted", id))
		r := task.Record()
		c.Assert([]any{r.Title, r.Revision, r.Status}, qt.DeepEquals, []any{title, domain.Revision(1), domain.StatusOpen},
			qt.Commentf("task %s is not the task that was sent", id))
	}
	t.Logf("%d rounds: %d attempted, %d acknowledged, %d stored", rounds, len(l.attempts), len(l.acked), len(stored))
}
