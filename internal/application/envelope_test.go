package application_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"
	gocmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// cmpAudit compares audit records without their generated IDs, which
// distinctIDs checks.
var cmpAudit = []gocmp.Option{cmpDomain, cmpopts.IgnoreFields(application.AuditRecord{}, "ID")}

func distinctIDs(c *qt.C, records []application.AuditRecord) {
	c.Helper()
	seen := map[domain.AuditID]bool{}
	for i := range records {
		id := records[i].ID
		c.Assert(id.IsZero(), qt.IsFalse)
		c.Assert(seen[id], qt.IsFalse, qt.Commentf("audit ID %s twice", id))
		seen[id] = true
	}
}

// TestAcceptedCommandsWriteTheEnvelope runs an applied, an unchanged and a
// replayed command and checks the change records and audit records each
// one leaves. Each command reads the clock once, so its task, its change
// records and its audit record carry one time.
func TestAcceptedCommandsWriteTheEnvelope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.actor.LocalClient = "taskline-cli"
	request := func(id string) context.Context { return application.WithRequestID(t.Context(), id) }

	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Envelope", Details: "Private details"}
	created, err := e.svc.CreateTask(request("b00t-1"), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	task := created.Task()
	id := task.ID().String()
	done := application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 1}
	completed, err := e.svc.CompleteTask(request("b00t-2"), e.actor, done)
	c.Assert(err, qt.IsNil)
	again := application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 2}
	unchanged, err := e.svc.CompleteTask(request("b00t-3"), e.actor, again)
	c.Assert(err, qt.IsNil)
	c.Assert(unchanged.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(unchanged.CommitSeq, qt.Equals, int64(2), qt.Commentf("an unchanged command advances no sequence"))
	c.Assert(unchanged.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: id, Revision: 2}})

	state := e.store.snapshot()
	createdAt, completedAt := created.Task().Record().UpdatedAt, completed.Task().Record().UpdatedAt
	c.Assert(state.changes, qt.CmpEquals(cmpDomain), []application.ChangeRecord{
		{Workspace: e.ws, Seq: 1, Kind: "task", ID: id, Revision: 1, Op: application.ChangeChanged, CommittedAt: createdAt},
		{Workspace: e.ws, Seq: 2, Kind: "task", ID: id, Revision: 2, Op: application.ChangeChanged, CommittedAt: completedAt},
	})
	local := application.AuditRecord{
		Workspace: e.ws, Actor: e.actor.Principal, ClientKind: application.ClientLocal, ClientName: "taskline-cli",
		Version: version, BuildID: buildID, RepeatCount: 1,
	}
	audit := func(seq int64, command string, outcome application.Outcome, key domain.IdempotencyKey,
		entry application.AuditEntry, at time.Time, request string,
	) application.AuditRecord {
		r := local
		r.CommitSeq, r.CommandType, r.Outcome, r.Key, r.Affected, r.CreatedAt, r.LastSeenAt, r.RequestID = seq, command, outcome,
			key, []application.AuditEntry{entry}, at, at, request
		return r
	}
	unchangedAudit := audit(2, "tasks.complete", application.OutcomeUnchanged, again.Key, application.AuditEntry{
		Kind: "task", ID: id, Before: 2, After: 2,
	}, state.audits[2].CreatedAt, "b00t-3")
	unchangedAudit.Reason = application.ReasonUnchanged
	c.Assert(state.audits, qt.CmpEquals(cmpAudit...), []application.AuditRecord{
		audit(1, "tasks.create", application.OutcomeApplied, cmd.Key, application.AuditEntry{
			Kind: "task", ID: id, After: 1, Fields: []string{
				"title", "details", "status", "urgency", "activation_seq", "sort_key", "organization_assignment",
			},
		}, createdAt, "b00t-1"),
		audit(2, "tasks.complete", application.OutcomeApplied, done.Key, application.AuditEntry{
			Kind: "task", ID: id, Before: 1, After: 2, Fields: []string{"status", "completed_at"},
		}, completedAt, "b00t-2"),
		unchangedAudit,
	})
	distinctIDs(c, state.audits)
	c.Assert(state.audits[2].CreatedAt.After(state.audits[1].CreatedAt), qt.IsTrue)
	c.Assert(state.effects, qt.HasLen, 0)

	replayed, err := e.svc.CompleteTask(t.Context(), e.actor, done)
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Replayed, qt.IsTrue)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), state, qt.Commentf("a replay writes no change and no audit record"))
}

