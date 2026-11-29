package core_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// plantDeleted stores, while no core runs, a task deleted at the given
// time, and returns the workspace and the task's ID.
func plantDeleted(c *qt.C, p config.Paths, at time.Time) (ws, id string) {
	c.Helper()
	c.Assert(os.MkdirAll(p.DataDir, 0o700), qt.IsNil)
	s, err := sqlite.Open(c.Context(), sqlite.Options{
		Path: filepath.Join(p.DataDir, core.StoreFile), BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.IsNil)
	u, err := ids.Random().NewUUID()
	c.Assert(err, qt.IsNil)
	taskID, err := domain.TaskIDFrom(u)
	c.Assert(err, qt.IsNil)
	task, err := domain.CreateTask(domain.NewTask{ID: taskID, WorkspaceID: s.Info().Workspace, Title: "Deleted", At: at, By: s.Info().Owner})
	c.Assert(err, qt.IsNil)
	task, _, err = task.Apply(domain.Transition{Action: domain.ActionDelete}, at, s.Info().Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(s.Update(c.Context(), func(ctx context.Context, tx application.Tx) error { return tx.InsertTask(ctx, task) }), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	return s.Info().Workspace.String(), taskID.String()
}

// serveOpts runs a core with opts, filled in with the test's paths, build
// and IDs, until the test ends, and returns its socket.
func serveOpts(c *qt.C, p config.Paths, opts core.Options) string {
	c.Helper()
	ctx, cancel := context.WithCancel(c.Context())
	ready, done := make(chan string, 1), make(chan error, 1)
	opts.Paths, opts.BuildID, opts.Version, opts.IDs = p, buildID, testVersion, ids.Random()
	opts.Ready = func(socket string) { ready <- socket }
	go func() { done <- core.ServeLocal(ctx, opts) }()
	c.Cleanup(func() {
		cancel()
		c.Check(<-done, qt.IsNil)
	})
	return awaitReady(c, ready, done)
}

// getTask reads the task and returns the code of the error, if any.
func getTask(c *qt.C, socket, ws, id string) ipc.Code {
	c.Helper()
	var task ipc.Task
	return code(dial(c, socket).Call(c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: id}, &task))
}

// TestStartPurgesDeletedTasks: a core that starts purges, before it
// serves, the tasks deleted longer ago than its retention window, and logs
// how many it purged; a task deleted within the window stays.
func TestStartPurgesDeletedTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	ws, old := plantDeleted(c, p, clock.Real{}.Now().Add(-2*time.Hour))
	_, recent := plantDeleted(c, p, clock.Real{}.Now().Add(-30*time.Minute))
	log := &syncBuffer{}
	socket := serveOpts(c, p, core.Options{Clock: clock.Real{}, Retention: time.Hour, Logger: slog.New(slog.NewJSONHandler(log, nil))})
	c.Assert(getTask(c, socket, ws, old), qt.Equals, ipc.CodeNotFound)
	c.Assert(getTask(c, socket, ws, recent), qt.Equals, ipc.Code(""))
	c.Assert(log.String(), qt.Matches,
		`(?s).*"msg":"purged deleted tasks whose retention window passed","request_id":"[0-9a-f]{12}-0","purged":1}.*`)
}

// TestDefaultRetentionKeepsThirtyDays: without Options.Retention, a task
// deleted 29 days ago stays and one deleted 31 days ago is purged.
func TestDefaultRetentionKeepsThirtyDays(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	day := 24 * time.Hour
	ws, old := plantDeleted(c, p, clock.Real{}.Now().Add(-31*day))
	_, recent := plantDeleted(c, p, clock.Real{}.Now().Add(-29*day))
	socket := serveOpts(c, p, core.Options{Clock: clock.Real{}})
	c.Assert(getTask(c, socket, ws, old), qt.Equals, ipc.CodeNotFound)
	c.Assert(getTask(c, socket, ws, recent), qt.Equals, ipc.Code(""))
}

// purgeClock is the real clock moved on by an offset that the test sets.
// Its timers of an hour, the purge interval, fire when the test sends on
// the channel that armed hands over as each one starts.
type purgeClock struct {
	offset atomic.Int64
	armed  chan chan time.Time
}

func (k *purgeClock) Now() time.Time { return clock.Real{}.Now().Add(time.Duration(k.offset.Load())) }

func (k *purgeClock) NewTimer(d time.Duration) clock.Timer {
	if d != time.Hour {
		return clock.Real{}.NewTimer(d)
	}
	t := manualTimer(make(chan time.Time, 1))
	k.armed <- t
	return t
}

type manualTimer chan time.Time

func (t manualTimer) C() <-chan time.Time { return t }

func (manualTimer) Stop() bool { return true }

// awaitArmed waits for the next purge timer.
func awaitArmed(c *qt.C, k *purgeClock) chan time.Time {
	c.Helper()
	timer := clock.Real{}.NewTimer(10 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case fire := <-k.armed:
		return fire
	case <-timer.C():
		c.Fatalf("the core did not wait for the next purge")
		return nil
	}
}

// TestServingCorePurgesEveryHour: a serving core purges again each hour,
// so a task whose window passes while it serves goes at the next pass.
func TestServingCorePurgesEveryHour(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	ws, id := plantDeleted(c, p, clock.Real{}.Now().Add(-time.Hour+time.Minute))
	k := &purgeClock{armed: make(chan chan time.Time, 8)}
	socket := serveOpts(c, p, core.Options{Clock: k, Retention: time.Hour})
	fire := awaitArmed(c, k)
	c.Assert(getTask(c, socket, ws, id), qt.Equals, ipc.Code(""), qt.Commentf("the window has not passed at start"))
	k.offset.Store(int64(2 * time.Minute))
	fire <- k.Now()
	awaitArmed(c, k)
	c.Assert(getTask(c, socket, ws, id), qt.Equals, ipc.CodeNotFound)
}

// TestHourlyPassBacksUpDaily: the hourly pass makes the daily backup in
// the backups directory, restores it in isolation and records it, and
// logs it under a request ID of its own; the next pass within the day
// makes none, and a pass a day later makes the next one.
func TestHourlyPassBacksUpDaily(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	plantDeleted(c, p, clock.Real{}.Now())
	k := &purgeClock{armed: make(chan chan time.Time, 8)}
	log := &syncBuffer{}
	serveOpts(c, p, core.Options{Clock: k, Logger: slog.New(slog.NewJSONHandler(log, nil))})
	dir := filepath.Join(p.DataDir, core.BackupsDir)
	fire := awaitArmed(c, k)
	_, err := os.Stat(dir)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist, qt.Commentf("no backup at start"))

	fire <- k.Now()
	fire = awaitArmed(c, k)
	first, err := sqlite.ReadVerifiedRestore(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Manifest.Tables["tasks"].Rows, qt.Equals, 1)
	c.Assert(log.String(), qt.Matches,
		`(?s).*"msg":"made the daily backup, which a restore check passed","request_id":"[0-9a-f]{12}-0\.1","backup":".*`+
			first.Backup+`","pruned":0}.*`)

	fire <- k.Now()
	fire = awaitArmed(c, k)
	again, err := sqlite.ReadVerifiedRestore(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(again, qt.DeepEquals, first)

	k.offset.Store(int64(25 * time.Hour))
	fire <- k.Now()
	awaitArmed(c, k)
	next, err := sqlite.ReadVerifiedRestore(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(next.Backup, qt.Not(qt.Equals), first.Backup)
	_, err = os.Stat(filepath.Join(dir, first.Backup))
	c.Assert(err, qt.IsNil, qt.Commentf("a backup is kept for seven days"))
}
