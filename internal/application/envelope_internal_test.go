package application

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/domain"
)

// TestChangesOfDerivedInvalidations checks the change records of a command
// with derived invalidations. It is white-box because no command of this
// build reports one: they arrive with groups and organizations (P1-02), so
// the exported API cannot produce them yet.
func TestChangesOfDerivedInvalidations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, err := domain.ParseWorkspaceID("6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b")
	c.Assert(err, qt.IsNil)
	at := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	const (
		changed   = "bbbbbbbb-0000-4000-8000-000000000001"
		untouched = "bbbbbbbb-0000-4000-8000-000000000002"
		derived   = "bbbbbbbb-0000-4000-8000-000000000003"
	)

	got := changesOf(ws, applied{
		touched: []AuditEntry{
			{Kind: KindTask, ID: changed, Before: 3, After: 4, Fields: []string{"title"}},
			{Kind: KindTask, ID: untouched, Before: 2, After: 2},
		},
		derived: []Affected{{Kind: KindTask, ID: derived, Revision: 9}},
	}, at)
	c.Assert(got, qt.CmpEquals(cmpopts.EquateComparable(domain.WorkspaceID{})), []ChangeRecord{
		{Workspace: ws, Kind: KindTask, ID: changed, Revision: 4, Op: ChangeChanged, CommittedAt: at},
		{Workspace: ws, Kind: KindTask, ID: derived, Revision: 9, Op: ChangeDerived, CommittedAt: at},
	}, qt.Commentf("the entity left as it was has no record; the derived one has its unchanged revision"))

	c.Assert(changesOf(ws, applied{derived: []Affected{{Kind: KindTask, ID: derived, Revision: 9}}}, at), qt.HasLen, 1,
		qt.Commentf("a derived invalidation alone is a change, so the command is applied"))
}

// TestReceiptsThatWouldNotReplayAreNotSaved is white-box: every command of
// this build stores a result its command type decodes, so the check that
// refuses any other cannot fail through the exported API. A command type
// missing from the registry, or a result that does not decode by it, is a
// bug in this build and fails the command instead of saving a receipt a
// replay cannot read.
func TestReceiptsThatWouldNotReplayAreNotSaved(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, err := domain.ParseWorkspaceID("6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b")
	c.Assert(err, qt.IsNil)
	id, err := domain.ParseTaskID("bbbbbbbb-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	by, err := domain.ParsePrincipalID("cccccccc-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	task, err := domain.CreateTask(domain.NewTask{
		ID: id, WorkspaceID: ws, Title: "Stored", At: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC), By: by,
	})
	c.Assert(err, qt.IsNil)

	b, err := encodeResult(CommandCreateTask, TaskEntity{Task: task})
	c.Assert(err, qt.IsNil)
	back, err := decodeResult(CommandCreateTask, b)
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.CmpEquals(cmpopts.EquateComparable(domain.Task{}, domain.OrganizationID{})), Entity(TaskEntity{Task: task}))

	_, err = encodeResult("reminders.create", TaskEntity{Task: task})
	c.Assert(err, qt.ErrorMatches, `the receipt result of reminders.create would not replay: decode the receipt result: `+
		`no result is stored for command type "reminders.create"`)
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrCorruptRecord, qt.Commentf("the bug is in this build, not in the store"))
}