// TestRefusedCommandsWriteNoEnvelope checks that a command the service
// refuses, or whose transaction fails after its writes, leaves no change,
// audit or receipt.
func TestRefusedCommandsWriteNoEnvelope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Once").Task()
	before := e.store.snapshot()

	_, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 7,
	})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)

	boom := errors.New("disk full")
	e.store.fail = boom
	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before, qt.Commentf("the envelope rolls back with the change"))
}

// laterFails is an ID source whose draws after the given ones fail or are
// not version 4. A new task draws its ID, then the ID of its creation
// edge, then the audit ID.
type laterFails struct {
	given []uuid.UUID
	next  func() (uuid.UUID, error)
	drawn int
}

func (s *laterFails) NewUUID() (uuid.UUID, error) {
	s.drawn++
	if s.drawn <= len(s.given) {
		return s.given[s.drawn-1], nil
	}
	return s.next()
}

func TestIDFailuresRollTheCommandBack(t *testing.T) {
	t.Parallel()
	noEntropy := func() (uuid.UUID, error) { return uuid.Nil(), errors.New("entropy exhausted") }
	v7 := func() (uuid.UUID, error) { return uuid.NewV7(), nil }
	tests := []struct {
		name  string
		good  int
		next  func() (uuid.UUID, error)
		check func(*qt.C, error)
	}{
		{"no entropy for the audit ID", 2, noEntropy, func(c *qt.C, err error) {
			c.Assert(err, qt.ErrorMatches, "generate an audit record ID: entropy exhausted")
		}},
		{"an audit ID not of version 4", 2, v7, func(c *qt.C, err error) {
			c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
			c.Assert(err, qt.ErrorMatches, "generate an audit record ID: .*")
		}},
		{"no entropy for the edge ID", 1, noEntropy, func(c *qt.C, err error) {
			c.Assert(err, qt.ErrorMatches, "generate a provenance edge ID: entropy exhausted")
		}},
		{"an edge ID not of version 4", 1, v7, func(c *qt.C, err error) {
			c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
			c.Assert(err, qt.ErrorMatches, "generate a provenance edge ID: .*")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)
			src := &laterFails{next: tc.next}
			for range tc.good {
				src.given = append(src.given, e.uuid())
			}
			svc := application.New(application.Config{Store: e.store, Clock: e.clock, IDs: src, Lineage: lineage})

			_, err := svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "x"})
			tc.check(c, err)
			c.Assert(src.drawn, qt.Equals, tc.good+1, qt.Commentf("the task ID, the edge ID, then the audit ID"))
			state := e.store.snapshot()
			c.Assert([]int{len(state.tasks), len(state.receipts), len(state.changes), len(state.audits), len(state.edges)},
				qt.DeepEquals, []int{0, 0, 0, 0, 0})
		})
	}
}

// TestCommandsThroughAnMCPClientAuditTheClient checks that an MCP client's
// command is audited under the client's registered name, whatever the
// local program says.
func TestCommandsThroughAnMCPClientAuditTheClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	client, tok := e.register("codex-personal", 0)
	actor := e.login("codex-personal", tok)
	actor.LocalClient = "taskline-mcp"

	res, err := e.createAs(actor, "Through the bridge")
	c.Assert(err, qt.IsNil)
	state := e.store.snapshot()
	last := state.audits[len(state.audits)-1]
	c.Assert(last.CommandType, qt.Equals, "tasks.create")
	c.Assert([]any{last.ClientKind, last.Client, last.ClientName}, qt.CmpEquals(cmpDomain),
		[]any{application.ClientMCP, client.ID, "codex-personal"})
	c.Assert(last.Affected[0].ID, qt.Equals, res.Task().ID().String())
}

