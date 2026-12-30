package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// provenanceEnv is a store with two organizations and a root group of
// the first.
type provenanceEnv struct {
	f          *fixture
	s          *sqlite.Store
	svc        *application.Service
	owner      application.Actor
	ws         domain.WorkspaceID
	acme, beta domain.OrganizationID
	work       domain.GroupID
}

func newProvenanceEnv(c *qt.C) *provenanceEnv {
	c.Helper()
	return provenanceWithFixture(c, newFixture(c))
}

func provenanceWithFixture(c *qt.C, f *fixture) *provenanceEnv {
	c.Helper()
	s := f.open()
	e := &provenanceEnv{
		f: f, s: s, svc: f.service(s), owner: application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		ws: s.Info().Workspace, acme: f.orgID(), beta: f.orgID(), work: f.groupID(),
	}
	for _, o := range []struct {
		id   domain.OrganizationID
		name string
	}{{e.acme, "Acme"}, {e.beta, "Beta"}} {
		_, err := e.svc.CreateOrganization(bounded(c), e.owner, application.CreateOrganization{
			Workspace: e.ws, Key: f.key(), ID: o.id, Name: o.name,
		})
		c.Assert(err, qt.IsNil)
	}
	_, err := e.svc.CreateGroup(bounded(c), e.owner, application.CreateGroup{
		Workspace: e.ws, Key: f.key(), ID: e.work, Name: "Work", Organization: e.acme,
	})
	c.Assert(err, qt.IsNil)
	return e
}

func (e *provenanceEnv) assign(c *qt.C, id domain.TaskID, rev domain.Revision, o domain.TaskOrganization) {
	c.Helper()
	_, err := e.svc.AssignTaskOrganization(bounded(c), e.owner, application.AssignTaskOrganization{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: rev, Organization: o,
	})
	c.Assert(err, qt.IsNil)
}

// provenance reads the task's edges, as field and assignment, and its
// overrides, as field and revision.
func (e *provenanceEnv) provenance(c *qt.C, id domain.TaskID) (edges, overrides []string) {
	c.Helper()
	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		got, err := tx.ProvenanceEdges(ctx, e.ws, id)
		if err != nil {
			return err
		}
		for i := range got {
			r := got[i].Record()
			edges = append(edges, r.Field+" "+string(r.Assignment.Assignment)+" "+r.Assignment.ID.String()+" "+
				r.InputRevision.String()+"-"+r.OutputRevision.String()+" "+string(r.Author.Kind)+" "+r.Author.ClientName)
		}
		over, err := tx.FieldOverrides(ctx, e.ws, id)
		for i := range over {
			overrides = append(overrides, over[i].Field()+" "+over[i].Revision().String())
		}
		return err
	})
	c.Assert(err, qt.IsNil)
	return edges, overrides
}

func (e *provenanceEnv) origins(c *qt.C, id domain.TaskID) domain.NoteOrigins {
	c.Helper()
	n, err := e.svc.NoteOrigins(bounded(c), e.owner, application.GetTask{Workspace: e.ws, ID: id})
	c.Assert(err, qt.IsNil)
	return n
}

