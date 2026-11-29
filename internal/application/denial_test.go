package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"
	gocmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// burstWindow is how long the service counts the repeats of a denial in
// memory (docs/security-and-policy.md §5).
const burstWindow = time.Second

// pass moves the clock on by d and waits until the writers of denials,
// which run in the test's synctest bubble, have done what they can.
func (e *env) pass(d time.Duration) {
	e.clock.advance(d)
	synctest.Wait()
}

// inBubble is the t of a synctest bubble for rapid.Check, which asks a
// *testing.T for its deadline: a bubble's t panics on that.
type inBubble struct{ testing.TB }

// denier runs commands that the agent is refused.
type denier struct {
	e     *clientEnv
	agent application.Actor
}

func (d denier) create(ctx context.Context) error {
	_, err := d.e.svc.CreateTask(ctx, d.agent, application.CreateTask{Workspace: d.e.ws, Key: d.e.key(), Title: "Not allowed"})
	return err
}

func (d denier) transition(id domain.TaskID, action domain.Action) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := d.e.svc.TransitionTask(ctx, d.agent, application.TransitionTask{
			Workspace: d.e.ws, Key: d.e.key(), ID: id, ExpectedRevision: 1,
			Transition: domain.Transition{Action: action},
		})
		return err
	}
}

func (d denier) archive(id domain.TaskID) func(ctx context.Context) error {
	return d.transition(id, domain.ActionArchive)
}

func (d denier) register(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := d.e.svc.RegisterClient(ctx, d.agent, application.RegisterClient{Name: name})
		return err
	}
}

func (d denier) rotate(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := d.e.svc.RotateClient(ctx, d.agent, name)
		return err
	}
}

func (d denier) setScopes(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := d.e.svc.SetClientScopes(ctx, d.agent, name, domain.DefaultScopes)
		return err
	}
}

func (d denier) revoke(name string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := d.e.svc.RevokeClient(ctx, d.agent, name)
		return err
	}
}

func (d denier) list(ctx context.Context) error {
	_, err := d.e.svc.ListClients(ctx, d.agent)
	return err
}

// ownerOnly returns the commands only the owner runs, each with a target
// when it takes one: nine command types, so nine bursts of denials.
func (d denier) ownerOnly(task domain.TaskID) []func(ctx context.Context) error {
	return []func(ctx context.Context) error{
		d.archive(task), d.transition(task, domain.ActionUnarchive),
		d.transition(task, domain.ActionDelete), d.transition(task, domain.ActionRestore),
		d.register("codex-personal"), d.setScopes("codex-personal"), d.rotate("codex-personal"),
		d.revoke("codex-personal"), d.list,
	}
}

// deny runs the command as request id once the bursts before it have
// ended, so the denial starts a burst of its own, and checks that it is
// refused. Its record is written when deny returns.
func (d denier) deny(id string, run func(ctx context.Context) error) {
	d.e.c.Helper()
	d.e.pass(burstWindow)
	d.refused(id, run)
}

// refused runs the command as request id and checks that it is refused,
// and waits until the writers of denials have done what they can.
func (d denier) refused(id string, run func(ctx context.Context) error) {
	d.e.c.Helper()
	err := run(application.WithRequestID(d.e.c.Context(), id))
	d.e.c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("request %s", id))
	synctest.Wait()
}

func taskEntry(id domain.TaskID) application.AuditEntry {
	return application.AuditEntry{Kind: application.KindTask, ID: id.String()}
}

func nameEntry(name string) application.AuditEntry {
	return application.AuditEntry{Kind: application.KindClientName, ID: name}
}

// denialRow is the part of a denial's audit record that the tests of
// bursts compare.
type denialRow struct {
	Client   string
	Command  string
	Request  string
	Repeats  int
	Affected []application.AuditEntry
}

// denialRows returns the rows of the denials among records.
func denialRows(records []application.AuditRecord) []denialRow {
	var rows []denialRow
	for i := range records {
		if r := &records[i]; r.Outcome == application.OutcomeDenied {
			rows = append(rows, denialRow{r.ClientName, r.CommandType, r.RequestID, r.RepeatCount, r.Affected})
		}
	}
	return rows
}