// TestClientCommandsAreAudited checks the audit record of each MCP client
// command: outside any workspace, with the client and the names of the
// fields that changed.
func TestClientCommandsAreAudited(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.actor.LocalClient = "taskline-cli"

	client, _ := e.register("claude-personal", 0)
	_, err := e.svc.SetClientScopes(t.Context(), e.actor, "claude-personal", domain.DefaultScopes)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "claude-personal", domain.ScopeRead)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RotateClient(t.Context(), e.actor, "claude-personal")
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RevokeClient(t.Context(), e.actor, "claude-personal")
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "x y"})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)

	audit := func(command string, outcome application.Outcome, fields ...string) application.AuditRecord {
		r := application.AuditRecord{
			CommandType: command, Outcome: outcome, Actor: e.actor.Principal, ClientKind: application.ClientLocal,
			ClientName: "taskline-cli", Affected: []application.AuditEntry{{Kind: "mcp_client", ID: client.ID.String(), Fields: fields}},
			Version: version, BuildID: buildID, RepeatCount: 1,
		}
		if outcome == application.OutcomeUnchanged {
			r.Reason = application.ReasonUnchanged
		}
		return r
	}
	state := e.store.snapshot()
	c.Assert(state.audits, qt.CmpEquals(append(cmpAudit, cmpopts.IgnoreFields(application.AuditRecord{}, "CreatedAt", "LastSeenAt"))...),
		[]application.AuditRecord{
			audit("clients.register", application.OutcomeApplied, "name", "scopes", "token"),
			audit("clients.set_scopes", application.OutcomeUnchanged),
			audit("clients.set_scopes", application.OutcomeApplied, "scopes"),
			audit("clients.rotate", application.OutcomeApplied, "token"),
			audit("clients.revoke", application.OutcomeApplied, "state", "token"),
		})
	distinctIDs(c, state.audits)
	for i, r := range state.audits {
		c.Assert(r.CreatedAt.IsZero(), qt.IsFalse, qt.Commentf("record %d", i))
		c.Assert(r.LastSeenAt, qt.Equals, r.CreatedAt, qt.Commentf("record %d", i))
	}
	revoked, err := e.store.snapshot().clients[client.ID], error(nil)
	c.Assert(err, qt.IsNil)
	c.Assert(state.audits[4].CreatedAt, qt.Equals, revoked.RevokedAt, qt.Commentf("one time per command"))
	c.Assert(state.changes, qt.HasLen, 0, qt.Commentf("client commands are outside the change feed"))
}

func TestRefusedClientCommandsAreNotAudited(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("claude-personal", 0)
	before := len(e.store.snapshot().audits)

	_, err := e.svc.RegisterClient(t.Context(), e.actor, application.RegisterClient{Name: "claude-personal"})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.RotateClient(t.Context(), e.actor, "missing")
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.RevokeClient(t.Context(), e.actor, "missing")
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.SetClientScopes(t.Context(), e.actor, "missing", domain.ScopeRead)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(e.store.snapshot().audits, qt.HasLen, before)
}

// TestTaskResult reads the task a result carries, and the zero Task when
// it carries none.
func TestTaskResult(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Carried").Task()
	c.Assert(application.MutationResult{Entity: application.TaskEntity{Task: task}}.Task(), qt.Equals, task)
	c.Assert(application.MutationResult{}.Task(), qt.Equals, domain.Task{})
}

