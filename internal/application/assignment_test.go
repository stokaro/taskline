package application_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func explicitOrg(id domain.OrganizationID) domain.TaskOrganization {
	return domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: id}
}

func (e *env) assignOrg(
	actor application.Actor, id domain.TaskID, rev domain.Revision, o domain.TaskOrganization,
) (application.MutationResult, error) {
	return e.svc.AssignTaskOrganization(e.c.Context(), actor, application.AssignTaskOrganization{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: rev, Organization: o,
	})
}

// provenanceOf renders the edges of the task in the order they were
// written and its overrides by field: the field ("*" for the whole task),
// the relation, the assignment and its organization, the revisions and
// the author's kind and client name of an edge, and the field, the
// revision and the same author of an override.
func (e *env) provenanceOf(id domain.TaskID) (edges, overrides []string) {
	e.c.Helper()
	all, byField := e.store.provenance()
	for i := range all {
		r := all[i].Record()
		if r.TaskID != id {
			continue
		}
		field, org := r.Field, "-"
		if field == "" {
			field = "*"
		}
		if !r.Assignment.ID.IsZero() {
			org = r.Assignment.ID.String()
		}
		edges = append(edges, fmt.Sprintf("%s %s %s %s %d-%d %s %s", field, r.Relation, r.Assignment.Assignment, org,
			r.InputRevision, r.OutputRevision, r.Author.Kind, r.Author.ClientName))
	}
	for _, k := range slices.SortedFunc(maps.Keys(byField), func(a, b overrideKey) int { return strings.Compare(a.field, b.field) }) {
		if k.task != id {
			continue
		}
		r := byField[k].Record()
		overrides = append(overrides, fmt.Sprintf("%s %d %s %s", r.Field, r.Revision, r.Author.Kind, r.Author.ClientName))
	}
	return edges, overrides
}

func (e *env) originsOf(id domain.TaskID) domain.NoteOrigins {
	e.c.Helper()
	n, err := e.svc.NoteOrigins(e.c.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: id})
	e.c.Assert(err, qt.IsNil)
	return n
}

// assignedBy renders the override of the task's organization that
// tasks.get carries: its author's kind and client name and its revision,
// or "-" when it has none.
func (e *env) assignedBy(id domain.TaskID) string {
	e.c.Helper()
	d, err := e.svc.GetTaskDetail(e.c.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: id})
	e.c.Assert(err, qt.IsNil)
	if d.OrganizationOverride == nil {
		return "-"
	}
	r := d.OrganizationOverride.Record()
	e.c.Assert(r.At.IsZero(), qt.IsFalse)
	return fmt.Sprintf("%s %s %d", r.Author.Kind, r.Author.ClientName, r.Revision)
}

// keys returns which of the organizations' keys may process the note.
func keys(n domain.NoteOrigins, orgs ...domain.Organization) []bool {
	out := make([]bool, len(orgs))
	for i := range orgs {
		out[i] = n.OrganizationKeyEligible(orgs[i].ID())
	}
	return out
}