// TestPolicyDenialsAreAudited refuses commands to an MCP client for a
// missing scope and for commands only the owner runs, and checks the audit
// records the denials leave: the client, the workspace it is bound to, the
// command type, the request, the reason and the task or client name the
// command named when it exists, never another argument; no receipt, no
// change and no sequence. A denial that repeats the latest one of the same
// client, command type, reason and target within a minute counts in its
// record. Each denial starts a burst of its own, which
// TestABurstOfDenialsCostsOneWrite covers.
func TestPolicyDenialsAreAudited(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		task := e.create("Shared").Task()
		other := e.create("Other").Task()
		gone := e.create("Gone").Task()
		_, err := e.transition(gone.ID(), gone.Revision(), domain.Transition{Action: domain.ActionDelete})
		c.Assert(err, qt.IsNil)
		e.register("old-client", domain.ScopeRead)
		_, err = e.svc.RevokeClient(t.Context(), e.actor, "old-client")
		c.Assert(err, qt.IsNil)
		reader, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := e.store.snapshot()

		d.deny("b-1", d.create)
		d.deny("b-2", d.create)
		// With the second that deny lets pass, b-3 comes 59 s after b-2.
		e.clock.advance(58 * time.Second)
		d.deny("b-3", d.create)
		d.deny("b-4", d.archive(task.ID()))
		d.deny("b-5", d.archive(other.ID()))
		d.deny("b-5a", d.archive(gone.ID()))
		d.deny("b-6", d.archive(task.ID()))
		d.deny("b-6a", d.archive(domain.TaskID{}))
		d.deny("b-6b", d.archive(e.taskID()))
		d.deny("b-7", d.register("codex-personal"))
		d.deny("b-7a", d.rotate("old-client"))
		d.deny("b-8", d.register("claude-personal"))
		d.deny("b-8a", d.register("Not a client name"))
		d.deny("b-9", d.list)
		e.clock.advance(61 * time.Second)
		d.deny("b-10", d.create)

		state := e.store.snapshot()
		denied := state.audits[len(start.audits):]
		record := func(
			command string, reason application.AuditReason, request string, repeats int, target ...application.AuditEntry,
		) application.AuditRecord {
			return application.AuditRecord{
				Workspace: e.ws, CommandType: command, Outcome: application.OutcomeDenied, Reason: reason, Actor: e.actor.Principal,
				ClientKind: application.ClientMCP, Client: reader.ID, ClientName: "codex-personal", Affected: target,
				RequestID: request, Version: version, BuildID: buildID, RepeatCount: repeats,
			}
		}
		c.Assert(denied, qt.CmpEquals(append(cmpAudit, cmpopts.IgnoreFields(application.AuditRecord{}, "CreatedAt", "LastSeenAt"))...),
			[]application.AuditRecord{
				record("tasks.create", application.ReasonMissingScope, "b-1", 3),
				record("tasks.archive", application.ReasonOwnerOnly, "b-4", 2, taskEntry(task.ID())),
				record("tasks.archive", application.ReasonOwnerOnly, "b-5", 1, taskEntry(other.ID())),
				record("tasks.archive", application.ReasonOwnerOnly, "b-5a", 1, taskEntry(gone.ID())),
				record("tasks.archive", application.ReasonOwnerOnly, "b-6a", 2),
				record("clients.register", application.ReasonOwnerOnly, "b-7", 1, nameEntry("codex-personal")),
				record("clients.rotate", application.ReasonOwnerOnly, "b-7a", 1, nameEntry("old-client")),
				record("clients.register", application.ReasonOwnerOnly, "b-8", 2),
				record("clients.list", application.ReasonOwnerOnly, "b-9", 1),
				record("tasks.create", application.ReasonMissingScope, "b-10", 1),
			}, qt.Commentf("the first request of a run names it; a denial of another target, or over a minute after "+
				"the run's last, starts a new one; a task or client name that does not exist is not kept, "+
				"a deleted task and a revoked client's name are"))
		distinctIDs(c, state.audits)
		first := denied[0]
		c.Assert(first.LastSeenAt.Sub(first.CreatedAt) > 59*time.Second, qt.IsTrue, qt.Commentf("the run was last seen at b-3"))
		c.Assert(denied[1].LastSeenAt.After(denied[2].CreatedAt), qt.IsTrue, qt.Commentf("b-6 joins b-4 across the denial of another task"))
		for i, r := range denied[1:] {
			if r.RepeatCount == 1 {
				c.Assert(r.LastSeenAt, qt.Equals, r.CreatedAt, qt.Commentf("record %d", i+1))
			}
		}
		c.Assert(denied[9].CreatedAt.Sub(first.LastSeenAt) > time.Minute, qt.IsTrue)

		rest := func(s memState) memState {
			s.audits = nil
			return s
		}
		c.Assert(rest(state), qt.CmpEquals(cmpState...), rest(start),
			qt.Commentf("a denial stores no receipt and no change, and takes no sequence"))
		c.Assert(log.String(), qt.Not(qt.Contains), "denied", qt.Commentf("a recorded denial needs no log line"))
		c.Assert(log.String(), qt.Not(qt.Contains), "no longer holds")
	})
}

