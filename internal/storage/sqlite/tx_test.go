package sqlite_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/testlimit"
)

func TestTaskRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	in, err := domain.CreateTask(domain.NewTask{
		ID: f.taskID(), WorkspaceID: s.Info().Workspace, Title: "Ж Dvořák 🙂", Excerpt: "Line\nbreak", Details: "\ttab",
		Urgency: domain.UrgencyUrgent, At: time.Date(2026, 11, 26, 9, 0, 0, 123456789, time.UTC), By: s.Info().Owner,
	})
	c.Assert(err, qt.IsNil)
	f.insert(s, in)

	var out domain.Task
	err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
		out, err = tx.Task(ctx, in.WorkspaceID(), in.ID())
		return err
	})
	c.Assert(err, qt.IsNil)
	c.Assert(out, qt.Equals, in, qt.Commentf("every field survives storage, times at microsecond precision"))

	var excerpt, created string
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT excerpt, created_at FROM tasks`).Scan(&excerpt, &created), qt.IsNil)
	c.Assert(created, qt.Equals, "2026-11-26T09:00:00.123456Z")
	c.Assert(excerpt, qt.Equals, "Line\nbreak")
}

func TestEmptyOptionalTextIsStoredAsNull(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	f.insert(s, f.newTask(s, "Bare"))
	var nulls int
	c.Assert(f.raw().QueryRowContext(bounded(t),
		`SELECT count(*) FROM tasks WHERE excerpt IS NULL AND details IS NULL AND completed_at IS NULL AND canceled_at IS NULL`).
		Scan(&nulls), qt.IsNil)
	c.Assert(nulls, qt.Equals, 1)
}

func TestTaskNotFound(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	task := f.newTask(s, "Elsewhere")
	f.insert(s, task)
	other, err := domain.WorkspaceIDFrom(f.taskID().UUID())
	c.Assert(err, qt.IsNil)
	err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
		_, err = tx.Task(ctx, other, task.ID())
		return err
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a task is found only in its own workspace"))
	err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
		_, err = tx.Task(ctx, task.WorkspaceID(), f.taskID())
		return err
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestInsertDuplicate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	task := f.newTask(s, "Once")
	f.insert(s, task)
	err := s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error { return tx.InsertTask(ctx, task) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)
}

func TestUpdateTaskComparesTheRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	task := f.newTask(s, "Contended")
	f.insert(s, task)
	done, changed, err := task.Complete(f.clock.Now(), s.Info().Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)

	update := func(expected domain.Revision) error {
		return s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
			return tx.UpdateTask(ctx, done, expected)
		})
	}
	c.Assert(update(2), qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(update(1), qt.IsNil)
	c.Assert(update(1), qt.ErrorIs, application.ErrRevisionConflict, qt.Commentf("the stored revision moved on"))

	var status, completed string
	var revision int
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT status, revision, completed_at FROM tasks`).
		Scan(&status, &revision, &completed), qt.IsNil)
	c.Assert([]string{status, strconv.Itoa(revision)}, qt.DeepEquals, []string{"completed", "2"})
	c.Assert(completed, qt.Not(qt.Equals), "")
}

func TestUpdateRollsBackOnError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	boom := errors.New("abort")
	err := s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertTask(ctx, f.newTask(s, "Rolled back")); err != nil {
			return err
		}
		if _, err := tx.BumpCommitSeq(ctx, s.Info().Workspace); err != nil {
			return err
		}
		return boom
	})
	c.Assert(err, qt.Equals, boom, qt.Commentf("the error of fn is returned unchanged"))

	var tasks, seq int
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM tasks`).Scan(&tasks), qt.IsNil)
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT change_seq FROM workspaces`).Scan(&seq), qt.IsNil)
	c.Assert([]int{tasks, seq}, qt.DeepEquals, []int{0, 0})
}