// TestProvenanceOfTheTaskCommands runs each kind of command on the real
// store and reads back what its provenance rule wrote.
func TestProvenanceOfTheTaskCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	id := e.f.taskID()
	explicitAcme := domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme}
	_, err := e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Plan", Organization: explicitAcme,
	})
	c.Assert(err, qt.IsNil)
	edges, overrides := e.provenance(c, id)
	c.Assert(edges, qt.DeepEquals, []string{" explicit " + e.acme.String() + " 0-1 local taskline-cli"})
	c.Assert(overrides, qt.DeepEquals, []string{"organization 1"})
	n := e.origins(c, id)
	c.Assert([]bool{n.OrganizationKeyEligible(e.acme), n.OrganizationKeyEligible(e.beta)}, qt.DeepEquals, []bool{true, false})

	e.assign(c, id, 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta})
	e.assign(c, id, 2, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta})
	_, err = e.svc.UpdateTask(bounded(t), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: 2, Patch: domain.TaskPatch{Title: domain.Set("Plan it")},
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.MoveTask(bounded(t), e.owner, application.MoveTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: 3, Group: e.work,
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.CompleteTask(bounded(t), e.owner, application.CompleteTask{Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: 4})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.TransitionTask(bounded(t), e.owner, application.TransitionTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: 5, Transition: domain.Transition{Action: domain.ActionArchive},
	})
	c.Assert(err, qt.IsNil)
	edges, overrides = e.provenance(c, id)
	c.Assert(edges, qt.DeepEquals, []string{
		" explicit " + e.acme.String() + " 0-1 local taskline-cli",
		"organization explicit " + e.beta.String() + " 1-2 local taskline-cli",
	}, qt.Commentf("the unchanged assignment and the archive write no edge"))
	c.Assert(overrides, qt.DeepEquals, []string{"group_id 4", "organization 2", "status 5", "title 3"})
	n = e.origins(c, id)
	c.Assert([]bool{n.OrganizationKeyEligible(e.acme), n.OrganizationKeyEligible(e.beta)}, qt.DeepEquals, []bool{false, true},
		qt.Commentf("the explicit Beta survives the move into Acme's group"))

	e.assign(c, id, 6, domain.Inherited())
	edges, overrides = e.provenance(c, id)
	c.Assert(edges[2], qt.Equals, "organization inherited  6-7 local taskline-cli")
	c.Assert(overrides, qt.DeepEquals, []string{"group_id 4", "status 5", "title 3"}, qt.Commentf("a reset removes the override"))
	n = e.origins(c, id)
	c.Assert(n.Effective == e.acme, qt.IsTrue, qt.Commentf("inherited from Acme's group"))
	c.Assert([]bool{n.OrganizationKeyEligible(e.acme), n.OrganizationKeyEligible(e.beta)}, qt.DeepEquals, []bool{true, false})
}

// TestEvidenceKeepsItsOrigin plants evidence collected from Acme, as
// acquisition will, and assigns the task to Beta: Beta's key is refused
// for the Acme origin and Acme's for the effective organization.
func TestEvidenceKeepsItsOrigin(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	id := e.f.taskID()
	_, err := e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Captured", Group: e.work,
	})
	c.Assert(err, qt.IsNil)
	origin, edge := e.f.taskID().String(), e.f.taskID().String()
	at, owner := "2026-11-26T08:00:00.000000Z", e.s.Info().Owner.String()
	_, err = e.f.raw().ExecContext(bounded(t), `INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope,
		organization_id) VALUES (?, ?, 'connector', 'slack:acme/C042', ?, 'organization', ?)`, e.ws.String(), origin, at, e.acme.String())
	c.Assert(err, qt.IsNil)
	for range 2 {
		_, err = e.f.raw().ExecContext(bounded(t), `INSERT INTO provenance_edges (workspace_id, id, task_id, field, relation,
			source_origin_id, actor_id, client_kind, input_revision, output_revision, created_at)
			VALUES (?, ?, ?, 'details', 'copied', ?, ?, 'system', 1, 1, ?)`, e.ws.String(), edge, id.String(), origin, owner, at)
		c.Assert(err, qt.IsNil)
		edge = e.f.taskID().String()
	}
	n := e.origins(c, id)
	c.Assert(n.Origins.Origins(), qt.HasLen, 1, qt.Commentf("two edges of one origin: %+v", n.Origins.Origins()))
	c.Assert(n.OrganizationKeyEligible(e.acme), qt.IsTrue)

	e.assign(c, id, 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta})
	n = e.origins(c, id)
	c.Assert(n.Origins.Mixed(), qt.IsTrue, qt.Commentf("Acme's evidence and Beta's typed title"))
	c.Assert([]bool{n.OrganizationKeyEligible(e.acme), n.OrganizationKeyEligible(e.beta), n.GeneralKeyEligible()},
		qt.DeepEquals, []bool{false, false, true})

	_, err = e.svc.MoveTask(bounded(t), e.owner, application.MoveTask{Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: 2})
	c.Assert(err, qt.IsNil)
	e.assign(c, id, 3, domain.Inherited())
	n = e.origins(c, id)
	c.Assert(n.Effective.IsZero(), qt.IsTrue, qt.Commentf("inherited in Inbox is personal"))
	c.Assert([]bool{n.OrganizationKeyEligible(e.acme), n.OrganizationKeyEligible(e.beta)}, qt.DeepEquals, []bool{false, false})
}