// TestABurstOfDenialsCostsOneWrite refuses a command to an MCP client
// five times within a second, naming other targets and none, and checks
// that the burst costs the store one transaction for its first denial,
// whose record keeps that denial's request and target, and one more once
// the second has passed. That one counts the repeat on the same target in
// that record, and the three on another target, on a task the workspace
// does not have or on none, in the run without a target, which it starts
// under the request of the first of them. A denial of another command, or
// of another client, in the same second starts a burst of its own.
func TestABurstOfDenialsCostsOneWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		task := e.create("Shared").Task()
		other := e.create("Other").Task()
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		_, tok = e.register("claude-personal", domain.ScopeRead)
		o := denier{e: e, agent: e.login("claude-personal", tok)}
		start := len(e.store.snapshot().audits)
		_, commits := e.store.transactions()

		d.deny("b-1", d.archive(task.ID()))
		d.refused("b-2", d.archive(other.ID()))
		d.refused("b-3", d.archive(domain.TaskID{}))
		d.refused("b-4", d.archive(e.taskID()))
		d.refused("b-5", d.archive(task.ID()))
		d.refused("c-1", d.list)
		o.refused("o-1", o.archive(other.ID()))
		_, now := e.store.transactions()
		c.Assert(now-commits, qt.Equals, 3, qt.Commentf("one write for the first denial of each burst"))
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, []denialRow{
			{"codex-personal", "tasks.archive", "b-1", 1, []application.AuditEntry{taskEntry(task.ID())}},
			{"codex-personal", "clients.list", "c-1", 1, nil},
			{"claude-personal", "tasks.archive", "o-1", 1, []application.AuditEntry{taskEntry(other.ID())}},
		})

		e.pass(burstWindow)
		_, now = e.store.transactions()
		c.Assert(now-commits, qt.Equals, 4, qt.Commentf("one more write for the burst that has repeats"))
		records := e.store.snapshot().audits[start:]
		c.Assert(denialRows(records), qt.DeepEquals, []denialRow{
			{"codex-personal", "tasks.archive", "b-1", 2, []application.AuditEntry{taskEntry(task.ID())}},
			{"codex-personal", "clients.list", "c-1", 1, nil},
			{"claude-personal", "tasks.archive", "o-1", 1, []application.AuditEntry{taskEntry(other.ID())}},
			{"codex-personal", "tasks.archive", "b-2", 3, nil},
		})
		burst, others := records[0], records[3]
		c.Assert(burst.LastSeenAt.After(burst.CreatedAt), qt.IsTrue, qt.Commentf("the burst was last seen at b-5"))
		c.Assert(burst.LastSeenAt.Before(burst.CreatedAt.Add(burstWindow)), qt.IsTrue)
		c.Assert(others.CreatedAt.After(burst.CreatedAt), qt.IsTrue, qt.Commentf("the run starts at b-2"))
		c.Assert(others.LastSeenAt.After(others.CreatedAt), qt.IsTrue, qt.Commentf("the run was last seen at b-4"))
		c.Assert(others.LastSeenAt.Before(burst.LastSeenAt), qt.IsTrue)
		c.Assert(others.Workspace, qt.Equals, e.ws)
		c.Assert(others.ClientName, qt.Equals, "codex-personal")
		c.Assert(others.Reason, qt.Equals, application.ReasonOwnerOnly)

		e.pass(burstWindow)
		_, now = e.store.transactions()
		c.Assert(now-commits, qt.Equals, 4, qt.Commentf("an ended burst writes nothing more"))
	})
}

// TestADenialFloodLeavesTheStoreToTheOwner has 16 goroutines refused
// commands over and over within one second, while the owner creates
// tasks, and counts the write transactions the store runs: the owner's
// and one for each burst of the flood. A tasks.create refused for a
// missing scope opens none, since the scope check runs before the
// command's transaction, so the flood never holds the single writer that
// the owner's commands wait for. Once the second has passed, one more
// transaction for each burst counts the flood, and the audit accounts for
// every denial.
func TestADenialFloodLeavesTheStoreToTheOwner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		task := e.create("Shared").Task()
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)
		runs, commits := e.store.transactions()
		e.clock.hold(true)

		const workers, rounds, owned = 16, 40, 8
		var wg sync.WaitGroup
		for i := range workers {
			run := d.archive(task.ID())
			if i%2 == 1 {
				run = d.create
			}
			wg.Go(func() {
				for range rounds {
					c.Check(run(t.Context()), qt.ErrorIs, application.ErrForbidden)
				}
			})
		}
		for i := range owned {
			e.create("Owned " + strconv.Itoa(i))
		}
		wg.Wait()
		synctest.Wait()

		const creates = workers / 2 * rounds
		nowRuns, nowCommits := e.store.transactions()
		c.Assert(nowCommits-commits, qt.Equals, owned+2, qt.Commentf("the owner's commands and one write per burst"))
		c.Assert(nowRuns-runs, qt.Equals, owned+2,
			qt.Commentf("no refused command begins a write transaction, not even one that rolls back"))

		e.clock.hold(false)
		e.pass(burstWindow)
		_, nowCommits = e.store.transactions()
		c.Assert(nowCommits-commits, qt.Equals, owned+4)
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.ContentEquals, []denialRow{
			{"codex-personal", "tasks.archive", "", workers / 2 * rounds, []application.AuditEntry{taskEntry(task.ID())}},
			{"codex-personal", "tasks.create", "", creates, nil},
		})
	})
}

// TestABurstOutlivesASlowWrite has the store take longer than a burst to
// write. A denial after the burst's window starts the next burst while the
// write runs, and so does a denial a window later, which counts in that
// burst instead, since its first denial is not written yet. Once the write
// ends, the next one writes that first denial together with the count of
// the burst before, and a last one the count of the open burst: every
// denial counts, in the one record of their command and target.
func TestABurstOutlivesASlowWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)

		d.deny("b-1", d.list)
		release := e.store.hold()
		d.deny("b-2", d.list)
		d.refused("b-2a", d.list)
		e.pass(burstWindow)
		d.refused("b-3", d.list)
		e.pass(burstWindow)
		d.refused("b-4", d.list)
		_, commits := e.store.transactions()
		release()
		synctest.Wait()
		_, now := e.store.transactions()
		c.Assert(now-commits, qt.Equals, 3, qt.Commentf("b-2; b-3 with the count of b-2a; the count of b-4"))
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, []denialRow{
			{"codex-personal", "clients.list", "b-1", 5, nil},
		})
	})
}

