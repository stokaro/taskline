package local_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestUpdateMethod sends tasks.update with members absent, null and set,
// and checks the patch each becomes: absent keeps, null clears, a value
// sets.
func TestUpdateMethod(t *testing.T) {
	t.Parallel()
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":4`
	tests := []struct {
		name   string
		params string
		want   domain.TaskPatch
	}{
		{"nothing", `{` + change + `}`, domain.TaskPatch{}},
		{
			"every member set",
			`{` + change + `,"title":"T","excerpt":"E","details":"D","urgency":"high","pinned":true}`,
			domain.TaskPatch{
				Title: domain.Set("T"), Excerpt: domain.Set("E"), Details: domain.Set("D"),
				Urgency: domain.Set(domain.UrgencyHigh), Pinned: domain.Set(true),
			},
		},
		{
			"every member null",
			`{` + change + `,"title":null,"excerpt":null,"details":null,"urgency":null,"pinned":null}`,
			domain.TaskPatch{
				Title: domain.Clear[string](), Excerpt: domain.Clear[string](), Details: domain.Clear[string](),
				Urgency: domain.Clear[domain.Urgency](), Pinned: domain.Clear[bool](),
			},
		},
		{
			"empty values are values",
			`{` + change + `,"excerpt":"","pinned":false}`,
			domain.TaskPatch{Excerpt: domain.Set(""), Pinned: domain.Set(false)},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			changed := task(c, 1, "")
			var got application.UpdateTask
			fake.update = func(_ context.Context, cmd application.UpdateTask) (application.MutationResult, error) {
				got = cmd
				return application.MutationResult{
					Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksUpdate, CommitSeq: 9,
					Entity:   application.TaskEntity{Task: changed},
					Affected: []application.Affected{{Kind: application.KindTask, ID: changed.ID().String(), Revision: 1}},
				}, nil
			}
			p := connect(c, newServer(c, fake))
			p.hello()

			res := result[ipc.MutationResult](c, p.call(1, ipc.MethodTasksUpdate, jsontext.Value(tc.params)))
			c.Assert(got, qt.Equals, application.UpdateTask{
				Workspace:        mustParse(c, wsID, domain.ParseWorkspaceID),
				Key:              mustParse(c, keyA, domain.ParseIdempotencyKey),
				ID:               mustParse(c, taskA, domain.ParseTaskID),
				ExpectedRevision: 4,
				Patch:            tc.want,
			})
			want := ipc.TaskOf(application.TaskEntity{Task: changed}, time.Time{})
			c.Assert(res, qt.DeepEquals, ipc.MutationResult{
				Outcome: "applied", Command: ipc.MethodTasksUpdate, CommitSeq: 9, Task: &want,
				Affected: []ipc.Affected{{Kind: "task", ID: changed.ID().String(), Revision: 1}},
			})
		})
	}
}

