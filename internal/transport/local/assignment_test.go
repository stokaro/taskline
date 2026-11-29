package local_test

import (
	"context"
	"encoding/json/jsontext"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fieldsOf returns the field and reason of each invalid member of a
// validation_failed response.
func fieldsOf(c *qt.C, r ipc.Response) [][2]string {
	c.Helper()
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	var got [][2]string
	for _, fe := range r.Error.Data.Fields {
		got = append(got, [2]string{fe.Field, fe.Reason})
	}
	return got
}

// TestAssignOrganizationMethod sends tasks.assign_organization with each
// assignment and checks the command it becomes and the task it returns.
func TestAssignOrganizationMethod(t *testing.T) {
	t.Parallel()
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":4`
	tests := []struct {
		name   string
		params string
		want   func(c *qt.C) domain.TaskOrganization
	}{
		{
			"an organization", `{` + change + `,"organization_assignment":"explicit","organization_id":"` + orgA + `"}`,
			func(c *qt.C) domain.TaskOrganization {
				return domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: mustParse(c, orgA, domain.ParseOrganizationID)}
			},
		},
		{
			"personal", `{` + change + `,"organization_assignment":"explicit"}`,
			func(*qt.C) domain.TaskOrganization {
				return domain.TaskOrganization{Assignment: domain.AssignmentExplicit}
			},
		},
		{
			"the group's", `{` + change + `,"organization_assignment":"inherited"}`,
			func(*qt.C) domain.TaskOrganization { return domain.Inherited() },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			org := mustParse(c, orgA, domain.ParseOrganizationID)
			var got application.AssignTaskOrganization
			fake.assign = func(_ context.Context, cmd application.AssignTaskOrganization) (application.MutationResult, error) {
				got = cmd
				return application.MutationResult{
					Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksAssignOrganization, CommitSeq: 9,
					Entity: application.TaskEntity{Task: task(c, 1, ""), Organization: org},
				}, nil
			}
			p := connect(c, newServer(c, fake))
			p.hello()

			res := result[ipc.MutationResult](c, p.call(1, ipc.MethodTasksAssignOrganization, jsontext.Value(tc.params)))
			c.Assert(got, qt.CmpEquals(cmpDomain), application.AssignTaskOrganization{
				Workspace:        mustParse(c, wsID, domain.ParseWorkspaceID),
				Key:              mustParse(c, keyA, domain.ParseIdempotencyKey),
				ID:               mustParse(c, taskA, domain.ParseTaskID),
				ExpectedRevision: 4,
				Organization:     tc.want(c),
			})
			c.Assert(res.Command, qt.Equals, ipc.MethodTasksAssignOrganization)
			c.Assert(res.Task, qt.IsNotNil)
			c.Assert(res.Task.EffectiveOrganizationID, qt.Equals, orgA)
		})
	}
}

// TestAssignOrganizationChecksItsParams: a request whose identifiers do
// not parse never reaches the command layer, so the transport reports the
// assignment with them; an unknown member does not decode.
func TestAssignOrganizationChecksItsParams(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := connect(c, newServer(c, newFake(c)))
	p.hello()

	r := p.call(1, ipc.MethodTasksAssignOrganization, jsontext.Value(`{"workspace_id":"bogus","idempotency_key":"bogus","id":"bogus",`+
		`"expected_revision":4,"organization_assignment":"sometimes","organization_id":"bogus"}`))
	c.Assert(fieldsOf(c, r), qt.DeepEquals, [][2]string{
		{"workspace_id", "invalid_id"},
		{"idempotency_key", "invalid_id"},
		{"id", "invalid_id"},
		{"organization_id", "invalid_id"},
		{"organization_assignment", "invalid_value"},
	})
	r = p.call(2, ipc.MethodTasksAssignOrganization, jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"`+keyA+
		`","id":"bogus","expected_revision":4,"organization_assignment":"inherited","organization_id":"`+orgA+`"}`))
	c.Assert(fieldsOf(c, r), qt.DeepEquals, [][2]string{{"id", "invalid_id"}, {"organization_id", "invalid_value"}})

	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":4`
	r = p.call(3, ipc.MethodTasksAssignOrganization, jsontext.Value(`{`+change+`,"organization_assignment":"explicit","surprise":true}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Message, qt.Matches, `the params do not match the method: .*surprise.*`)
}

// TestCreateTakesTheOrganization sends tasks.create with and without an
// organization: an absent one inherits the group's. Bad identifiers are
// reported with an assignment no task can have.
func TestCreateTakesTheOrganization(t *testing.T) {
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
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","title":"Assigned"`
	for i, params := range []string{
		`{` + base + `}`,
		`{` + base + `,"organization_assignment":"explicit","organization_id":"` + orgA + `"}`,
		`{` + base + `,"organization_assignment":"explicit"}`,
	} {
		result[ipc.MutationResult](c, p.call(i+1, ipc.MethodTasksCreate, jsontext.Value(params)))
	}
	c.Assert(got, qt.HasLen, 3)
	c.Check(got[0].Organization, qt.Equals, domain.TaskOrganization{})
	c.Check(got[1].Organization, qt.Equals,
		domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: mustParse(c, orgA, domain.ParseOrganizationID)})
	c.Check(got[2].Organization, qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit})

	r := p.call(9, ipc.MethodTasksCreate, jsontext.Value(`{`+base+`,"group_id":"bogus","organization_assignment":"sometimes"}`))
	c.Assert(fieldsOf(c, r), qt.DeepEquals, [][2]string{{"group_id", "invalid_id"}, {"organization_assignment", "invalid_value"}})
	r = p.call(10, ipc.MethodTasksCreate, jsontext.Value(`{`+base+`,"group_id":"bogus"}`))
	c.Assert(fieldsOf(c, r), qt.DeepEquals, [][2]string{{"group_id", "invalid_id"}},
		qt.Commentf("an absent organization is the group's, not an invalid one"))
	r = p.call(11, ipc.MethodTasksCreate, jsontext.Value(`{`+base+`,"organization_id":"bogus"}`))
	c.Assert(fieldsOf(c, r), qt.DeepEquals, [][2]string{{"organization_id", "invalid_id"}})
	c.Assert(got, qt.HasLen, 3, qt.Commentf("the command layer saw the request"))
}