// TestABurstWithoutARecordCountsInTheNext fails the write of a burst's
// first denial while its repeats are still counted, and checks that the
// next burst's record counts them: the log names the one denial that was
// lost, and the audit has every other.
func TestABurstWithoutARecordCountsInTheNext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)
		log.Reset()

		release := e.store.hold()
		d.deny("b-1", d.list)
		d.refused("b-1a", d.list)
		e.pass(burstWindow)
		d.refused("b-2", d.list)
		e.store.fail = errors.New("disk full")
		release()
		synctest.Wait()
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, []denialRow{
			{"codex-personal", "clients.list", "b-2", 2, nil},
		})
		c.Assert(log.String(), qt.Matches, `.*level=ERROR msg="write the audit record of a denied command" request_id=b-1 `+
			`command=clients.list client_id=`+d.agent.Client.String()+` reason=owner_only target_kind="" denials=1 error="disk full"\n`)
	})
}

// TestCloseWritesTheCountedDenials refuses a command three times within a
// second and closes the service before the second passes: Close writes
// the count of the burst before it returns. After Close, the service
// still refuses commands, and writes each denial before its reply.
func TestCloseWritesTheCountedDenials(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)
		repeats := func() []int {
			var n []int
			for _, r := range e.store.snapshot().audits[start:] {
				n = append(n, r.RepeatCount)
			}
			return n
		}

		d.deny("b-1", d.list)
		d.refused("b-2", d.list)
		d.refused("b-3", d.list)
		c.Assert(repeats(), qt.DeepEquals, []int{1})
		e.svc.Close()
		c.Assert(repeats(), qt.DeepEquals, []int{3}, qt.Commentf("Close writes the count of the open burst"))

		c.Assert(d.list(application.WithRequestID(t.Context(), "b-4")), qt.ErrorIs, application.ErrForbidden)
		c.Assert(repeats(), qt.DeepEquals, []int{4}, qt.Commentf("after Close, the reply waits for the write"))
		e.svc.Close()
		c.Assert(d.create(application.WithRequestID(t.Context(), "b-5")), qt.ErrorIs, application.ErrForbidden)
		c.Assert(repeats(), qt.DeepEquals, []int{4, 1})
	})
}

// TestDenialsPastTheBurstCapAreWrittenAtOnce opens 256 bursts, one for
// each pair of MCP client and command type, and checks that a denial that
// would open one more is written before its reply, each time, while the
// open bursts still count their repeats in memory. Once they end, a
// denial opens a burst again.
func TestDenialsPastTheBurstCapAreWrittenAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		task := e.create("Shared").Task()
		var runs []func(ctx context.Context) error
		for i := range 29 {
			name := fmt.Sprintf("agent-%02d", i)
			_, tok := e.register(name, domain.ScopeRead)
			d := denier{e: e, agent: e.login(name, tok)}
			runs = append(runs, d.ownerOnly(task.ID())...)
		}
		start := len(e.store.snapshot().audits)
		// The 257th pair is agent-28's clients.register.
		const open = 256
		past := runs[open]
		rowsOf := func(client, command string) []denialRow {
			var rows []denialRow
			for _, r := range denialRows(e.store.snapshot().audits[start:]) {
				if r.Client == client && r.Command == command {
					rows = append(rows, r)
				}
			}
			return rows
		}
		pastRow := func() []denialRow { return rowsOf("agent-28", "clients.register") }
		firstRow := func() []denialRow { return rowsOf("agent-00", "tasks.archive") }
		archived := []application.AuditEntry{taskEntry(task.ID())}
		e.clock.hold(true)

		for _, run := range runs[:open] {
			c.Assert(run(t.Context()), qt.ErrorIs, application.ErrForbidden)
		}
		synctest.Wait()
		c.Assert(e.store.snapshot().audits[start:], qt.HasLen, open)
		c.Assert(past(t.Context()), qt.ErrorIs, application.ErrForbidden)
		c.Assert(pastRow(), qt.DeepEquals, []denialRow{{"agent-28", "clients.register", "", 1, nil}},
			qt.Commentf("written before the reply"))
		c.Assert(past(t.Context()), qt.ErrorIs, application.ErrForbidden)
		c.Assert(pastRow(), qt.DeepEquals, []denialRow{{"agent-28", "clients.register", "", 2, nil}})
		c.Assert(runs[0](t.Context()), qt.ErrorIs, application.ErrForbidden)
		synctest.Wait()
		c.Assert(firstRow(), qt.DeepEquals, []denialRow{{"agent-00", "tasks.archive", "", 1, archived}},
			qt.Commentf("an open burst counts in memory"))

		e.clock.hold(false)
		e.pass(burstWindow)
		c.Assert(firstRow(), qt.DeepEquals, []denialRow{{"agent-00", "tasks.archive", "", 2, archived}})
		_, commits := e.store.transactions()
		c.Assert(past(t.Context()), qt.ErrorIs, application.ErrForbidden)
		c.Assert(past(t.Context()), qt.ErrorIs, application.ErrForbidden)
		synctest.Wait()
		_, now := e.store.transactions()
		c.Assert(now-commits, qt.Equals, 1, qt.Commentf("the bursts ended, so the denial opens one"))
		e.svc.Close()
		c.Assert(pastRow(), qt.DeepEquals, []denialRow{{"agent-28", "clients.register", "", 4, nil}})
	})
}