// TestReceiptsDecodeByCommandType checks that a stored result decodes by
// the receipt's command type: every task command stores a task, and a
// command type this build does not know has no result it can replay. The
// command types come from the registry the store decodes by, and the
// registry must hold the creation, the edit and the command of every
// lifecycle action.
func TestReceiptsDecodeByCommandType(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.create("Stored")
	var stored application.Receipt
	for _, r := range e.store.snapshot().receipts {
		stored = r
	}
	tasks := []string{
		application.CommandCreateTask, application.CommandUpdateTask,
		application.CommandSnoozeTask, application.CommandEndSnooze, application.CommandAcknowledgeReminder,
		application.CommandCreateReminder, application.CommandUpdateReminder, application.CommandDeleteReminder,
	}
	for _, a := range domain.Actions() {
		tasks = append(tasks, "tasks."+string(a))
	}
	want := slices.Concat(tasks, []string{
		application.CommandCreateOrganization, application.CommandRenameOrganization, application.CommandUpdateOrganization,
		application.CommandAssignTaskOrganization,
		application.CommandCreateGroup, application.CommandUpdateGroup, application.CommandMoveGroup,
		application.CommandArchiveGroup, application.CommandUnarchiveGroup,
		application.CommandMoveTask, application.CommandDeleteGroup,
		application.CommandMergeTasks, application.CommandSplitTasks,
		application.CommandParkContext, application.CommandResumeContext, application.CommandRecordContextItem,
		application.CommandSetReview, application.CommandResolveReview, application.CommandMarkContextSeen,
		application.CommandContextFeedback, application.CommandSetAttention, application.CommandSetAssistance,
		application.CommandCreateContact, application.CommandUpdateContact, application.CommandDeleteContact,
		application.CommandAddTaskLink, application.CommandUpdateTaskLink, application.CommandRemoveTaskLink,
		application.CommandAddTaskContact, application.CommandRemoveTaskContact,
		application.CommandAddCredential, application.CommandReplaceCredentialSecret, application.CommandPauseCredential,
		application.CommandResumeCredential, application.CommandDisableCredential, application.CommandEnableCredential,
		application.CommandRetryCredential, application.CommandDeleteCredential, application.CommandSetCredentialBudget,
		application.CommandAcceptProposal, application.CommandAttachProposal, application.CommandDismissProposal,
		application.CommandAssociateProposals, application.CommandSeparateProposal,
		application.CommandAddChannel, application.CommandUpdateChannel, application.CommandPauseChannel,
		application.CommandResumeChannel, application.CommandRemoveChannel, application.CommandUnpairChannel,
		application.CommandSetSourceSchedule, application.CommandRefreshSource, application.CommandAddSource,
		application.CommandDefineFlow, application.CommandShadowFlow, application.CommandActivateFlow,
	})
	slices.Sort(want)
	c.Assert(application.ResultCommandTypes(), qt.DeepEquals, want)
	for _, command := range tasks {
		stored.CommandType = command
		c.Assert(application.CheckReceipt(stored), qt.IsNil, qt.Commentf("%s", command))
	}
	stored.CommandType = "unknown.command"
	err := application.CheckReceipt(stored)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
	c.Assert(err, qt.ErrorMatches, `decode the receipt result: no result is stored for command type "unknown.command"`)
	stored.Result = nil
	c.Assert(application.CheckReceipt(stored), qt.IsNil, qt.Commentf("a pruned result is not decoded"))
}

func TestAReceiptOfAnUnknownCommandDoesNotReplay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Original"}
	_, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	e.store.mu.Lock()
	for k, r := range e.store.state.receipts {
		r.CommandType = "unknown.command"
		e.store.state.receipts[k] = r
	}
	e.store.mu.Unlock()

	_, err = e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
}