// TestUpdateMethodChecksItsParams sends malformed updates: bad identifiers
// are all reported, a member of the wrong type or an unknown one does not
// decode, and the field errors of the domain keep their reasons.
func TestUpdateMethodChecksItsParams(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	fake.update = func(_ context.Context, cmd application.UpdateTask) (application.MutationResult, error) {
		_, _, err := task(c, 1, "").Update(cmd.Patch, at, owner(c).Principal, tz.Database{})
		return application.MutationResult{}, err
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	r := p.call(1, ipc.MethodTasksUpdate, map[string]any{"workspace_id": "", "idempotency_key": "x", "id": "y", "expected_revision": 1})
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "workspace_id", Reason: "required", Message: "the workspace_id is required"},
		{Field: "idempotency_key", Reason: "invalid_id", Message: "the idempotency_key must be a lowercase canonical UUID"},
		{Field: "id", Reason: "invalid_id", Message: "the id must be a lowercase canonical UUID"},
	})

	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":1`
	for i, params := range []string{
		`{` + change + `,"pinned":"yes"}`,
		`{` + change + `,"title":7}`,
		`{` + change + `,"urgency":["high"]}`,
		`{` + change + `,"status":"open"}`,
	} {
		bad := p.call(10+i, ipc.MethodTasksUpdate, jsontext.Value(params))
		c.Assert(code(c, bad), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", params))
		c.Assert(bad.Error.Message, qt.Matches, "the params do not match the method: .*", qt.Commentf("%s", params))
	}

	r = p.call(20, ipc.MethodTasksUpdate, jsontext.Value(`{`+change+`,"title":null,"urgency":"soon","pinned":null,"excerpt":"Fine."}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "title", Reason: "required", Message: "the title cannot be cleared"},
		{Field: "urgency", Reason: "invalid_value", Message: "the urgency must be low, normal, high or urgent"},
		{Field: "pinned", Reason: "required", Message: "the pin cannot be cleared; set it to false"},
	}, qt.Commentf("every invalid member is reported at once"))

	// The command layer never sees a request whose ID does not parse, so
	// the transport reports its other invalid members with the ID.
	r = p.call(21, ipc.MethodTasksUpdate, jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"`+keyA+
		`","id":"bogus","expected_revision":0,"title":null,"urgency":"soon",`+
		`"deadline":{"kind":"date","date":"2026-12-04","time_zone":"Mars/Base"}}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	var got [][2]string
	for _, fe := range r.Error.Data.Fields {
		got = append(got, [2]string{fe.Field, fe.Reason})
	}
	c.Assert(got, qt.DeepEquals, [][2]string{
		{"id", "invalid_id"},
		{"expected_revision", "invalid_value"},
		{"title", "required"},
		{"urgency", "invalid_value"},
		{"deadline.time_zone", "invalid_value"},
	})
}

// TestCreateReportsEveryInvalidMember: a create whose identifiers do not
// parse never reaches the command layer, so the transport reports its
// other invalid members with them, as for an edit.
func TestCreateReportsEveryInvalidMember(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := connect(c, newServer(c, newFake(c)))
	p.hello()
	fields := func(r ipc.Response) [][2]string {
		c.Helper()
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
		var got [][2]string
		for _, fe := range r.Error.Data.Fields {
			got = append(got, [2]string{fe.Field, fe.Reason})
		}
		return got
	}
	r := p.call(1, ipc.MethodTasksCreate, jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"bogus","id":"bogus",`+
		`"title":" ","urgency":"soon","deadline":{"kind":"datetime","at":"2026-12-04T4:30:00Z","time_zone":"Mars/Base"}}`))
	c.Assert(fields(r), qt.DeepEquals, [][2]string{
		{"idempotency_key", "invalid_id"},
		{"id", "invalid_id"},
		{"title", "required"},
		{"urgency", "invalid_value"},
		{"deadline.time_zone", "invalid_value"},
		{"deadline.at", "invalid_value"},
	})
	// An absent urgency and deadline are not checked.
	r = p.call(2, ipc.MethodTasksCreate, jsontext.Value(`{"workspace_id":"","idempotency_key":"`+keyA+`","title":"Fine"}`))
	c.Assert(fields(r), qt.DeepEquals, [][2]string{{"workspace_id", "required"}})
}

// TestCreateTakesThePin sends a pinned create and one without the member.
func TestCreateTakesThePin(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	var got []application.CreateTask
	fake.create = func(_ context.Context, cmd application.CreateTask) (application.MutationResult, error) {
		got = append(got, cmd)
		return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksCreate}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()
	result[ipc.MutationResult](c, p.call(1, ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, Title: "Pinned", Pinned: true,
	}))
	result[ipc.MutationResult](c, p.call(2, ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, Title: "Not pinned",
	}))
	c.Assert(got, qt.HasLen, 2)
	c.Assert([]bool{got[0].Pinned, got[1].Pinned}, qt.DeepEquals, []bool{true, false})
}

// FuzzPatchParams decodes arbitrary tasks.update params strictly, as the
// server does: a decoded value encodes again to params that decode to the
// same value, so absent, null and set members survive a round trip and
// nothing the server accepted is lost or invented.
func FuzzPatchParams(f *testing.F) {
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":1`
	for _, seed := range []string{
		`{` + change + `}`,
		`{` + change + `,"title":"T","excerpt":null,"details":"","urgency":"high","pinned":false}`,
		`{` + change + `,"title":null,"urgency":null,"pinned":null}`,
		`{` + change + `,"deadline":null}`,
		`{` + change + `,"deadline":{"kind":"date","date":"2026-12-04","time_zone":"Europe/Prague"}}`,
		`{` + change + `,"deadline":{"kind":"datetime","local":"2026-10-25T02:30","at":"","time_zone":"Europe/Prague"}}`,
		`{` + change + `,"deadline":{"kind":"none","when":"soon"}}`,
		`{` + change + `,"deadline":{}}`,
		`{` + change + `,"pinned":"yes"}`,
		`{` + change + `,"unknown":1}`,
		`{"title":null}`,
		`[]`,
		`null`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var p ipc.UpdateTaskParams
		if err := json.Unmarshal(b, &p, json.RejectUnknownMembers(true)); err != nil {
			return
		}
		again, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("encode %+v: %v", p, err)
		}
		var back ipc.UpdateTaskParams
		if err := json.Unmarshal(again, &back, json.RejectUnknownMembers(true)); err != nil {
			t.Fatalf("decode %s again: %v", again, err)
		}
		if back != p {
			t.Fatalf("%s decoded to %+v, and its encoding %s to %+v", b, p, again, back)
		}
	})
}
