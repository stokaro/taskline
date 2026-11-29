package application_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

var prague = domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"}

// TestCreateTaskWithADeadline creates a task due on a date; its stored
// result replays with the deadline and the overdue instant computed when
// it was set.
func TestCreateTaskWithADeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	in := prague
	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Due", Deadline: &in}
	res, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	d := res.Task().Deadline()
	c.Assert(d.Kind(), qt.Equals, domain.DeadlineDate)
	c.Assert(d.OverdueAt(), qt.Equals, time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC))
	again, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task(), qt.Equals, res.Task())
	c.Assert(e.store.snapshot().audits[0].Affected[0].Fields, qt.Contains, "deadline")
}

// TestCreateTaskReportsEveryInvalidField: an invalid deadline is reported
// with the other invalid fields, and nothing is stored.
func TestCreateTaskReportsEveryInvalidField(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	before := e.store.snapshot()
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Title: " ",
		Deadline: &domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-10-25T02:30", TimeZone: "Europe/Prague"},
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	got := map[string]string{}
	var candidates []time.Time
	var joined interface{ Unwrap() []error }
	c.Assert(errors.As(err, &joined), qt.IsTrue)
	for _, e := range joined.Unwrap() {
		fe, ok := errors.AsType[*domain.FieldError](e)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%v", e))
		got[fe.Field] = fe.Reason
		candidates = append(candidates, fe.Candidates...)
	}
	c.Assert(got, qt.DeepEquals, map[string]string{"title": domain.ReasonRequired, "deadline.local": domain.ReasonAmbiguousTime})
	c.Assert(candidates, qt.HasLen, 2)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)
}

// TestDeadlinesNeedAZoneDatabase: a service without one refuses a date or
// datetime deadline as a failure of its own, not of the request, and still
// takes a task without a deadline or with kind none.
func TestDeadlinesNeedAZoneDatabase(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	svc := application.New(application.Config{Store: e.store, Clock: e.clock, IDs: ids.NewSequence("no zones"), Lineage: lineage})
	in := prague
	_, err := svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "Due", Deadline: &in})
	c.Assert(err, qt.ErrorMatches, "no time zone database is configured")
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation)
	_, err = svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: " ", Deadline: &in})
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation, qt.Commentf("the failure of the service wins over the request's"))
	none := domain.DeadlineInput{Kind: domain.DeadlineNone}
	res, err := svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "Undated", Deadline: &none})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Task().Deadline(), qt.Equals, domain.Deadline{})
	_, err = svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: res.Task().ID(), ExpectedRevision: 1, Patch: domain.TaskPatch{Deadline: domain.Set(prague)},
	})
	c.Assert(err, qt.ErrorMatches, "no time zone database is configured")
}

// TestUpdateDeadline sets, keeps and removes a deadline through the
// service; the same deadline again is unchanged.
func TestUpdateDeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	id := e.create("Dated").Task().ID()
	res, err := e.update(e.key(), id, 1, domain.TaskPatch{Deadline: domain.Set(prague)})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	audits := e.store.snapshot().audits
	c.Assert(audits[len(audits)-1].Affected[0].Fields, qt.DeepEquals, []string{"deadline"})
	same, err := e.update(e.key(), id, 2, domain.TaskPatch{Deadline: domain.Set(prague), Title: domain.Set("Dated")})
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
	cleared, err := e.update(e.key(), id, 2, domain.TaskPatch{Deadline: domain.Clear[domain.DeadlineInput]()})
	c.Assert(err, qt.IsNil)
	c.Assert(cleared.Task().Deadline(), qt.Equals, domain.Deadline{})
	c.Assert(cleared.Task().Revision(), qt.Equals, domain.Revision(3))
}

// TestDeadlineRequestHashes pins the canonical form a deadline hashes in,
// on create and on update: the members the client sent, and null for a
// cleared deadline. A create without a deadline hashes as before
// ([TestCreateKeepsItsRequestHash]).
func TestDeadlineRequestHashes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	hashOf := func(key domain.IdempotencyKey) string {
		return e.store.snapshot().receipts[application.ReceiptKey{Lineage: lineage, Actor: e.actor.Principal, Key: key}].RequestHash
	}
	sum := func(canonical string) string {
		s := sha256.Sum256([]byte(canonical))
		return hex.EncodeToString(s[:])
	}
	id, key := e.taskID(), e.key()
	in := domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-04T14:30", TimeZone: "Asia/Kolkata"}
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: key, ID: id, Title: "Hashed", Deadline: &in})
	c.Assert(err, qt.IsNil)
	c.Assert(hashOf(key), qt.Equals, sum(`{"command":"tasks.create","version":1,"workspace_id":"`+e.ws.String()+`","args":{"id":"`+
		id.String()+`","title":"Hashed","excerpt":"","details":"","urgency":"",`+
		`"deadline":{"kind":"datetime","local":"2026-12-04T14:30","time_zone":"Asia/Kolkata"}}}`))

	for i, tc := range []struct {
		patch domain.Patch[domain.DeadlineInput]
		args  string
	}{
		{domain.Set(prague), `"deadline":{"kind":"date","date":"2026-12-04","time_zone":"Europe/Prague"}`},
		{domain.Clear[domain.DeadlineInput](), `"deadline":null`},
	} {
		updateKey := e.key()
		_, err = e.update(updateKey, id, domain.Revision(i+1), domain.TaskPatch{Deadline: tc.patch})
		c.Assert(err, qt.IsNil)
		c.Assert(hashOf(updateKey), qt.Equals, sum(`{"command":"tasks.update","version":1,"workspace_id":"`+e.ws.String()+
			`","args":{"id":"`+id.String()+`","expected_revision":`+strconv.Itoa(i+1)+`,`+tc.args+`}}`), qt.Commentf("%s", tc.args))
	}

	// A key names one deadline: another one, or none, is another request.
	key = e.key()
	_, err = e.update(key, id, 3, domain.TaskPatch{Deadline: domain.Set(prague)})
	c.Assert(err, qt.IsNil)
	for _, p := range []domain.Patch[domain.DeadlineInput]{
		domain.Clear[domain.DeadlineInput](),
		domain.Set(domain.DeadlineInput{Kind: domain.DeadlineNone}),
		domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Asia/Kolkata"}),
		{},
	} {
		_, conflict := e.update(key, id, 3, domain.TaskPatch{Deadline: p})
		c.Assert(conflict, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("%+v", p))
	}
}