// TestDenialCountsProperty refuses commands to two MCP clients at random
// moments, from no time to over a minute apart, while the store is at
// times slow to write, so that writes carry repeats into the next burst's.
// Once the bursts end, or the service closes, the records of each client
// and command type count every denial, and a record that names a task
// counts no more denials than named it.
func TestDenialCountsProperty(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		gaps := []time.Duration{
			0, time.Millisecond, 300 * time.Millisecond, 999 * time.Millisecond, burstWindow,
			2 * time.Second, 59 * time.Second, 61 * time.Second,
		}
		rapid.Check(inBubble{t}, func(rt *rapid.T) {
			e := newClientEnv(c)
			tasks := []domain.TaskID{e.create("A").Task().ID(), e.create("B").Task().ID(), e.taskID()}
			var ds []denier
			for _, name := range []string{"codex-personal", "claude-personal"} {
				_, tok := e.register(name, domain.ScopeRead)
				ds = append(ds, denier{e: e, agent: e.login(name, tok)})
			}
			start := len(e.store.snapshot().audits)
			want, named := map[string]int{}, map[string]int{}
			var release func()
			for range rapid.IntRange(1, 80).Draw(rt, "denials") {
				if rapid.IntRange(0, 7).Draw(rt, "slow") == 0 {
					if release == nil {
						release = e.store.hold()
					} else {
						release()
						release = nil
					}
				}
				e.pass(rapid.SampledFrom(gaps).Draw(rt, "gap"))
				i := rapid.IntRange(0, 1).Draw(rt, "client")
				d := ds[i]
				command, run := "clients.list", d.list
				// A refused tasks.create checks the scope in a transaction,
				// which waits for a slow store.
				commands := 2
				if release == nil {
					commands = 3
				}
				switch rapid.IntRange(0, commands-1).Draw(rt, "command") {
				case 0:
					task := rapid.SampledFrom(tasks).Draw(rt, "task")
					command, run = "tasks.archive", d.archive(task)
					named[strconv.Itoa(i)+" "+task.String()]++
				case 2:
					command, run = "tasks.create", d.create
				}
				d.refused("", run)
				want[strconv.Itoa(i)+" "+command]++
			}
			if release != nil {
				release()
				synctest.Wait()
			}
			if rapid.Bool().Draw(rt, "close") {
				e.svc.Close()
			} else {
				e.pass(burstWindow)
			}
			got, counted := map[string]int{}, map[string]int{}
			for _, r := range e.store.snapshot().audits[start:] {
				i := strconv.Itoa(map[domain.ClientID]int{ds[0].agent.Client: 0, ds[1].agent.Client: 1}[r.Client])
				got[i+" "+r.CommandType] += r.RepeatCount
				for _, a := range r.Affected {
					counted[i+" "+a.ID] += r.RepeatCount
				}
			}
			if !gocmp.Equal(got, want) {
				rt.Fatalf("the records count %v, want %v", got, want)
			}
			for k, n := range counted {
				if n > named[k] {
					rt.Fatalf("the records of client and task %s count %d denials, but %d named the task", k, n, named[k])
				}
			}
			e.svc.Close()
		})
	})
}

// TestDenialRecordsAreCapped names a new target in every denial and checks
// that an MCP client adds at most 32 records in a minute. A denial past
// the cap counts in the run of the same command and reason without a
// target, which it starts if there is none, while a repeat of a recorded
// run still counts in that run. Another client, and the same client a
// minute later, add records again.
func TestDenialRecordsAreCapped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		var tasks []domain.TaskID
		for i := range 36 {
			tasks = append(tasks, e.create("Task "+strconv.Itoa(i)).Task().ID())
		}
		reader, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		_, tok = e.register("claude-personal", domain.ScopeRead)
		o := denier{e: e, agent: e.login("claude-personal", tok)}
		start := len(e.store.snapshot().audits)

		for i := range 32 {
			d.deny(fmt.Sprintf("a-%d", i), d.archive(tasks[i]))
		}
		d.deny("b-1", d.archive(tasks[32]))
		d.deny("b-2", d.archive(tasks[33]))
		d.deny("b-3", d.archive(e.taskID()))
		d.deny("b-4", d.archive(tasks[0]))
		d.deny("b-5", d.rotate("codex-personal"))
		d.deny("b-6", d.create)
		o.deny("b-7", o.archive(tasks[34]))
		e.clock.advance(61 * time.Second)
		d.deny("b-8", d.archive(tasks[35]))

		var want []denialRow
		for i := range 32 {
			repeats := 1
			if i == 0 {
				repeats = 2
			}
			want = append(want, denialRow{
				"codex-personal", "tasks.archive", fmt.Sprintf("a-%d", i), repeats,
				[]application.AuditEntry{taskEntry(tasks[i])},
			})
		}
		want = append(want,
			denialRow{"codex-personal", "tasks.archive", "b-1", 3, nil},
			denialRow{"codex-personal", "clients.rotate", "b-5", 1, nil},
			denialRow{"codex-personal", "tasks.create", "b-6", 1, nil},
			denialRow{"claude-personal", "tasks.archive", "b-7", 1, []application.AuditEntry{taskEntry(tasks[34])}},
			denialRow{"codex-personal", "tasks.archive", "b-8", 1, []application.AuditEntry{taskEntry(tasks[35])}},
		)
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, want, qt.Commentf("client %s", reader.ID))
	})
}