// TestProvenanceIsKeptAsWritten checks the store's own guards: an origin
// and an edge are never changed, an edge of a task that is not deleted is
// never removed, nor an origin that an edge names, and an edge whose
// relation, origin, field and assignment do not fit together is refused.
func TestProvenanceIsKeptAsWritten(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	id := e.f.taskID()
	_, err := e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Kept"})
	c.Assert(err, qt.IsNil)
	origin, at, owner, ws := e.f.taskID().String(), "2026-11-26T08:00:00.000000Z", e.s.Info().Owner.String(), e.ws.String()
	db := foreignKeys(c, e.f)
	_, err = db.ExecContext(bounded(t), `INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope)
		VALUES (?, ?, 'agent_cli', 'cli:work', ?, 'personal')`, ws, origin, at)
	c.Assert(err, qt.IsNil)

	insert := `INSERT INTO provenance_edges (workspace_id, id, task_id, field, relation, source_origin_id, actor_id, client_kind,
		input_revision, output_revision, organization_assignment, organization_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'local', 1, 1, ?, ?, ?)`
	null := any(nil)
	tests := []struct {
		name                 string
		field, relation      any
		origin, assign, orgn any
	}{
		{"a manual edge with an origin", "title", "manual", origin, null, null},
		{"a copy without its origin", "title", "copied", null, null, null},
		{"a quote without its origin", "details", "quoted", null, null, null},
		{"an assignment on a derived edge", "organization", "derived", origin, "explicit", null},
		{"an assignment on the title", "title", "manual", null, "inherited", null},
		{"an organization edge without the assignment", "organization", "manual", null, null, null},
		{"an inherited assignment with an organization", "organization", "manual", null, "inherited", e.acme.String()},
		{"an organization without an assignment", "", "manual", null, null, e.acme.String()},
		{"an unknown field", "sort_key", "manual", null, null, null},
		{"an unknown relation", "title", "pasted", null, null, null},
		{"another workspace's organization", "organization", "manual", null, "explicit", e.f.orgID().String()},
	}
	for _, tc := range tests {
		field := tc.field
		if field == "" {
			field = null
		}
		_, err = db.ExecContext(bounded(t), insert, ws, e.f.taskID().String(), id.String(), field, tc.relation, tc.origin, owner,
			tc.assign, tc.orgn, at)
		c.Assert(err, qt.ErrorMatches, "(?s).*(CHECK|FOREIGN KEY) constraint failed.*", qt.Commentf("%s", tc.name))
	}
	_, err = db.ExecContext(bounded(t), insert, ws, e.f.taskID().String(), e.f.taskID().String(), "title", "manual", null, owner,
		null, null, at)
	c.Assert(err, qt.ErrorMatches, ".*FOREIGN KEY constraint failed.*", qt.Commentf("an edge of a task the workspace lacks"))
	_, err = db.ExecContext(bounded(t), insert, ws, e.f.taskID().String(), id.String(), "details", "copied", origin, owner, null, null, at)
	c.Assert(err, qt.IsNil, qt.Commentf("a copy that names its origin"))

	// The task is not deleted, and an edge names the origin.
	for _, q := range []struct{ sql, msg string }{
		{`UPDATE source_origins SET scope = 'unknown'`, "a source origin is never changed"},
		{`DELETE FROM source_origins`, "a source origin is removed only when no provenance edge refers to it"},
		{`UPDATE provenance_edges SET organization_id = NULL, organization_assignment = 'inherited'`, "a provenance edge is never changed"},
		{`DELETE FROM provenance_edges`, "a provenance edge is removed only with its deleted task"},
	} {
		_, err = db.ExecContext(bounded(t), q.sql)
		c.Assert(err, qt.ErrorMatches, ".*"+q.msg+".*", qt.Commentf("%s", q.sql))
	}
}

