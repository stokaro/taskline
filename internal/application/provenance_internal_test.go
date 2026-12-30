package application

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// TestEveryCommandHasAProvenanceRule is white-box because the rules are a
// decision of the commit step that the exported API shows only through
// their effects, one command at a time. It enumerates the command types
// whose results the envelope stores, the same list a replay decodes by,
// and the reconciliations of deadlines and reminders, the purge of
// deleted tasks and the commit of a source page, which commit as the
// system. Each
// must have exactly one rule: a rule that records nothing says why, a rule
// of overrides names the fields it records, by the names an override
// takes, and the other kinds name neither. A rule for a command type the
// build does not have fails too.
func TestEveryCommandHasAProvenanceRule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	commands := append(slices.Sorted(maps.Keys(receiptResults())), CommandReconcileDeadlines, CommandReconcileReminders,
		CommandPurgeDeleted, CommandCommitSourcePage)
	rules := provenanceRules()
	c.Assert(slices.Sorted(maps.Keys(rules)), qt.DeepEquals, slices.Sorted(slices.Values(commands)),
		qt.Commentf("a command type without a rule, or a rule without a command type"))
	for _, command := range commands {
		rule, err := provenanceRuleOf(command)
		c.Assert(err, qt.IsNil)
		switch rule.kind {
		case provenanceNone:
			c.Check(rule.why, qt.Not(qt.Equals), "", qt.Commentf("%s records nothing and must say why", command))
			c.Check(rule.fields, qt.IsNil, qt.Commentf("%s", command))
		case provenanceOverrides:
			c.Check(rule.fields, qt.Not(qt.HasLen), 0, qt.Commentf("%s", command))
			for _, f := range rule.fields {
				c.Check(slices.Contains(domain.OverrideFields(), f), qt.IsTrue, qt.Commentf("%s: %s", command, f))
			}
			c.Check(rule.why, qt.Equals, "", qt.Commentf("%s", command))
		case provenanceCreation, provenanceAssignment, provenanceMoves, provenanceAcceptance:
			c.Check(rule.fields, qt.IsNil, qt.Commentf("%s", command))
			c.Check(rule.why, qt.Equals, "", qt.Commentf("%s", command))
		default:
			c.Errorf("%s has the unknown provenance kind %d", command, rule.kind)
		}
	}
}

// TestUnclassifiedCommandsFailClosed is white-box for the reason of
// [TestEveryCommandHasAProvenanceRule]: every command type of this build
// has a rule, so only a missing one shows the refusal. Both commit paths
// refuse before they touch the transaction, which is nil here, and the
// system path also refuses a rule it would not write.
func TestUnclassifiedCommandsFailClosed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, err := provenanceRuleOf("tasks.unknown")
	c.Assert(err, qt.ErrorMatches, "the command type tasks.unknown has no provenance rule")

	s := &Service{}
	at := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	_, _, err = s.commit(t.Context(), nil, ReceiptKey{}, auditActor{}, mutation{command: "tasks.unknown"}, applied{}, at)
	c.Assert(err, qt.ErrorMatches, "the command type tasks.unknown has no provenance rule")
	_, err = s.commitSystem(t.Context(), nil, domain.PrincipalID{}, domain.WorkspaceID{}, "tasks.unknown", "", applied{}, at)
	c.Assert(err, qt.ErrorMatches, "the command type tasks.unknown has no provenance rule")
	_, err = s.commitSystem(t.Context(), nil, domain.PrincipalID{}, domain.WorkspaceID{}, CommandUpdateTask, "", applied{}, at)
	c.Assert(err, qt.ErrorMatches, "the system change tasks.update has a provenance rule that it does not write")
}

// oneID is an ID source that always gives the same UUID.
type oneID struct{ u uuid.UUID }

func (o oneID) NewUUID() (uuid.UUID, error) { return o.u, nil }