// TestAFailedCommitIsAnError ends the context after fn wrote and before
// the commit, so the commit cannot happen: Update reports it, and nothing
// fn wrote is stored.
func TestAFailedCommitIsAnError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	ctx, cancel := context.WithCancel(bounded(t))
	err := s.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertTask(ctx, f.newTask(s, "Never committed")); err != nil {
			return err
		}
		cancel()
		return nil
	})
	c.Assert(err, qt.ErrorMatches, "commit: .*")

	var tasks int
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM tasks`).Scan(&tasks), qt.IsNil)
	c.Assert(tasks, qt.Equals, 0)
}

// TestCloseRollsBackAnUpdateThatDoesNotEnd closes the store while an
// update has written and its function never returns, as one stuck in a
// loop would; the function does not look at its context. The close
// cancels the transaction, which rolls it back: a store opened next can
// write and finds nothing of the update, which fails once its function
// returns.
func TestCloseRollsBackAnUpdateThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	entered, release := make(chan context.Context, 1), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.Update(t.Context(), func(ctx context.Context, tx application.Tx) error {
			if err := tx.InsertTask(ctx, f.newTask(s, "Never committed")); err != nil {
				return err
			}
			entered <- ctx
			<-release
			return nil
		})
	}()
	var ctx context.Context
	select {
	case ctx = <-entered:
	case err := <-done:
		c.Fatalf("the update ended early: %v", err)
	case <-bounded(t).Done():
		c.Fatal("the update did not begin")
	}
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(ctx.Err(), qt.IsNotNil, qt.Commentf("closing the store cancels the update"))

	next := f.open()
	f.insert(next, f.newTask(next, "Written next"))
	c.Assert(column[string](c, f.raw(), `SELECT title FROM tasks`), qt.DeepEquals, []string{"Written next"})

	close(release)
	select {
	case err := <-done:
		c.Assert(err, qt.ErrorMatches, "commit: .*")
	case <-bounded(t).Done():
		c.Fatal("the update did not return once its function did")
	}
}

// TestCloseLeavesNoLog checks that a closed store holds no file open: the
// connections of the transactions that Close cancels are closed when it
// returns, and the last one has removed the write-ahead log. A core that
// hands its store to another build relies on that. The transactions do not
// end by themselves, and each round is a new race between Close and their
// rollbacks.
func TestCloseLeavesNoLog(t *testing.T) {
	t.Parallel()
	const rounds, views = 20, 3
	c := qt.New(t)
	f := newFixture(c)
	for range rounds {
		s := f.open()
		f.insert(s, f.newTask(s, "In the log"))
		entered, release, done := make(chan struct{}, views), make(chan struct{}), make(chan error, views)
		for range views {
			go func() {
				done <- s.View(t.Context(), func(ctx context.Context, tx application.ReadTx) error {
					_, err := tx.CommitSeq(ctx, s.Info().Workspace)
					entered <- struct{}{}
					<-release
					return err
				})
			}()
		}
		for range views {
			select {
			case <-entered:
			case <-bounded(t).Done():
				c.Fatal("a view did not begin")
			}
		}

		err := s.Close()
		_, left := os.Stat(f.path + "-wal")
		close(release)
		for range views {
			c.Check(<-done, qt.IsNil)
		}
		c.Assert(err, qt.IsNil)
		c.Assert(left, qt.ErrorIs, fs.ErrNotExist)
	}
}

// TestAClosedStoreBeginsNoTransaction checks that no transaction begins
// once the store has begun to close, which would not cancel it, so one
// that begins while Close runs cannot outlive the close.
func TestAClosedStoreBeginsNoTransaction(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	c.Assert(s.Close(), qt.IsNil)

	ran := false
	err := s.Update(bounded(t), func(context.Context, application.Tx) error {
		ran = true
		return nil
	})
	c.Assert(err, qt.ErrorMatches, "begin a transaction: the store is closed")
	err = s.View(bounded(t), func(context.Context, application.ReadTx) error {
		ran = true
		return nil
	})
	c.Assert(err, qt.ErrorMatches, "begin a read transaction: the store is closed")
	c.Assert(ran, qt.IsFalse)
}

func TestViewIsReadOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		w, ok := tx.(application.Tx)
		c.Assert(ok, qt.IsTrue)
		return w.InsertTask(ctx, f.newTask(s, "Sneaky"))
	})
	if f.pg != nil {
		c.Assert(err, qt.ErrorMatches, "insert task .*read-only transaction .*25006.*")
		return
	}
	c.Assert(err, qt.ErrorMatches, "insert task .*readonly database.*")
}

func TestCommitSequence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace

	var got []int64
	err := s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
		for range 3 {
			n, err := tx.BumpCommitSeq(ctx, ws)
			if err != nil {
				return err
			}
			got = append(got, n)
		}
		cur, err := tx.CommitSeq(ctx, ws)
		got = append(got, cur)
		return err
	})
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, []int64{1, 2, 3, 3})

	unknown, err := domain.WorkspaceIDFrom(f.taskID().UUID())
	c.Assert(err, qt.IsNil)
	err = s.Update(bounded(t), func(ctx context.Context, tx application.Tx) (err error) {
		_, err = tx.BumpCommitSeq(ctx, unknown)
		return err
	})
	c.Assert(err, qt.ErrorMatches, "advance the change sequence: .*")
	err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
		_, err = tx.CommitSeq(ctx, unknown)
		return err
	})
	c.Assert(err, qt.ErrorMatches, "read the change sequence: .*")
}

func TestMembership(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	info := s.Info()
	stranger, err := domain.PrincipalIDFrom(f.taskID().UUID())
	c.Assert(err, qt.IsNil)

	err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
		ok, err := tx.IsMember(ctx, info.Workspace, info.Owner)
		c.Assert(err, qt.IsNil)
		c.Assert(ok, qt.IsTrue)
		ok, err = tx.IsMember(ctx, info.Workspace, stranger)
		c.Assert(err, qt.IsNil)
		c.Assert(ok, qt.IsFalse)
		ws, err := tx.Workspaces(ctx, stranger)
		c.Assert(err, qt.IsNil)
		c.Assert(ws, qt.HasLen, 0)
		return nil
	})
	c.Assert(err, qt.IsNil)
}

func TestListOrderAndCursor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	// Two tasks share a creation time, so the ID breaks the tie.
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	var want []domain.Task
	for i, offset := range []time.Duration{0, 0, time.Microsecond, time.Second} {
		task, err := domain.CreateTask(domain.NewTask{
			ID: f.taskID(), WorkspaceID: s.Info().Workspace, Title: "T" + strconv.Itoa(i), At: at.Add(offset), By: s.Info().Owner,
		})
		c.Assert(err, qt.IsNil)
		f.insert(s, task)
		want = append(want, task)
	}
	if want[1].ID().String() < want[0].ID().String() {
		want[0], want[1] = want[1], want[0]
	}

	list := func(after application.Cursor, limit int) []domain.Task {
		var out []domain.Task
		err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
			out, err = tx.Tasks(ctx, s.Info().Workspace, application.TaskFilter{Visibility: domain.VisibilityWorking}, after, limit)
			return err
		})
		c.Assert(err, qt.IsNil)
		return out
	}
	c.Assert(list(application.Cursor{}, 10), qt.CmpEquals(cmpDomain), want)
	c.Assert(list(application.Cursor{}, 2), qt.CmpEquals(cmpDomain), want[:2])
	c.Assert(list(application.ListTasks{}.CursorAfter(want[0]), 10), qt.CmpEquals(cmpDomain), want[1:])
	c.Assert(list(application.ListTasks{}.CursorAfter(want[1]), 1), qt.CmpEquals(cmpDomain), want[2:3])
	c.Assert(list(application.ListTasks{}.CursorAfter(want[3]), 10), qt.HasLen, 0)
}

func TestReceiptRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	info := s.Info()

	key := application.ReceiptKey{Lineage: info.AuthorityLineage, Actor: info.Owner, Key: f.key()}
	in := application.Receipt{
		Key:         key,
		RequestHash: "ab12" + strings.Repeat("0", 60),
		CommandType: "tasks.create",
		WorkspaceID: info.Workspace,
		Outcome:     application.OutcomeApplied,
		CommitSeq:   4,
		Affected:    []application.Affected{{Kind: "task", ID: f.taskID().String(), Revision: 3}},
		Result:      []byte(`{"any":"json"}`),
		CreatedAt:   time.Date(2026, 11, 26, 11, 0, 0, 5000, time.UTC),
	}
	pruned := in
	pruned.Key.Key = f.key()
	pruned.Result = nil

	err := s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
		return errors.Join(tx.SaveReceipt(ctx, in), tx.SaveReceipt(ctx, pruned))
	})
	c.Assert(err, qt.IsNil)

	read := func(k application.ReceiptKey) (r application.Receipt, found bool) {
		c.Assert(s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
			r, found, err = tx.Receipt(ctx, k)
			return err
		}), qt.IsNil)
		return r, found
	}
	got, found := read(key)
	c.Assert(found, qt.IsTrue)
	c.Assert(got, qt.CmpEquals(cmpDomain), in)
	got, found = read(pruned.Key)
	c.Assert(found, qt.IsTrue)
	c.Assert(got.Result, qt.IsNil)

	other := key
	other.Lineage = "another-lineage"
	_, found = read(other)
	c.Assert(found, qt.IsFalse, qt.Commentf("receipts are scoped to the authority lineage"))

	err = s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error { return tx.SaveReceipt(ctx, in) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)
}

// TestConcurrentCommandsAreSerialized runs many commands at once; every one
// commits exactly once and the change sequence has no gaps.
func TestConcurrentCommandsAreSerialized(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	actor := application.Actor{Principal: s.Info().Owner}

	const n = 40
	keys := make([]domain.IdempotencyKey, n)
	for i := range keys {
		keys[i] = f.key()
	}
	// The 2n commands queue for the one writer connection. opTimeout bounds
	// one operation, and in a loaded test run the last command in the queue
	// can wait longer than that, so the whole queue gets a minute. Scaled
	// for the race detector, that minute would equal go test's default
	// -timeout of 10 minutes and never fire first, so it is cut to 5.
	ctx, cancel := context.WithTimeout(t.Context(), min(time.Minute*testlimit.Scale, 5*time.Minute))
	t.Cleanup(cancel)
	var wg sync.WaitGroup
	seqs := make([]int64, n)
	for i := range n {
		wg.Go(func() {
			// Every command is sent twice at once with the same key.
			for range 2 {
				res, err := svc.CreateTask(ctx, actor, application.CreateTask{
					Workspace: s.Info().Workspace, Key: keys[i], Title: "Concurrent " + strconv.Itoa(i),
				})
				if err != nil {
					t.Error(err)
					return
				}
				seqs[i] = res.CommitSeq
			}
		})
	}
	wg.Wait()

	var tasks, receipts, seq int
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM tasks`).Scan(&tasks), qt.IsNil)
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM command_receipts`).Scan(&receipts), qt.IsNil)
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT change_seq FROM workspaces`).Scan(&seq), qt.IsNil)
	c.Assert([]int{tasks, receipts, seq}, qt.DeepEquals, []int{n, n, n})
	seen := map[int64]bool{}
	for _, q := range seqs {
		seen[q] = true
	}
	c.Assert(seen, qt.HasLen, n, qt.Commentf("each command got its own commit sequence"))
}