// TestCorruptProvenanceIsRefused reads an edge, an override and a source
// origin that another tool stored with a time this build cannot read:
// each read reports corrupt data and names the row. A write the store
// could not run names the override it was for.
func TestCorruptProvenanceIsRefused(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	id := e.f.taskID()
	_, err := e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Kept"})
	c.Assert(err, qt.IsNil)
	origin, edge, owner, ws := e.f.taskID().String(), e.f.taskID().String(), e.s.Info().Owner.String(), e.ws.String()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope)
			VALUES (?, ?, 'agent_cli', 'cli:work', 'yesterday', 'personal')`, []any{ws, origin}},
		{`INSERT INTO provenance_edges (workspace_id, id, task_id, field, relation, source_origin_id, actor_id, client_kind,
			input_revision, output_revision, created_at)
			VALUES (?, ?, ?, 'details', 'copied', ?, ?, 'system', 1, 1, 'yesterday')`, []any{ws, edge, id.String(), origin, owner}},
		{`INSERT INTO field_overrides (workspace_id, task_id, field, actor_id, client_kind, revision, created_at)
			VALUES (?, ?, 'title', ?, 'local', 1, 'yesterday')`, []any{ws, id.String(), owner}},
	} {
		_, err = e.f.raw().ExecContext(bounded(t), q.sql, q.args...)
		c.Assert(err, qt.IsNil)
	}

	reads := []struct {
		name string
		read func(context.Context, application.ReadTx) error
		msg  string
	}{
		{"an edge", func(ctx context.Context, tx application.ReadTx) (err error) {
			_, err = tx.ProvenanceEdges(ctx, e.ws, id)
			return err
		}, "read provenance edge " + edge + ": .*"},
		{"an override", func(ctx context.Context, tx application.ReadTx) (err error) {
			_, err = tx.FieldOverrides(ctx, e.ws, id)
			return err
		}, "read the title override of task " + id.String() + ": .*"},
		{"a source origin", func(ctx context.Context, tx application.ReadTx) (err error) {
			_, err = tx.EvidenceOrigins(ctx, e.ws, id)
			return err
		}, "read source origin " + origin + ": .*"},
	}
	for _, r := range reads {
		err = e.s.View(bounded(t), r.read)
		assertCorrupt(c, err)
		c.Assert(err, qt.ErrorMatches, r.msg, qt.Commentf("%s", r.name))
	}

	o, err := domain.NewFieldOverride(domain.FieldOverrideRecord{
		WorkspaceID: e.ws, TaskID: id, Field: "urgency", Author: domain.Author{Principal: e.s.Info().Owner, Kind: domain.ClientLocal},
		Revision: 1, At: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
	})
	c.Assert(err, qt.IsNil)
	writes := []struct {
		name  string
		write func(context.Context, application.Tx) error
	}{
		{"save", func(ctx context.Context, tx application.Tx) error { return tx.SaveFieldOverride(ctx, o) }},
		{"delete", func(ctx context.Context, tx application.Tx) error {
			return tx.DeleteFieldOverride(ctx, e.ws, id, "urgency")
		}},
	}
	for _, w := range writes {
		err = write(c, e.s, func(ctx context.Context, tx application.Tx) error {
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			return w.write(canceled, tx)
		})
		c.Assert(err, qt.ErrorIs, context.Canceled)
		c.Assert(err, qt.ErrorMatches, w.name+" the urgency override of task "+id.String()+": context canceled")
	}
}

// TestPersonalSourcesAllowedIsStored sets and clears the setting and
// reads it back; it starts off.
func TestPersonalSourcesAllowedIsStored(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	allowed := func() bool {
		orgs, err := e.svc.ListOrganizations(bounded(c), e.owner, e.ws)
		c.Assert(err, qt.IsNil)
		for _, o := range orgs {
			if o.ID() == e.acme {
				return o.PersonalSourcesAllowed()
			}
		}
		c.Fatalf("no Acme")
		return false
	}
	c.Assert(allowed(), qt.IsFalse)
	for i, want := range []bool{true, false} {
		res, err := e.svc.UpdateOrganization(bounded(t), e.owner, application.UpdateOrganization{
			Workspace: e.ws, Key: e.f.key(), ID: e.acme, ExpectedRevision: domain.Revision(i + 1),
			Patch: domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(want)},
		})
		c.Assert(err, qt.IsNil)
		c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
		c.Assert(allowed(), qt.Equals, want)
	}
	c.Assert(column[string](c, e.f.raw(), `SELECT fields FROM (SELECT json_extract(affected, '$[0].fields') AS fields
		FROM audit_records WHERE command_type = 'organizations.update')`), qt.DeepEquals,
		[]string{`["personal_sources_allowed"]`, `["personal_sources_allowed"]`})
}

// TestAssignmentRacesAMove sends an assignment and a move of the same task
// at the same revision, many times over. One commits first and the other
// gets a revision conflict, then commits at the new revision. Whichever
// order they took, the task, its provenance and its overrides match that
// one serial order.
func TestAssignmentRacesAMove(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	beta := domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta}
	orders := map[string]int{}
	for i := range 12 {
		id := e.f.taskID()
		_, err := e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{
			Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Race " + strconv.Itoa(i),
		})
		c.Assert(err, qt.IsNil)
		assign := func(rev domain.Revision) error {
			_, err := e.svc.AssignTaskOrganization(bounded(t), e.owner, application.AssignTaskOrganization{
				Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: rev, Organization: beta,
			})
			return err
		}
		move := func(rev domain.Revision) error {
			_, err := e.svc.MoveTask(bounded(t), e.owner, application.MoveTask{
				Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: rev, Group: e.work,
			})
			return err
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var assignErr, moveErr error
		wg.Go(func() { <-start; assignErr = assign(1) })
		wg.Go(func() { <-start; moveErr = move(1) })
		close(start)
		wg.Wait()
		c.Assert(assignErr == nil, qt.Not(qt.Equals), moveErr == nil, qt.Commentf("exactly one wins: %v, %v", assignErr, moveErr))
		lost, first := moveErr, "assign"
		if assignErr != nil {
			lost, first = assignErr, "move"
		}
		conflict, ok := errors.AsType[*application.RevisionConflictError](lost)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%v", lost))
		c.Assert(conflict.ConflictingFields, qt.IsNil, qt.Commentf("the winner set another field"))
		if first == "assign" {
			c.Assert(move(2), qt.IsNil)
		} else {
			c.Assert(assign(2), qt.IsNil)
		}
		orders[first]++

		edges, overrides := e.provenance(c, id)
		wantEdge := "organization explicit " + e.beta.String() + " 1-2 local taskline-cli"
		wantOverrides := []string{"group_id 3", "organization 2"}
		if first == "move" {
			wantEdge = "organization explicit " + e.beta.String() + " 2-3 local taskline-cli"
			wantOverrides = []string{"group_id 2", "organization 3"}
		}
		c.Assert(edges, qt.DeepEquals, []string{" inherited  0-1 local taskline-cli", wantEdge}, qt.Commentf("%s first", first))
		c.Assert(overrides, qt.DeepEquals, wantOverrides, qt.Commentf("%s first", first))
		n := e.origins(c, id)
		c.Assert(n.Effective == e.beta, qt.IsTrue, qt.Commentf("%s first", first))
		c.Assert([]bool{n.OrganizationKeyEligible(e.beta), n.OrganizationKeyEligible(e.acme)}, qt.DeepEquals, []bool{true, false})
	}
	c.Logf("orders: %v", orders)
}

// TestUpgradeFromSchema8 upgrades a store with an organization and tasks
// that schema 8 holds, written with its columns. Every organization
// reads with personal_sources_allowed off. Each task gets the manual edge
// of its creation, by its creator as the system, so it counts as typed
// content and routes by its effective organization as before, and the
// next assignment adds an edge after it. A task that another tool writes
// later without a creation edge has content of unknown origin, and no
// organization key takes it.
func TestUpgradeFromSchema8(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:8]
	v8, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v8.Info()
	c.Assert(v8.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 8)

	ws, owner, at := info.Workspace.String(), info.Owner.String(), "2026-11-26T08:00:00.000000Z"
	acme, explicit, inherited := f.orgID(), f.taskID(), f.taskID()
	db := foreignKeys(c, f)
	_, err = db.ExecContext(bounded(t), `INSERT INTO organizations (workspace_id, id, revision, name, name_key, created_at,
		created_by, updated_at, updated_by) VALUES (?, ?, 1, 'Acme', 'acme', ?, ?, ?, ?)`, ws, acme.String(), at, owner, at, owner)
	c.Assert(err, qt.IsNil)
	for _, task := range []struct {
		id         domain.TaskID
		key, org   string
		assignment string
	}{{explicit, "V", acme.String(), "explicit"}, {inherited, "k", "", "inherited"}} {
		_, err = db.ExecContext(bounded(t), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency, created_at,
			created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind, sort_key, organization_assignment,
			organization_id) VALUES (?, ?, 1, 'Old', 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', ?, ?, ?)`,
			ws, task.id.String(), at, owner, at, owner, task.key, task.assignment, sql.NullString{String: task.org, Valid: task.org != ""})
		c.Assert(err, qt.IsNil)
	}

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	svc := f.service(upgraded)
	actor := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
	orgs, err := svc.ListOrganizations(bounded(t), actor, info.Workspace)
	c.Assert(err, qt.IsNil)
	c.Assert(orgs, qt.HasLen, 1)
	c.Assert(orgs[0].PersonalSourcesAllowed(), qt.IsFalse)

	route := func(id domain.TaskID) domain.NoteOrigins {
		c.Helper()
		n, readErr := svc.NoteOrigins(bounded(t), actor, application.GetTask{Workspace: info.Workspace, ID: id})
		c.Assert(readErr, qt.IsNil)
		return n
	}
	edges := func(id domain.TaskID) []string {
		c.Helper()
		return column[string](c, f.raw(), `SELECT ifnull(field, '-') || ' ' || relation || ' ' || input_revision || '-' ||
			output_revision || ' ' || client_kind || ' ' || ifnull(run_ref, '-') || ' ' || ifnull(organization_assignment, '-') ||
			' ' || (actor_id = ?) || ' ' || created_at FROM provenance_edges WHERE task_id = ? ORDER BY output_revision`,
			owner, id.String())
	}
	creation := "- manual 0-1 system migration 0011 - 1 " + at
	for _, id := range []domain.TaskID{explicit, inherited} {
		c.Assert(edges(id), qt.DeepEquals, []string{creation})
	}
	n := route(explicit)
	c.Assert(n.OrganizationKeyEligible(acme), qt.IsTrue, qt.Commentf("typed content of Acme: %+v", n.Origins.Origins()))
	n = route(inherited)
	c.Assert(n.Effective.IsZero(), qt.IsTrue)
	c.Assert(slices.Equal(n.Origins.Origins(), []domain.Origin{domain.PersonalOrigin()}), qt.IsTrue)

	_, err = svc.AssignTaskOrganization(bounded(t), actor, application.AssignTaskOrganization{
		Workspace: info.Workspace, Key: f.key(), ID: inherited, ExpectedRevision: 1,
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme},
	})
	c.Assert(err, qt.IsNil)
	got := edges(inherited)
	c.Assert(got, qt.HasLen, 2)
	c.Assert(got[0], qt.Equals, creation)
	c.Assert(got[1], qt.Matches, "organization manual 1-2 local - explicit 1 .*")
	c.Assert(route(inherited).OrganizationKeyEligible(acme), qt.IsTrue)

	unattributed := f.taskID()
	_, err = db.ExecContext(bounded(t), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency, created_at,
		created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind, sort_key, organization_assignment,
		organization_id) VALUES (?, ?, 1, 'Later', 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', 'x', 'explicit', ?)`,
		ws, unattributed.String(), at, owner, at, owner, acme.String())
	c.Assert(err, qt.IsNil)
	n = route(unattributed)
	c.Assert(n.Effective == acme, qt.IsTrue)
	c.Assert(slices.Equal(n.Origins.Origins(), []domain.Origin{domain.UnknownOrigin()}), qt.IsTrue, qt.Commentf("%+v", n))
	c.Assert(n.OrganizationKeyEligible(acme), qt.IsFalse, qt.Commentf("a task without a creation edge fails closed"))
}