// TestAssignTaskOrganizationRecordsProvenance assigns a task to an
// organization, explicitly to no one and back to its group, and checks
// that each change routes at once and leaves a manual edge with the new
// assignment and the matching override.
func TestAssignTaskOrganizationRecordsProvenance(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme, beta := e.createOrg("Acme"), e.createOrg("Beta")
	id := e.create("Plan").Task().ID()
	edges, overrides := e.provenanceOf(id)
	c.Assert(edges, qt.DeepEquals, []string{"* manual inherited - 0-1 local "})
	c.Assert(overrides, qt.IsNil)
	c.Assert(keys(e.originsOf(id), acme, beta), qt.DeepEquals, []bool{false, false})
	c.Assert(e.assignedBy(id), qt.Equals, "-", qt.Commentf("an inherited organization has no author"))

	res, err := e.assignOrg(e.actor, id, 1, explicitOrg(acme.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, application.CommandAssignTaskOrganization)
	got := taskOf(c, res)
	c.Assert(got.Task.Organization() == explicitOrg(acme.ID()), qt.IsTrue)
	c.Assert(got.Organization == acme.ID(), qt.IsTrue)
	c.Assert(got.Task.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{
		{Kind: application.KindTask, ID: id.String(), Before: 1, After: 2, Fields: []string{"organization_assignment", "organization_id"}},
	})
	edges, overrides = e.provenanceOf(id)
	c.Assert(edges[1:], qt.DeepEquals, []string{"organization manual explicit " + acme.ID().String() + " 1-2 local "})
	c.Assert(overrides, qt.DeepEquals, []string{"organization 2 local "})
	c.Assert(keys(e.originsOf(id), acme, beta), qt.DeepEquals, []bool{true, false})
	c.Assert(e.assignedBy(id), qt.Equals, "local  2")

	res, err = e.assignOrg(e.actor, id, 2, explicitOrg(acme.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	again, overridesAgain := e.provenanceOf(id)
	c.Assert(again, qt.DeepEquals, edges, qt.Commentf("the assignment it has writes no edge"))
	c.Assert(overridesAgain, qt.DeepEquals, overrides)

	_, err = e.assignOrg(e.actor, id, 2, domain.TaskOrganization{Assignment: domain.AssignmentExplicit})
	c.Assert(err, qt.IsNil)
	edges, overrides = e.provenanceOf(id)
	c.Assert(edges[2:], qt.DeepEquals, []string{"organization manual explicit - 2-3 local "})
	c.Assert(overrides, qt.DeepEquals, []string{"organization 3 local "})
	n := e.originsOf(id)
	c.Assert(n.Effective.IsZero(), qt.IsTrue, qt.Commentf("explicitly personal"))
	c.Assert(keys(n, acme, beta), qt.DeepEquals, []bool{false, false})
	c.Assert(e.assignedBy(id), qt.Equals, "local  3", qt.Commentf("an explicitly personal task has an author too"))

	_, err = e.assignOrg(e.actor, id, 3, domain.Inherited())
	c.Assert(err, qt.IsNil)
	edges, overrides = e.provenanceOf(id)
	c.Assert(edges[3:], qt.DeepEquals, []string{"organization manual inherited - 3-4 local "})
	c.Assert(overrides, qt.IsNil, qt.Commentf("a reset to the group removes the override"))
	c.Assert(e.assignedBy(id), qt.Equals, "-")
}

// TestAgentAssignsAtOnce: an MCP client assigns and resets with no
// approval step. Each change is the task's state in the same commit, so
// the key of the organization the task left loses it at once, and the
// provenance names the client.
func TestAgentAssignsAtOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	acme := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	_, tok := e.register("claude-acme", 0)
	agent := e.login("claude-acme", tok)
	task := e.addIn(work.ID(), domain.Patch[domain.TaskID]{}, "Captured")
	c.Assert(keys(e.originsOf(task.ID()), acme), qt.DeepEquals, []bool{true})

	moved, err := e.move(agent, task, domain.GroupID{}, domain.Patch[domain.TaskID]{})
	c.Assert(err, qt.IsNil)
	n := e.originsOf(task.ID())
	c.Assert(n.Effective.IsZero(), qt.IsTrue, qt.Commentf("an inherited task in Inbox is personal"))
	c.Assert(keys(n, acme), qt.DeepEquals, []bool{false})

	res, err := e.assignOrg(agent, task.ID(), moved.Task().Revision(), explicitOrg(acme.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(keys(e.originsOf(task.ID()), acme), qt.DeepEquals, []bool{true})
	edges, overrides := e.provenanceOf(task.ID())
	c.Assert(edges[1:], qt.DeepEquals, []string{"organization manual explicit " + acme.ID().String() + " 2-3 mcp_client claude-acme"})
	c.Assert(overrides, qt.DeepEquals, []string{"group_id 2 mcp_client claude-acme", "organization 3 mcp_client claude-acme"})
	c.Assert(e.assignedBy(task.ID()), qt.Equals, "mcp_client claude-acme 3", qt.Commentf("tasks.get names the client"))

	_, err = e.assignOrg(agent, task.ID(), 3, domain.Inherited())
	c.Assert(err, qt.IsNil)
	c.Assert(keys(e.originsOf(task.ID()), acme), qt.DeepEquals, []bool{false})
}

// TestAssignTaskOrganizationRefuses checks each refusal; none stores
// anything.
func TestAssignTaskOrganizationRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	id := e.create("Plan").Task().ID()
	before := e.store.snapshot()
	tests := []struct {
		name  string
		cmd   application.AssignTaskOrganization
		class error
		msg   string
	}{
		{
			"no workspace",
			application.AssignTaskOrganization{Key: e.key(), ID: id, ExpectedRevision: 1},
			domain.ErrValidation, "workspace_id: .*",
		},
		{
			"an inherited assignment with an organization",
			application.AssignTaskOrganization{
				Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1,
				Organization: domain.TaskOrganization{Assignment: domain.AssignmentInherited, ID: acme.ID()},
			},
			domain.ErrValidation, "organization_id: an inherited assignment names no organization",
		},
		{
			"an organization the workspace lacks",
			application.AssignTaskOrganization{
				Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Organization: explicitOrg(e.orgID()),
			},
			domain.ErrValidation, "organization_id: the workspace has no organization with this ID",
		},
		{
			"a task the workspace lacks",
			application.AssignTaskOrganization{
				Workspace: e.ws, Key: e.key(), ID: e.taskID(), ExpectedRevision: 1, Organization: explicitOrg(acme.ID()),
			},
			application.ErrNotFound, ".*",
		},
		{
			"a stale revision",
			application.AssignTaskOrganization{
				Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 2, Organization: explicitOrg(acme.ID()),
			},
			application.ErrRevisionConflict, ".*",
		},
	}
	for _, tc := range tests {
		_, err := e.svc.AssignTaskOrganization(t.Context(), e.actor, tc.cmd)
		c.Assert(err, qt.ErrorIs, tc.class, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, tc.msg, qt.Commentf("%s", tc.name))
	}
	after := e.store.snapshot()
	after.audits = before.audits
	c.Assert(after, qt.CmpEquals(cmpState...), before)
}

// TestCreateTaskWithOrganization creates a task assigned to an
// organization: the creation edge records the assignment, the override
// marks it explicit, and the organization is part of the request.
func TestCreateTaskWithOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme, beta := e.createOrg("Acme"), e.createOrg("Beta")
	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Plan", Organization: explicitOrg(acme.ID())}
	res, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(taskOf(c, res).Organization == acme.ID(), qt.IsTrue)
	edges, overrides := e.provenanceOf(cmd.ID)
	c.Assert(edges, qt.DeepEquals, []string{"* manual explicit " + acme.ID().String() + " 0-1 local "})
	c.Assert(overrides, qt.DeepEquals, []string{"organization 1 local "})
	c.Assert(keys(e.originsOf(cmd.ID), acme, beta), qt.DeepEquals, []bool{true, false})

	again, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	for _, o := range []domain.TaskOrganization{explicitOrg(beta.ID()), {}, domain.Inherited()} {
		other := cmd
		other.Organization = o
		_, err = e.svc.CreateTask(t.Context(), e.actor, other)
		c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("%+v", o))
	}

	// The inherited assignment and none create the same task, so a request
	// with either repeats one with the other.
	for _, first := range []domain.TaskOrganization{domain.Inherited(), {}} {
		inherit := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Plan", Organization: first}
		_, err = e.svc.CreateTask(t.Context(), e.actor, inherit)
		c.Assert(err, qt.IsNil)
		inherit.Organization = domain.Inherited()
		if first == domain.Inherited() {
			inherit.Organization = domain.TaskOrganization{}
		}
		again, err = e.svc.CreateTask(t.Context(), e.actor, inherit)
		c.Assert(err, qt.IsNil)
		c.Assert(again.Replayed, qt.IsTrue, qt.Commentf("first %+v", first))
	}
}

// TestCreateTaskReportsTheOrganizationWithTheOtherFields: an organization
// the workspace lacks is reported with every other invalid field, and an
// assignment the domain refuses is refused; nothing is stored.
func TestCreateTaskReportsTheOrganizationWithTheOtherFields(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	before := e.store.snapshot()
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Title: " ", Organization: explicitOrg(e.orgID()),
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	var joined interface{ Unwrap() []error }
	c.Assert(errors.As(err, &joined), qt.IsTrue, qt.Commentf("%v", err))
	got := map[string]string{}
	for _, e := range joined.Unwrap() {
		fe, ok := errors.AsType[*domain.FieldError](e)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%v", e))
		got[fe.Field] = fe.Reason
	}
	c.Assert(got, qt.DeepEquals, map[string]string{"title": domain.ReasonRequired, "organization_id": domain.ReasonInvalidValue})

	_, err = e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Title: "Plan",
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentInherited, ID: acme.ID()},
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, "organization_id: an inherited assignment names no organization")
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)
}