// TestADenialOutlivesItsRequest refuses commands whose request was
// canceled, or whose deadline passed, before the refusal: the caller gets
// the denial and the audit record is written all the same, with the
// request's ID. A command whose store transaction could not begin was not
// refused and leaves nothing.
func TestADenialOutlivesItsRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		task := e.create("Shared").Task()
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)
		log.Reset()

		canceled, cancel := context.WithCancel(application.WithRequestID(t.Context(), "b-1"))
		cancel()
		c.Assert(d.archive(task.ID())(canceled), qt.ErrorIs, application.ErrForbidden)
		synctest.Wait()
		expired, stop := context.WithDeadline(application.WithRequestID(t.Context(), "b-2"), time.Unix(0, 0))
		c.Cleanup(stop)
		c.Assert(d.rotate("codex-personal")(expired), qt.ErrorIs, application.ErrForbidden)
		c.Assert(d.create(canceled), qt.ErrorIs, context.Canceled)
		synctest.Wait()

		var got []string
		for _, r := range e.store.snapshot().audits[start:] {
			got = append(got, r.RequestID+" "+r.CommandType+" "+r.Affected[0].ID)
		}
		c.Assert(got, qt.DeepEquals, []string{"b-1 tasks.archive " + task.ID().String(), "b-2 clients.rotate codex-personal"})
		c.Assert(log.String(), qt.Equals, "")
	})
}

// TestDenialsOfUnknownCallersAreNotAudited checks that a refusal leaves no
// audit record when the actor's client no longer holds the identity it
// authenticated with: its token was rotated, or it was revoked. A task
// command refuses such a caller as unauthenticated before any policy, and
// the transport logs it. A client command refuses every MCP client without
// looking it up, and logs the denial of one whose identity does not hold
// instead of recording it.
func TestDenialsOfUnknownCallersAreNotAudited(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		_, tok := e.register("codex-personal", domain.ScopeRead)
		rotated := e.login("codex-personal", tok)
		_, err := e.svc.RotateClient(t.Context(), e.actor, "codex-personal")
		c.Assert(err, qt.IsNil)
		_, tok = e.register("claude-personal", domain.ScopeRead)
		revoked := e.login("claude-personal", tok)
		_, err = e.svc.RevokeClient(t.Context(), e.actor, "claude-personal")
		c.Assert(err, qt.IsNil)
		before := e.store.snapshot()

		for i, actor := range []application.Actor{rotated, revoked} {
			_, err = e.createAs(actor, "With a stale identity")
			c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
			_, err = e.svc.RotateClient(application.WithRequestID(t.Context(), fmt.Sprintf("b-%d", i)), actor, "codex-personal")
			c.Assert(err, qt.ErrorIs, application.ErrForbidden)
			synctest.Wait()
			c.Assert(log.String(), qt.Matches, fmt.Sprintf(`(?s).*level=WARN msg="refused a command to a client whose identity no longer holds" `+
				`request_id=b-%d command=clients.rotate client_id=%s reason=owner_only target_kind=mcp_client_name denials=1\n.*`, i, actor.Client))
		}
		c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)
	})
}

// TestALostBurstIsLogged fails the write that counts the repeats of a
// burst and checks that the log names them, with their number and the
// request of the first of them. The record of the burst's first denial
// stays as it was.
func TestALostBurstIsLogged(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)

		d.deny("b-1", d.list)
		d.refused("b-2", d.list)
		d.refused("b-3", d.list)
		e.store.fail = errors.New("disk full")
		e.pass(burstWindow)
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, []denialRow{{"codex-personal", "clients.list", "b-1", 1, nil}})
		c.Assert(log.String(), qt.Matches, `(?s).*level=ERROR msg="write the audit record of a denied command" request_id=b-2 `+
			`command=clients.list client_id=`+d.agent.Client.String()+` reason=owner_only target_kind="" denials=2 error="disk full"\n`)
	})
}