// TestProvenanceOfAnImpossibleChangeFails is white-box because the
// command layer builds provenance only from changes it has checked: no
// command reaches these refusals, and each is a bug of this build that
// must fail the command rather than record something wrong. A command
// that left no task, or did not list it as touched, fails; so do an edge
// whose input revision is after the task's, an override of a field that
// takes none, and a moved task whose entry names no task ID or whose
// override has no author.
func TestProvenanceOfAnImpossibleChangeFails(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	id, err := domain.ParseTaskID("7a5c0000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	ws, err := domain.ParseWorkspaceID("3b000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	by, err := domain.ParsePrincipalID("9c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	task, err := domain.CreateTask(domain.NewTask{ID: id, WorkspaceID: ws, Title: "Plan", At: at, By: by})
	c.Assert(err, qt.IsNil)

	_, _, err = touchedTask(applied{})
	c.Assert(err, qt.ErrorMatches, "a command that records provenance left no task")
	_, _, err = touchedTask(applied{entity: TaskEntity{Task: task}, touched: []AuditEntry{{Kind: KindGroup, ID: id.String()}}})
	c.Assert(err, qt.ErrorMatches, "the command did not list its task "+id.String()+" as touched")

	s := &Service{ids: oneID{uuid.MustParse("ed000000-0000-4000-8000-000000000001")}}
	p := provenanceWriter{s: s, task: task, author: domain.Author{Principal: by, Kind: domain.ClientLocal}, before: 2, at: at}
	err = p.edge(t.Context(), "", task.Organization())
	c.Assert(err, qt.ErrorMatches, "record the provenance of task "+id.String()+": .*do not make a contribution.*")
	err = p.override(t.Context(), "sort_key")
	c.Assert(err, qt.ErrorMatches, `record the sort_key override of task `+id.String()+`: .*"sort_key" takes no override.*`)

	moved := AuditEntry{Kind: KindTask, ID: "task-7", Before: 1, After: 2, Fields: []string{"group_id"}}
	err = recordMoves(t.Context(), nil, ws, p.author, []AuditEntry{moved}, at)
	c.Assert(err, qt.ErrorMatches, "record the provenance of task task-7: .*")
	moved.ID = id.String()
	err = recordMoves(t.Context(), nil, ws, domain.Author{Kind: domain.ClientLocal}, []AuditEntry{moved}, at)
	c.Assert(err, qt.ErrorMatches, "record the group_id override of task "+id.String()+": .*principal is missing.*")
}

// savedOverrides is a transaction that keeps the overrides saved through
// it. Any other call reaches the nil Tx and panics.
type savedOverrides struct {
	Tx
	saved []domain.FieldOverrideRecord
}

func (s *savedOverrides) SaveFieldOverride(_ context.Context, o domain.FieldOverride) error {
	s.saved = append(s.saved, o.Record())
	return nil
}

// TestMovesSaveTheGroupOfEachMovedTask is white-box because a group delete
// reorders the tasks of its destination only when the destination's sort
// keys run out, which takes far more tasks than a service test creates.
// Among the entries a command touched, only a task whose group changed
// gets an override, at its new revision: an entry of another kind, a task
// only reordered and a task left at its revision get none.
func TestMovesSaveTheGroupOfEachMovedTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	ws, err := domain.ParseWorkspaceID("3b000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	by, err := domain.ParsePrincipalID("9c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	moved, err := domain.ParseTaskID("7a5c0000-0000-4000-8000-000000000004")
	c.Assert(err, qt.IsNil)
	author := domain.Author{Principal: by, Kind: domain.ClientLocal, ClientName: "taskline-app"}
	touched := []AuditEntry{
		{Kind: KindGroup, ID: "7a5c0000-0000-4000-8000-000000000001", Before: 1, After: 2, Fields: []string{"group_id"}},
		{Kind: KindTask, ID: "7a5c0000-0000-4000-8000-000000000002", Before: 3, After: 4, Fields: []string{"sort_key"}},
		{Kind: KindTask, ID: "7a5c0000-0000-4000-8000-000000000003", Before: 5, After: 5, Fields: []string{"group_id"}},
		{Kind: KindTask, ID: moved.String(), Before: 6, After: 7, Fields: []string{"group_id", "sort_key"}},
	}
	tx := &savedOverrides{}
	c.Assert(recordMoves(t.Context(), tx, ws, author, touched, at), qt.IsNil)
	c.Assert(tx.saved, qt.HasLen, 1)
	c.Assert(tx.saved[0], qt.Equals, domain.FieldOverrideRecord{
		WorkspaceID: ws, TaskID: moved, Field: "group_id", Author: author, Revision: 7, At: at,
	})
}