// TestTaskCommandsRecordTheirProvenance runs the other task commands and
// checks what each rule records: an override for each field an explicit
// edit changed, every one of them when it changed several, none for a
// field set to its value, nothing for a change of visibility, and the
// group of a task that a group delete moved, as a move records it.
func TestTaskCommandsRecordTheirProvenance(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	work := e.root("Work")
	task := e.create("Plan").Task()
	res, err := e.update(e.key(), task.ID(), 1, domain.TaskPatch{
		Title: domain.Set("Plan it"), Excerpt: domain.Set(""), Urgency: domain.Set(domain.UrgencyHigh),
	})
	c.Assert(err, qt.IsNil)
	res, err = e.update(e.key(), task.ID(), res.Task().Revision(), domain.TaskPatch{Title: domain.Set("Plan it")})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	res, err = e.move(e.actor, res.Task(), work.ID(), domain.Patch[domain.TaskID]{})
	c.Assert(err, qt.IsNil)
	res, err = e.transition(task.ID(), res.Task().Revision(), domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	res, err = e.transition(task.ID(), res.Task().Revision(), domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Task().Revision(), qt.Equals, domain.Revision(5))
	_, err = e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: work.Revision(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(e.current(task.ID()).GroupID().IsZero(), qt.IsTrue, qt.Commentf("the delete moved the task"))

	edges, overrides := e.provenanceOf(task.ID())
	c.Assert(edges, qt.DeepEquals, []string{"* manual inherited - 0-1 local "})
	c.Assert(overrides, qt.DeepEquals, []string{"group_id 6 local ", "status 4 local ", "title 2 local ", "urgency 2 local "},
		qt.Commentf("no excerpt: it was empty already; no archive; the group the delete moved the task to"))
}

// TestGroupCommandsRouteTheirTasks reads the origins of tasks after the
// group commands that change their effective organization. A change of a
// group's organization and a move of a group route its inherited tasks at
// once and record nothing for them. A group delete moves each task to the
// group the owner picked, here of another organization, as the owner's
// move: the task gets an override of its group at its new revision and
// routes by the destination.
func TestGroupCommandsRouteTheirTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme, beta := e.createOrg("Acme"), e.createOrg("Beta")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	passports := e.sub(e.root("Home"), "Passports")
	plan := e.addIn(work.ID(), domain.Patch[domain.TaskID]{}, "Plan")
	renew := e.addIn(passports.ID(), domain.Patch[domain.TaskID]{}, "Renew")
	c.Assert(keys(e.originsOf(plan.ID()), acme, beta), qt.DeepEquals, []bool{true, false})
	n := e.originsOf(renew.ID())
	c.Assert(n.Effective.IsZero(), qt.IsTrue)
	c.Assert(slices.Equal(n.Origins.Origins(), []domain.Origin{domain.PersonalOrigin()}), qt.IsTrue, qt.Commentf("%+v", n))

	res, err := e.svc.UpdateGroup(t.Context(), e.actor, application.UpdateGroup{
		Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: work.Revision(),
		Patch: domain.GroupPatch{Organization: domain.Set(beta.ID())},
	})
	c.Assert(err, qt.IsNil)
	work = groupOf(c, res).Group
	c.Assert(keys(e.originsOf(plan.ID()), acme, beta), qt.DeepEquals, []bool{false, true}, qt.Commentf("Work is Beta's"))

	_, err = e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
		Workspace: e.ws, Key: e.key(), ID: passports.ID(), ExpectedRevision: passports.Revision(), Parent: work.ID(),
	})
	c.Assert(err, qt.IsNil)
	n = e.originsOf(renew.ID())
	c.Assert(n.Effective == beta.ID(), qt.IsTrue, qt.Commentf("Passports inherits Work's organization"))
	c.Assert(keys(n, acme, beta), qt.DeepEquals, []bool{false, true})
	for _, task := range []domain.Task{plan, renew} {
		edges, overrides := e.provenanceOf(task.ID())
		c.Assert(edges, qt.DeepEquals, []string{"* manual inherited - 0-1 local "}, qt.Commentf("%s", task.Record().Title))
		c.Assert(overrides, qt.IsNil, qt.Commentf("%s: a group change edits no task", task.Record().Title))
		c.Assert(e.current(task.ID()).Revision(), qt.Equals, domain.Revision(1))
	}

	ops := e.newGroup(application.CreateGroup{Name: "Acme ops", Organization: acme.ID()}).Group
	_, err = e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: passports.ID(), ExpectedRevision: e.stored(passports.ID()).Revision(), MoveTasksTo: ops.ID(),
	})
	c.Assert(err, qt.IsNil)
	moved := e.current(renew.ID())
	c.Assert(moved.GroupID(), qt.Equals, ops.ID())
	c.Assert(moved.Revision(), qt.Equals, domain.Revision(2))
	_, overrides := e.provenanceOf(renew.ID())
	c.Assert(overrides, qt.DeepEquals, []string{"group_id 2 local "})
	n = e.originsOf(renew.ID())
	c.Assert(n.Effective == acme.ID(), qt.IsTrue)
	c.Assert(slices.Equal(n.Origins.Origins(), []domain.Origin{domain.OrganizationOrigin(acme.ID())}), qt.IsTrue, qt.Commentf("%+v", n))
	c.Assert(keys(n, acme, beta), qt.DeepEquals, []bool{true, false}, qt.Commentf("Acme's key takes the task the owner moved to Acme"))
	_, overrides = e.provenanceOf(plan.ID())
	c.Assert(overrides, qt.IsNil, qt.Commentf("a task in another group is not moved"))
}