// TestABurstOutlivesItsClientsIdentity has the owner rotate the token of
// a client, or revoke the client, while a burst of its denials is counted.
// The repeats were refused while the client held its identity, which the
// record of the burst's first denial shows, so they count: those on the
// first denial's target in its record, and those on another target in the
// run without a target when one exists. Starting that run would write a
// new record of a client without its identity, so those repeats are lost
// instead, and logged.
func TestABurstOutlivesItsClientsIdentity(t *testing.T) {
	t.Parallel()
	changes := []struct {
		name   string
		change func(e *clientEnv) error
	}{
		{"a rotated token", func(e *clientEnv) error {
			_, err := e.svc.RotateClient(e.c.Context(), e.actor, "codex-personal")
			return err
		}},
		{"a revoked client", func(e *clientEnv) error {
			_, err := e.svc.RevokeClient(e.c.Context(), e.actor, "codex-personal")
			return err
		}},
	}
	for _, change := range changes {
		for _, run := range []bool{true, false} {
			name := change.name + " with a run without a target"
			if !run {
				name = change.name + " without a run without a target"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					c := qt.New(t)
					var log bytes.Buffer
					e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
					t1, t2 := e.create("T1").Task(), e.create("T2").Task()
					_, tok := e.register("codex-personal", domain.ScopeRead)
					d := denier{e: e, agent: e.login("codex-personal", tok)}
					start := len(e.store.snapshot().audits)
					var want []denialRow
					if run {
						d.deny("a-1", d.archive(domain.TaskID{}))
						want = append(want, denialRow{"codex-personal", "tasks.archive", "a-1", 2, nil})
					}
					log.Reset()

					d.deny("b-1", d.archive(t1.ID()))
					d.refused("b-2", d.archive(t1.ID()))
					d.refused("b-3", d.archive(t1.ID()))
					d.refused("b-4", d.archive(t2.ID()))
					c.Assert(change.change(e), qt.IsNil)
					e.pass(burstWindow)
					want = append(want, denialRow{"codex-personal", "tasks.archive", "b-1", 3, []application.AuditEntry{taskEntry(t1.ID())}})
					c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, want)
					lost := `(?s).*level=WARN msg="refused a command to a client whose identity no longer holds" request_id=b-4 ` +
						`command=tasks.archive client_id=` + d.agent.Client.String() + ` reason=owner_only target_kind=task denials=1\n.*`
					if run {
						c.Assert(log.String(), qt.Not(qt.Contains), "no longer holds")
					} else {
						c.Assert(log.String(), qt.Matches, lost)
					}
				})
			})
		}
	}
}

// TestABurstWithoutARecordProvesNoIdentity refuses commands to a client
// whose token was rotated: the first denial of the burst has no record,
// so nothing shows that the client held its identity, and its repeats do
// not count in the run without a target that the client left before the
// rotation. Both are logged.
func TestABurstWithoutARecordProvesNoIdentity(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)

		d.deny("a-1", d.list)
		_, err := e.svc.RotateClient(t.Context(), e.actor, "codex-personal")
		c.Assert(err, qt.IsNil)
		log.Reset()
		d.deny("b-1", d.list)
		d.refused("b-2", d.list)
		e.pass(burstWindow)
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, []denialRow{{"codex-personal", "clients.list", "a-1", 1, nil}})
		for _, id := range []string{"b-1", "b-2"} {
			c.Assert(log.String(), qt.Matches, `(?s).*level=WARN msg="refused a command to a client whose identity no longer holds" `+
				`request_id=`+id+` command=clients.list client_id=`+d.agent.Client.String()+` reason=owner_only target_kind="" denials=1\n.*`)
		}
	})
}

// TestACarriedCountOutlivesTheNextDenial has a slow writer carry the
// repeat of a burst into the write of the next burst's first denial, and
// the client lose its identity between the two writes. The carried repeat
// still counts in its burst's record; only the new denial is lost, and
// logged.
func TestACarriedCountOutlivesTheNextDenial(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)
		log.Reset()

		release := e.store.hold()
		d.deny("b-1", d.list)
		d.refused("b-1a", d.list)
		e.pass(burstWindow)
		d.refused("b-2", d.list)
		e.store.onCommit(func(s *memState) { revoke(s, d.agent.Client) })
		release()
		synctest.Wait()
		e.pass(burstWindow)
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, []denialRow{{"codex-personal", "clients.list", "b-1", 2, nil}})
		c.Assert(strings.Count(log.String(), "no longer holds"), qt.Equals, 1)
		c.Assert(log.String(), qt.Matches, `(?s).*level=WARN msg="refused a command to a client whose identity no longer holds" `+
			`request_id=b-2 command=clients.list client_id=`+d.agent.Client.String()+` reason=owner_only target_kind="" denials=1\n.*`)
	})
}

// TestRepeatsOnAnotherTargetCountWithoutATarget has a slow writer carry
// a burst's repeats into the write of the next burst's first denial. A
// repeat that names another target than its burst's first denial counts
// in the run without a target, never in the record of a target it did
// not name, even when the next burst's first denial names its target. A
// repeat on the target of its burst's first denial counts in that
// denial's record, not in the next one's.
func TestRepeatsOnAnotherTargetCountWithoutATarget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		t1, t2 := e.create("T1").Task(), e.create("T2").Task()
		_, tok := e.register("codex-personal", domain.ScopeRead)
		d := denier{e: e, agent: e.login("codex-personal", tok)}
		start := len(e.store.snapshot().audits)

		d.deny("b-1", d.archive(t1.ID()))
		release := e.store.hold()
		d.deny("b-2", d.archive(t2.ID()))
		d.refused("b-2a", d.archive(t1.ID()))
		d.refused("b-2x", d.archive(t2.ID()))
		e.pass(burstWindow)
		d.refused("b-3", d.archive(t1.ID()))
		release()
		synctest.Wait()
		e.pass(burstWindow)
		c.Assert(denialRows(e.store.snapshot().audits[start:]), qt.DeepEquals, []denialRow{
			{"codex-personal", "tasks.archive", "b-1", 2, []application.AuditEntry{taskEntry(t1.ID())}},
			{"codex-personal", "tasks.archive", "b-2", 2, []application.AuditEntry{taskEntry(t2.ID())}},
			{"codex-personal", "tasks.archive", "b-2a", 1, nil},
		})
	})
}