func TestEffectValidate(t *testing.T) {
	t.Parallel()
	valid := func(c *qt.C) application.Effect {
		c.Helper()
		e := newEnv(c)
		id, err := domain.EffectIDFrom(e.uuid())
		c.Assert(err, qt.IsNil)
		return application.Effect{
			ID: id, Workspace: e.ws, Kind: "notify.task_due", DedupeKey: "k", Payload: []byte(`{"task_id":"x"}`),
			CreatedAt: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
		}
	}
	tests := []struct {
		name   string
		change func(*application.Effect)
		msg    string
	}{
		{"valid", func(*application.Effect) {}, ""},
		{"longest kind", func(e *application.Effect) { e.Kind = "a1_." + strings.Repeat("z", 60) }, ""},
		{"longest dedupe key", func(e *application.Effect) { e.DedupeKey = strings.Repeat("ж", 200) }, ""},
		{"empty payload object", func(e *application.Effect) { e.Payload = []byte(` {} `) }, ""},
		{"no ID", func(e *application.Effect) { e.ID = domain.EffectID{} }, "invalid effect: the ID is missing"},
		{"no workspace", func(e *application.Effect) { e.Workspace = domain.WorkspaceID{} }, "invalid effect: the workspace ID is missing"},
		{"no time", func(e *application.Effect) { e.CreatedAt = time.Time{} }, "invalid effect: the creation time is missing"},
		{"empty kind", func(e *application.Effect) { e.Kind = "" }, `invalid effect: the kind "" must be 1 to 64 .*`},
		{"long kind", func(e *application.Effect) { e.Kind = strings.Repeat("z", 65) }, `invalid effect: the kind "z+" must be 1 to 64 .*`},
		{"uppercase kind", func(e *application.Effect) { e.Kind = "Notify" }, `invalid effect: the kind "Notify" .*`},
		{"kind with a dash", func(e *application.Effect) { e.Kind = "a-b" }, `invalid effect: the kind "a-b" .*`},
		{"empty dedupe key", func(e *application.Effect) { e.DedupeKey = "" }, "invalid effect: the dedupe key must be .*"},
		{"long dedupe key", func(e *application.Effect) { e.DedupeKey = strings.Repeat("ж", 201) }, "invalid effect: the dedupe key must be .*"},
		{"invalid dedupe key", func(e *application.Effect) { e.DedupeKey = "\xff" }, "invalid effect: the dedupe key must be .*"},
		{"array payload", func(e *application.Effect) { e.Payload = []byte(`[]`) }, "invalid effect: the payload must be a JSON object"},
		{"null payload", func(e *application.Effect) { e.Payload = []byte(`null`) }, "invalid effect: the payload must be a JSON object"},
		{"broken payload", func(e *application.Effect) { e.Payload = []byte(`{`) }, "invalid effect: the payload must be a JSON object"},
		{"no payload", func(e *application.Effect) { e.Payload = nil }, "invalid effect: the payload must be a JSON object"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := valid(c)
			tc.change(&e)
			err := e.Validate()
			if tc.msg == "" {
				c.Assert(err, qt.IsNil)
				return
			}
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

// TestEffectsCommitWithTheChange queues effects from inside a command's
// transaction and checks that one exists exactly when the change does, that
// a repeated dedupe key is not queued again, and that an effect for another
// workspace is refused with the command.
func TestEffectsCommitWithTheChange(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	effect := func(ws domain.WorkspaceID, dedupe string) application.Effect {
		id, err := domain.EffectIDFrom(e.uuid())
		c.Assert(err, qt.IsNil)
		return application.Effect{
			ID: id, Workspace: ws, Kind: "notify.task_due", DedupeKey: dedupe, Payload: []byte(`{}`), CreatedAt: e.clock.Now(),
		}
	}
	var queued []bool
	create := func(title string, effects ...application.Effect) error {
		_, err := e.svc.CreateTaskThen(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: title},
			func(ctx context.Context, tx application.Tx) error {
				for _, ef := range effects {
					q, err := tx.EnqueueEffect(ctx, ef)
					if err != nil {
						return err
					}
					queued = append(queued, q)
				}
				return nil
			})
		return err
	}
	counts := func() []int {
		state := e.store.snapshot()
		return []int{len(state.tasks), len(state.effects), len(state.receipts), len(state.audits)}
	}

	e.store.fail = errors.New("disk full")
	c.Assert(create("Rolled back", effect(e.ws, "once")), qt.ErrorMatches, "disk full")
	c.Assert(counts(), qt.DeepEquals, []int{0, 0, 0, 0})

	once := effect(e.ws, "once")
	c.Assert(create("Committed", once), qt.IsNil)
	state := e.store.snapshot()
	c.Assert(counts(), qt.DeepEquals, []int{1, 1, 1, 1})
	c.Assert(state.effects[0], qt.CmpEquals(cmpDomain), once)

	c.Assert(create("Twice", effect(e.ws, "once"), effect(e.ws, "other")), qt.IsNil,
		qt.Commentf("an effect whose dedupe key is queued is not an error"))
	c.Assert(counts(), qt.DeepEquals, []int{2, 2, 2, 2}, qt.Commentf("the command commits with the new effect only"))
	c.Assert(queued, qt.DeepEquals, []bool{true, true, false, true},
		qt.Commentf("the first attempt was rolled back with its command"))

	before := e.store.snapshot()
	err := create("Elsewhere", effect(e.ws, "fine"), effect(e.workspace(), "astray"))
	c.Assert(err, qt.ErrorMatches, `invalid effect: the effect is for workspace .*, not the command's workspace `+e.ws.String())
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before, qt.Commentf("the command is refused with every effect"))
}