// TestConflictsNameTheFieldsEditedSince: a stale command's conflict lists
// the fields it sets that an explicit edit changed after the revision it
// expected, and no field edited at that revision or a field it does not
// set.
func TestConflictsNameTheFieldsEditedSince(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	work := e.root("Work")
	task := e.create("Plan").Task()
	id := task.ID()
	_, err := e.update(e.key(), id, 1, domain.TaskPatch{Title: domain.Set("Plan it")})
	c.Assert(err, qt.IsNil)
	_, err = e.update(e.key(), id, 2, domain.TaskPatch{Excerpt: domain.Set("Soon")})
	c.Assert(err, qt.IsNil)
	_, err = e.transition(id, 3, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	_, err = e.move(e.actor, e.current(id), work.ID(), domain.Patch[domain.TaskID]{})
	c.Assert(err, qt.IsNil)
	_, err = e.assignOrg(e.actor, id, 5, explicitOrg(acme.ID()))
	c.Assert(err, qt.IsNil)
	stale := e.current(id)
	c.Assert(stale.Revision(), qt.Equals, domain.Revision(6))

	conflicting := func(c *qt.C, err error) []string {
		c.Helper()
		conflict, ok := errors.AsType[*application.RevisionConflictError](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
		c.Assert(conflict.Current, qt.CmpEquals(cmpDomain), application.Entity(application.TaskEntity{Task: stale, Organization: acme.ID()}))
		return conflict.ConflictingFields
	}
	tests := []struct {
		name string
		send func() error
		want []string
	}{
		{"a title edited since", func() error {
			_, err := e.update(e.key(), id, 1, domain.TaskPatch{Title: domain.Set("Other")})
			return err
		}, []string{"title"}},
		{"a title edited at the expected revision", func() error {
			_, err := e.update(e.key(), id, 2, domain.TaskPatch{Title: domain.Set("Other")})
			return err
		}, nil},
		{"another field edited since", func() error {
			_, err := e.update(e.key(), id, 1, domain.TaskPatch{Details: domain.Set("More")})
			return err
		}, nil},
		{"a status changed since", func() error {
			_, err := e.transition(id, 3, domain.Transition{Action: domain.ActionCancel})
			return err
		}, []string{"status"}},
		{"an archive sets no status", func() error {
			_, err := e.transition(id, 3, domain.Transition{Action: domain.ActionArchive})
			return err
		}, nil},
		{"a group changed since", func() error {
			_, err := e.svc.MoveTask(t.Context(), e.actor, application.MoveTask{Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 4})
			return err
		}, []string{"group_id"}},
		{"an organization assigned since", func() error {
			_, err := e.assignOrg(e.actor, id, 5, domain.Inherited())
			return err
		}, []string{"organization"}},
	}
	for _, tc := range tests {
		err := tc.send()
		c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict, qt.Commentf("%s", tc.name))
		c.Assert(conflicting(c, err), qt.DeepEquals, tc.want, qt.Commentf("%s", tc.name))
	}

	// A reset to the inherited organization removes the organization's
	// override; its edge still names the field, so a stale assignment
	// that would undo the reset conflicts on it.
	beta := e.createOrg("Beta")
	_, resetErr := e.assignOrg(e.actor, id, 6, domain.Inherited())
	c.Assert(resetErr, qt.IsNil)
	afterReset := func(c *qt.C, err error) []string {
		c.Helper()
		conflict, ok := errors.AsType[*application.RevisionConflictError](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
		return conflict.ConflictingFields
	}
	for _, expected := range []domain.Revision{5, 6} {
		_, staleErr := e.assignOrg(e.actor, id, expected, explicitOrg(beta.ID()))
		c.Assert(afterReset(c, staleErr), qt.DeepEquals, []string{"organization"}, qt.Commentf("expected %d", expected))
	}
	_, titleErr := e.update(e.key(), id, 6, domain.TaskPatch{Title: domain.Set("Other")})
	c.Assert(afterReset(c, titleErr), qt.IsNil, qt.Commentf("an edit of the title does not set the organization"))
}

// TestUpdateOrganization sets and clears personal_sources_allowed as the
// owner and checks each refusal.
func TestUpdateOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	c.Assert(acme.PersonalSourcesAllowed(), qt.IsFalse)
	update := func(rev domain.Revision, allowed domain.Patch[bool]) (application.MutationResult, error) {
		return e.svc.UpdateOrganization(t.Context(), e.actor, application.UpdateOrganization{
			Workspace: e.ws, Key: e.key(), ID: acme.ID(), ExpectedRevision: rev,
			Patch: domain.OrganizationPatch{PersonalSourcesAllowed: allowed},
		})
	}
	yes, no := domain.Set(true), domain.Set(false)

	res, err := update(1, yes)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, application.CommandUpdateOrganization)
	got := orgOf(c, res)
	c.Assert([]any{got.PersonalSourcesAllowed(), got.Revision()}, qt.DeepEquals, []any{true, domain.Revision(2)})
	c.Assert(e.store.snapshot().orgs[acme.ID()].PersonalSourcesAllowed(), qt.IsTrue)
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{
		{Kind: application.KindOrganization, ID: acme.ID().String(), Before: 1, After: 2, Fields: []string{"personal_sources_allowed"}},
	})
	for _, allowed := range []domain.Patch[bool]{yes, {}} {
		res, err = update(2, allowed)
		c.Assert(err, qt.IsNil)
		c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
		c.Assert(orgOf(c, res).Revision(), qt.Equals, domain.Revision(2))
	}
	res, err = update(2, no)
	c.Assert(err, qt.IsNil)
	c.Assert(orgOf(c, res).PersonalSourcesAllowed(), qt.IsFalse)
	c.Assert(e.store.snapshot().orgs[acme.ID()].PersonalSourcesAllowed(), qt.IsFalse)

	_, err = update(2, yes)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	_, err = e.svc.UpdateOrganization(t.Context(), e.actor, application.UpdateOrganization{
		Workspace: e.ws, Key: e.key(), ID: e.orgID(), ExpectedRevision: 1, Patch: allowPersonal(true),
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	// A cleared setting is refused before the store is read, with every
	// other invalid member: a stale revision does not hide it.
	_, err = update(1, domain.Clear[bool]())
	assertFieldError(c, err, "personal_sources_allowed", domain.ReasonRequired)
	_, err = e.svc.UpdateOrganization(t.Context(), e.actor, application.UpdateOrganization{
		Workspace: e.ws, ID: acme.ID(), ExpectedRevision: 3, Patch: domain.OrganizationPatch{PersonalSourcesAllowed: domain.Clear[bool]()},
	})
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"idempotency_key/required", "personal_sources_allowed/required"})
}