// TestUpgradeFromSchema9 upgrades a store that schema 9 holds: a task the
// core made since 0009 keeps its own creation edge alone, and a task that
// came through 0009 without one gets the creation edge of migration 0011.
// Both tasks are written with the columns of schema 9, since the current
// core reads columns that later migrations add.
func TestUpgradeFromSchema9(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:9]
	v9, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v9.Info()
	c.Assert(info.SchemaVersion, qt.Equals, 9)
	c.Assert(v9.Close(), qt.IsNil)

	ws, owner, at := info.Workspace.String(), info.Owner.String(), "2026-11-26T08:00:00.000000Z"
	db := foreignKeys(c, f)
	insertTask := func(id domain.TaskID, title string) {
		c.Helper()
		_, insertErr := db.ExecContext(bounded(t), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency,
			created_at, created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind, sort_key,
			organization_assignment) VALUES (?, ?, 1, ?, 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', 'k', 'inherited')`,
			ws, id.String(), title, at, owner, at, owner)
		c.Assert(insertErr, qt.IsNil)
	}
	// The core of schema 9 writes a task with the manual edge of its
	// creation, which records the assignment it was created with.
	typed := f.taskID()
	insertTask(typed, "Typed")
	_, err = db.ExecContext(bounded(t), `INSERT INTO provenance_edges (workspace_id, id, task_id, field, relation, actor_id,
		client_kind, input_revision, output_revision, organization_assignment, created_at)
		VALUES (?, '0b8c4e2a-6d1f-4a3b-9c5e-7f2a1d0e9b84', ?, NULL, 'manual', ?, 'local', 0, 1, 'inherited', ?)`,
		ws, typed.String(), owner, at)
	c.Assert(err, qt.IsNil)
	old := f.taskID()
	insertTask(old, "Old")

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	creations := func(id domain.TaskID) []string {
		c.Helper()
		return column[string](c, f.raw(), `SELECT relation || ' ' || client_kind || ' ' || ifnull(run_ref, '-')
			FROM provenance_edges WHERE task_id = ? AND field IS NULL`, id.String())
	}
	c.Assert(creations(typed), qt.DeepEquals, []string{"manual local -"})
	c.Assert(creations(old), qt.DeepEquals, []string{"manual system migration 0011"})
}