// TestDenialAuditFailureKeepsTheDenial checks that a denial whose audit
// record cannot be written still reaches the caller as a denial, and that
// the failure is logged with the request, the client, the reason and the
// kind of the target the command named.
func TestDenialAuditFailureKeepsTheDenial(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		run     func(d denier, task domain.TaskID) func(ctx context.Context) error
		log     string
	}{{
		name: "a missing scope",
		run:  func(d denier, _ domain.TaskID) func(ctx context.Context) error { return d.create },
		log:  `command=tasks.create client_id=%s reason=missing_scope target_kind=""`,
	}, {
		name: "a task command of the owner",
		run:  func(d denier, task domain.TaskID) func(ctx context.Context) error { return d.archive(task) },
		log:  `command=tasks.archive client_id=%s reason=owner_only target_kind=task`,
	}, {
		name: "a client command",
		run:  func(d denier, _ domain.TaskID) func(ctx context.Context) error { return d.register("claude-personal") },
		log:  `command=clients.register client_id=%s reason=owner_only target_kind=mcp_client_name`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				var log bytes.Buffer
				e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
				errDiskFull := errors.New("disk full")
				task := e.create("Shared").Task()
				_, tok := e.register("codex-personal", domain.ScopeRead)
				d := denier{e: e, agent: e.login("codex-personal", tok)}
				before := e.store.snapshot()

				e.store.fail = errDiskFull
				err := tc.run(d, task.ID())(application.WithRequestID(t.Context(), "b-9"))
				c.Assert(err, qt.ErrorIs, application.ErrForbidden)
				c.Assert(err, qt.Not(qt.ErrorIs), errDiskFull)
				synctest.Wait()
				e.store.fail = nil
				c.Assert(gocmp.Equal(e.store.snapshot(), before, cmpState...), qt.IsTrue)
				c.Assert(log.String(), qt.Matches, `(?s).*level=ERROR msg="write the audit record of a denied command" request_id=b-9 `+
					fmt.Sprintf(tc.log, d.agent.Client)+` denials=1 error=.*disk full.*`)
			})
		})
	}
}

// TestAFailedTargetLookupRecordsNoDenial checks that a store error while
// the denial's transaction looks up its target, other than a target the
// store does not have, fails the audit write: nothing is recorded, not
// even a denial without a target, the failure is logged, and the caller
// still gets the denial.
func TestAFailedTargetLookupRecordsNoDenial(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		run  func(d denier, task domain.TaskID) func(ctx context.Context) error
		log  string
	}{{
		name: "a task",
		run:  func(d denier, task domain.TaskID) func(ctx context.Context) error { return d.archive(task) },
		log:  `command=tasks.archive client_id=%s reason=owner_only target_kind=task`,
	}, {
		name: "a client name",
		run:  func(d denier, _ domain.TaskID) func(ctx context.Context) error { return d.rotate("codex-personal") },
		log:  `command=clients.rotate client_id=%s reason=owner_only target_kind=mcp_client_name`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				var log bytes.Buffer
				e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
				errIO := errors.New("disk I/O error")
				task := e.create("Shared").Task()
				_, tok := e.register("codex-personal", domain.ScopeRead)
				d := denier{e: e, agent: e.login("codex-personal", tok)}
				before := e.store.snapshot()

				e.store.lookup = errIO
				err := tc.run(d, task.ID())(application.WithRequestID(t.Context(), "b-9"))
				synctest.Wait()
				e.store.lookup = nil
				c.Assert(err, qt.ErrorIs, application.ErrForbidden)
				c.Assert(err, qt.Not(qt.ErrorIs), errIO)
				c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before,
					qt.Commentf("a failed lookup records no denial, not even one without a target"))
				c.Assert(log.String(), qt.Matches, `(?s).*level=ERROR msg="write the audit record of a denied command" request_id=b-9 `+
					fmt.Sprintf(tc.log, d.agent.Client)+` denials=1 error=.*disk I/O error.*`)
			})
		})
	}
}

// TestADenialNeedsTheBoundWorkspace checks that a denial is not recorded
// when the principal of the MCP client is a member of more than one
// workspace, so the workspace the client is bound to is unknown: the
// caller still gets the denial, and the failure is logged.
func TestADenialNeedsTheBoundWorkspace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		var log bytes.Buffer
		e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
		_, tok := e.register("codex-personal", domain.ScopeRead)
		agent := e.login("codex-personal", tok)
		e.store.addMember(e.workspace(), e.actor.Principal)
		before := e.store.snapshot()

		_, err := e.svc.ListClients(application.WithRequestID(t.Context(), "b-1"), agent)
		c.Assert(err, qt.ErrorIs, application.ErrForbidden)
		synctest.Wait()
		c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)
		c.Assert(log.String(), qt.Matches, `(?s).*level=ERROR msg="write the audit record of a denied command" request_id=b-1 `+
			`command=clients.list client_id=`+agent.Client.String()+` reason=owner_only target_kind="" denials=1 `+
			`error="the principal of the MCP client is not a member of exactly one workspace"\n.*`)
	})
}