func allowPersonal(v bool) domain.OrganizationPatch {
	return domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(v)}
}

// TestOnlyTheOwnerAllowsPersonalSources: an MCP client is refused before
// any other check, the denial is audited, and nothing else changes.
func TestOnlyTheOwnerAllowsPersonalSources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		acme := e.createOrg("Acme")
		_, tok := e.register("claude-acme", 0)
		agent := e.login("claude-acme", tok)
		before := e.store.snapshot()
		_, err := e.svc.UpdateOrganization(t.Context(), agent, application.UpdateOrganization{
			Workspace: e.ws, Key: e.key(), ID: acme.ID(), ExpectedRevision: 1, Patch: allowPersonal(true),
		})
		c.Assert(err, qt.ErrorIs, application.ErrForbidden)
		c.Assert(err, qt.ErrorMatches,
			"only the owner changes whether personal sources may receive an organization's content, from the taskline command line")
		synctest.Wait()
		c.Assert(deniedOnce(before, e.store.snapshot(), application.CommandUpdateOrganization, application.ReasonOwnerOnly), qt.IsTrue)
	})
}

// TestPersonalSourcesAllowedChangesNoKey plants personal evidence on a
// task of Acme. Allowing personal sources on Acme lets the note reach
// personal channels and leaves it refused by Acme's key: only a general
// key may process it, before and after.
func TestPersonalSourcesAllowedChangesNoKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	task := e.addIn(work.ID(), domain.Patch[domain.TaskID]{}, "Captured")
	e.addPersonalEvidence(task)

	allows := func(id domain.OrganizationID) bool { return e.store.snapshot().orgs[id].PersonalSourcesAllowed() }
	n := e.originsOf(task.ID())
	c.Assert(n.Origins.Mixed(), qt.IsTrue, qt.Commentf("%+v", n.Origins.Origins()))
	c.Assert([]bool{n.GeneralKeyEligible(), n.OrganizationKeyEligible(acme.ID()), n.Origins.PersonalChannelEligible(allows)},
		qt.DeepEquals, []bool{true, false, false})

	_, err := e.svc.UpdateOrganization(t.Context(), e.actor, application.UpdateOrganization{
		Workspace: e.ws, Key: e.key(), ID: acme.ID(), ExpectedRevision: 1, Patch: allowPersonal(true),
	})
	c.Assert(err, qt.IsNil)
	n = e.originsOf(task.ID())
	c.Assert([]bool{n.GeneralKeyEligible(), n.OrganizationKeyEligible(acme.ID()), n.Origins.PersonalChannelEligible(allows)},
		qt.DeepEquals, []bool{true, false, true})
}