// TestCorruptRowsAreReported tampers with a stored task so that each kind of
// read check trips, including the domain validators, and reads it back
// both by ID and through a list.
func TestCorruptRowsAreReported(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		tamper string
		msg    string
	}{
		{
			"control character in the title", `UPDATE tasks SET title = 'pad' || char(27) || 'ding'`,
			`read a task: restore task .*: title: the title contains a control character`,
		},
		{
			"control character in the excerpt", `UPDATE tasks SET excerpt = 'a' || char(1)`,
			`read a task: restore task .*: excerpt: the excerpt contains a control character`,
		},
		{"bad time", `UPDATE tasks SET created_at = 'yesterday'`, `read task .*: parse a stored time: .*`},
		{"bad creator", `UPDATE tasks SET updated_by = 'nobody'`, `read task .*: the identifier is not a lowercase canonical UUID`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			task := f.newTask(s, "Victim")
			f.insert(s, task)
			f.exec(tc.tamper)

			err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) (err error) {
				_, err = tx.Task(ctx, task.WorkspaceID(), task.ID())
				return err
			})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, tc.msg)

			_, err = f.service(s).ListTasks(bounded(t), application.Actor{Principal: s.Info().Owner},
				application.ListTasks{Workspace: s.Info().Workspace})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

// TestCorruptReceiptsAreReported tampers with a stored receipt and replays
// its command. A result that fails the domain checks is found by the
// application, which cannot see this adapter's class, so the replay error
// is checked for the domain class that both share.
func TestCorruptReceiptsAreReported(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		tamper  string
		adapter bool
		msg     string
	}{
		{
			"result title", `UPDATE command_receipts SET result = json_set(result, '$.title', '')`, false,
			`decode the receipt result: restore task .*: title: the title is empty`,
		},
		{
			"workspace", `UPDATE command_receipts SET workspace_id = 'elsewhere'`, true,
			`read a receipt: the identifier is not a lowercase canonical UUID`,
		},
		{"affected", `UPDATE command_receipts SET affected = '[{"kind":"task","extra":1}]'`, true, `read a receipt: .*extra.*`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			svc := f.service(s)
			actor := application.Actor{Principal: s.Info().Owner}

			cmd := application.CreateTask{Workspace: s.Info().Workspace, Key: f.key(), ID: f.taskID(), Title: "Replayed"}
			_, err := svc.CreateTask(bounded(t), actor, cmd)
			c.Assert(err, qt.IsNil)
			f.exec(tc.tamper)

			_, err = svc.CreateTask(bounded(t), actor, cmd)
			c.Assert(err, qt.ErrorMatches, tc.msg)
			if tc.adapter {
				assertCorrupt(c, err)
				return
			}
			c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
			c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation)
		})
	}
}

func TestCorruptMembershipIsReported(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	f.exec(`UPDATE workspace_members SET workspace_id = 'elsewhere'`)
	_, err := f.service(s).Workspaces(bounded(t), application.Actor{Principal: s.Info().Owner})
	assertCorrupt(c, err)
	c.Assert(err, qt.ErrorMatches, `list workspaces: the identifier is not a lowercase canonical UUID`)
}

func TestInsertTaskIDTakenInAnotherWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	task := f.newTask(s, "First")
	f.insert(s, task)

	// P1 creates one workspace; a second one is enough to reach the
	// unique task ID without the primary key.
	const other = "5e2b0000-0000-4000-8000-000000000002"
	f.exec(`INSERT INTO workspaces (id, kind, name, created_at) VALUES ('` + other + `', 'local', 'Other', '2026-11-26T08:00:00Z')`)
	ws, err := domain.ParseWorkspaceID(other)
	c.Assert(err, qt.IsNil)
	twin, err := domain.CreateTask(domain.NewTask{
		ID: task.ID(), WorkspaceID: ws, Title: "Twin", At: f.clock.Now(), By: s.Info().Owner,
	})
	c.Assert(err, qt.IsNil)
	err = s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error { return tx.InsertTask(ctx, twin) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)
}