// TestUpdateOrganizationMethod sends organizations.update with the setting
// set, absent and null, and checks the command each becomes; null is a
// cleared setting, which the command layer refuses, and is refused here
// with invalid identifiers.
func TestUpdateOrganizationMethod(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, key := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, keyA, domain.ParseIdempotencyKey)
	org := mustParse(c, orgA, domain.ParseOrganizationID)
	o := newOrganization(c)
	o, _, err := o.Update(domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(true)}, at, owner(c).Principal)
	c.Assert(err, qt.IsNil)
	g := &fakeGroups{res: application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: ipc.MethodOrganizationsUpdate, Entity: application.OrganizationEntity{Organization: o},
	}}
	p := groupsPeer(c, g)
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + orgA + `","expected_revision":1`

	update := func(allowed domain.Patch[bool]) application.UpdateOrganization {
		return application.UpdateOrganization{
			Workspace: ws, Key: key, ID: org, ExpectedRevision: 1, Patch: domain.OrganizationPatch{PersonalSourcesAllowed: allowed},
		}
	}
	res := result[ipc.MutationResult](c,
		p.call(1, ipc.MethodOrganizationsUpdate, jsontext.Value(`{`+change+`,"personal_sources_allowed":true}`)))
	c.Assert(g.command(), qt.CmpEquals(cmpDomain), update(domain.Set(true)))
	c.Assert(res.Organization, qt.IsNotNil)
	c.Check(res.Organization.PersonalSourcesAllowed, qt.IsTrue)
	c.Check(res.Organization.Revision, qt.Equals, int64(2))

	result[ipc.MutationResult](c, p.call(2, ipc.MethodOrganizationsUpdate, jsontext.Value(`{`+change+`,"personal_sources_allowed":false}`)))
	c.Assert(g.command(), qt.CmpEquals(cmpDomain), update(domain.Set(false)))
	result[ipc.MutationResult](c, p.call(3, ipc.MethodOrganizationsUpdate, jsontext.Value(`{`+change+`}`)))
	c.Assert(g.command(), qt.CmpEquals(cmpDomain), update(domain.Patch[bool]{}))
	result[ipc.MutationResult](c, p.call(4, ipc.MethodOrganizationsUpdate, jsontext.Value(`{`+change+`,"personal_sources_allowed":null}`)))
	c.Assert(g.command(), qt.CmpEquals(cmpDomain), update(domain.Clear[bool]()))

	g.set(func(g *fakeGroups) { g.got = nil })
	r := p.call(5, ipc.MethodOrganizationsUpdate, jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"`+keyA+
		`","id":"bogus","expected_revision":1,"personal_sources_allowed":null}`))
	c.Assert(fieldsOf(c, r), qt.DeepEquals, [][2]string{{"id", "invalid_id"}, {"personal_sources_allowed", "required"}})
	r = p.call(6, ipc.MethodOrganizationsUpdate, jsontext.Value(`{`+change+`,"surprise":true}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Message, qt.Matches, `the params do not match the method: .*surprise.*`)
	c.Assert(g.command(), qt.IsNil, qt.Commentf("the command layer saw the request"))
}

// TestUpdateOrganizationIsTheOwners: a client session is not offered
// organizations.update, and the command layer's refusal reaches it as
// forbidden.
func TestUpdateOrganizationIsTheOwners(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	fake.GroupService = &fakeGroups{err: fmtErr("only the owner changes it", application.ErrForbidden)}
	p := connect(c, newServer(c, fake))

	hello := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, clientHello("codex-personal")))
	c.Assert(hello.Methods, qt.Not(qt.Contains), ipc.MethodOrganizationsUpdate)
	c.Assert(hello.Methods, qt.Contains, ipc.MethodTasksAssignOrganization)

	r := p.call(2, ipc.MethodOrganizationsUpdate, jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"`+keyA+
		`","id":"`+orgA+`","expected_revision":1,"personal_sources_allowed":true}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeForbidden)
}

// TestConflictsNameTheConflictingFields: a revision conflict over a task
// names the fields an edit changed after the expected revision, and a
// conflict without them has no member.
func TestConflictsNameTheConflictingFields(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	current := application.TaskEntity{Task: task(c, 3, "")}
	// The command layer names the fields when the edit sets the urgency,
	// and none otherwise.
	fake.update = func(_ context.Context, cmd application.UpdateTask) (application.MutationResult, error) {
		conflict := &application.RevisionConflictError{Expected: 1, Current: current}
		if !cmd.Patch.Urgency.IsZero() {
			conflict.ConflictingFields = []string{"title", "urgency"}
		}
		return application.MutationResult{}, conflict
	}
	p := connect(c, newServer(c, fake))
	p.hello()
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":1`

	r := p.call(1, ipc.MethodTasksUpdate, jsontext.Value(`{`+change+`,"title":"Renamed","urgency":"high"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(r.Error.Data.ConflictingFields, qt.DeepEquals, []string{"title", "urgency"})
	c.Assert(r.Error.Data.Current, qt.IsNotNil)

	r = p.call(2, ipc.MethodTasksUpdate, jsontext.Value(`{`+change+`,"title":"Renamed"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(r.Error.Data.ConflictingFields, qt.IsNil)
}