// addPersonalEvidence stores a personal source origin and a copied edge
// of the task's details that names it, as acquisition will.
func (e *env) addPersonalEvidence(task domain.Task) {
	e.c.Helper()
	originID, err := domain.SourceOriginIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	edgeID, err := domain.ProvenanceEdgeIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	at := e.clock.Now()
	origin, err := domain.NewSourceOrigin(domain.SourceOriginRecord{
		ID: originID, WorkspaceID: e.ws, Kind: domain.SourceAgentCLI, SourceRef: "cli:notes", CapturedAt: at,
		Origin: domain.PersonalOrigin(),
	})
	e.c.Assert(err, qt.IsNil)
	edge, err := domain.NewProvenanceEdge(domain.ProvenanceEdgeRecord{
		ID: edgeID, WorkspaceID: e.ws, TaskID: task.ID(), Field: "details", Relation: domain.RelationCopied, SourceOrigin: originID,
		Author: domain.Author{Principal: e.actor.Principal, Kind: domain.ClientSystem}, InputRevision: task.Revision(),
		OutputRevision: task.Revision(), CreatedAt: at,
	})
	e.c.Assert(err, qt.IsNil)
	e.store.addEvidence(origin, edge)
}

// TestNoteOriginsRefuses checks the query's own refusals.
func TestNoteOriginsRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	id := e.create("Plan").Task().ID()
	for _, tc := range []struct {
		name  string
		q     application.GetTask
		class error
	}{
		{"no workspace", application.GetTask{ID: id}, domain.ErrValidation},
		{"no task ID", application.GetTask{Workspace: e.ws}, domain.ErrValidation},
		{"a task the workspace lacks", application.GetTask{Workspace: e.ws, ID: e.taskID()}, application.ErrNotFound},
		{"a workspace the actor is not in", application.GetTask{Workspace: e.workspace(), ID: id}, application.ErrNotFound},
	} {
		_, err := e.svc.NoteOrigins(t.Context(), e.actor, tc.q)
		c.Assert(err, qt.ErrorIs, tc.class, qt.Commentf("%s", tc.name))
	}
}

// TestGetTaskDetail returns the task as GetTask does, with the origins of
// its content from the same read.
func TestGetTaskDetail(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	res, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Plan", Organization: explicitOrg(acme.ID()),
	})
	c.Assert(err, qt.IsNil)
	task := res.Task()
	e.addPersonalEvidence(task)
	q := application.GetTask{Workspace: e.ws, ID: task.ID()}

	d, err := e.svc.GetTaskDetail(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	got, err := e.svc.GetTask(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(d.Task, qt.CmpEquals(cmpDomain), got)
	c.Assert(d.Origins.Effective == acme.ID(), qt.IsTrue)
	want := domain.NewOriginSet(domain.OrganizationOrigin(acme.ID()), domain.PersonalOrigin()).Origins()
	c.Assert(slices.Equal(d.Origins.Origins.Origins(), want), qt.IsTrue, qt.Commentf("%+v", d.Origins.Origins.Origins()))

	_, err = e.svc.GetTaskDetail(t.Context(), e.actor, application.GetTask{ID: task.ID()})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.GetTaskDetail(t.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: e.taskID()})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}
