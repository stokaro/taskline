package application_test

import (
	"errors"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

func (e *env) orgID() domain.OrganizationID {
	e.c.Helper()
	id, err := domain.OrganizationIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

// createOrg creates an organization with the name and returns it.
func (e *env) createOrg(name string) domain.Organization {
	e.c.Helper()
	res, err := e.svc.CreateOrganization(e.c.Context(), e.actor, application.CreateOrganization{
		Workspace: e.ws, Key: e.key(), ID: e.orgID(), Name: name,
	})
	e.c.Assert(err, qt.IsNil)
	return orgOf(e.c, res)
}

func orgOf(c *qt.C, res application.MutationResult) domain.Organization {
	c.Helper()
	e, ok := res.Entity.(application.OrganizationEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return e.Organization
}

// lastAudit returns the newest audit record.
func (e *env) lastAudit() application.AuditRecord {
	e.c.Helper()
	audits := e.store.snapshot().audits
	e.c.Assert(audits, qt.Not(qt.HasLen), 0)
	return audits[len(audits)-1]
}

// changesSince returns the change records after the first n.
func (e *env) changesSince(n int) []application.ChangeRecord {
	e.c.Helper()
	return e.store.snapshot().changes[n:]
}

func TestCreateOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.orgID()
	cmd := application.CreateOrganization{Workspace: e.ws, Key: e.key(), ID: id, Name: "  Acme Synthetic "}
	res, err := e.svc.CreateOrganization(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, "organizations.create")
	c.Assert(res.CommitSeq, qt.Equals, int64(1))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "organization", ID: id.String(), Revision: 1}})
	o := orgOf(c, res)
	c.Assert(o.Name(), qt.Equals, "Acme Synthetic")
	c.Assert(o.Record().CreatedBy, qt.Equals, e.actor.Principal)
	c.Assert(o.Record().CreatedAt, qt.Equals, time.Date(2026, 11, 26, 8, 0, 0, int(time.Millisecond), time.UTC))

	state := e.store.snapshot()
	c.Assert(state.orgs[id], qt.Equals, o)
	c.Assert(state.changes, qt.CmpEquals(cmpDomain), []application.ChangeRecord{{
		Workspace: e.ws, Seq: 1, Kind: "organization", ID: id.String(), Revision: 1, Op: application.ChangeChanged,
		CommittedAt: o.Record().CreatedAt,
	}})
	audit := e.lastAudit()
	c.Assert(audit.CommandType, qt.Equals, "organizations.create")
	c.Assert(audit.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(audit.Affected, qt.DeepEquals, []application.AuditEntry{
		{Kind: "organization", ID: id.String(), Before: 0, After: 1, Fields: []string{"name"}},
	}, qt.Commentf("the audit names the field, never the value"))

	again, err := e.svc.CreateOrganization(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(orgOf(c, again), qt.Equals, o)
	c.Assert(e.store.snapshot().orgs, qt.HasLen, 1)

	cmd.Name = "Other"
	_, err = e.svc.CreateOrganization(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
}

func TestCreateOrganizationGeneratesAMissingID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	res, err := e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "Acme"})
	c.Assert(err, qt.IsNil)
	want, err := ids.NewSequence("service").NewUUID()
	c.Assert(err, qt.IsNil)
	c.Assert(orgOf(c, res).ID().UUID(), qt.Equals, want)

	boom := errors.New("entropy exhausted")
	svc := application.New(application.Config{Store: e.store, Clock: e.clock, IDs: failingIDs{boom}, Lineage: lineage})
	_, err = svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "x"})
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(err, qt.ErrorMatches, "generate an organization ID: entropy exhausted")
	svc = application.New(application.Config{Store: e.store, Clock: e.clock, IDs: fixedIDs{uuid.NewV7()}, Lineage: lineage})
	_, err = svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "x"})
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	c.Assert(err, qt.ErrorMatches, "generate an organization ID: .*")
}

func TestOrganizationNamesAreUniqueByKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	e.createOrg("Ёлка")
	decomposed := e.createOrg("Dvořák")
	composed := e.createOrg("Dvořák")
	c.Assert(composed.NameKey(), qt.Not(qt.Equals), decomposed.NameKey(), qt.Commentf("no normalization"))

	before := e.store.snapshot()
	_, err := e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{
		Workspace: e.ws, Key: e.key(), ID: e.orgID(), Name: " ёлка",
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, "name: another organization has this name")
	after := e.store.snapshot()
	c.Assert(after.orgs, qt.HasLen, len(before.orgs))
	c.Assert(after.receipts, qt.HasLen, len(before.receipts), qt.Commentf("a refusal stores no receipt"))

	// A name another workspace uses is free here.
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	_, err = e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: other, Key: e.key(), Name: "Ёлка"})
	c.Assert(err, qt.IsNil)
}

func TestCreateOrganizationRefusesATakenID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	o := e.createOrg("Acme")
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	_, err := e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{
		Workspace: other, Key: e.key(), ID: o.ID(), Name: "Globex",
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, "id: the organization ID is already in use")
	_, err = e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{
		Workspace: e.ws, Key: e.key(), ID: o.ID(), Name: "Globex",
	})
	c.Assert(err, qt.ErrorMatches, "id: the organization ID is already in use")
}

func TestCreateOrganizationRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	_, err := e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "a\u2028b"})
	c.Assert(err, qt.ErrorMatches, "name: the name contains a line or paragraph separator")
	_, err = e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Key: e.key(), Name: "Acme"})
	c.Assert(err, qt.ErrorMatches, "workspace_id: .*")
	_, err = e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: e.ws, Name: "Acme"})
	c.Assert(err, qt.ErrorMatches, "idempotency_key: .*")
	stranger := application.Actor{Principal: e.principal()}
	_, err = e.svc.CreateOrganization(t.Context(), stranger, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "Acme"})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a workspace the actor is not a member of does not exist for it"))
}

// TestOrganizationsPerWorkspaceAreCapped fills the workspace to the cap,
// one below it first.
func TestOrganizationsPerWorkspaceAreCapped(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	template := e.createOrg("template").Record()
	for i := range domain.MaxOrganizations - 2 {
		r := template
		r.ID, r.Name = e.orgID(), "org "+string(rune('a'+i%26))+uuid.NewV7().String()[:8]
		r.NameKey = domain.NameKey(r.Name)
		o, err := domain.RestoreOrganization(r)
		c.Assert(err, qt.IsNil)
		e.store.putOrganization(o)
	}
	last := e.createOrg("the last one")
	c.Assert(e.store.snapshot().orgs, qt.HasLen, domain.MaxOrganizations)
	_, err := e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "one more"})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, "workspace_id: the workspace has 500 organizations, the most it can hold")
	var fe *domain.FieldError
	c.Assert(errors.As(err, &fe), qt.IsTrue)
	c.Assert(fe.Reason, qt.Equals, domain.ReasonTooMany)

	// A rename is no new organization.
	_, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: last.ID(), ExpectedRevision: 1, Name: "the final one",
	})
	c.Assert(err, qt.IsNil)
}

func TestRenameOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	o := e.createOrg("Acme")
	e.createOrg("Globex")
	seen := len(e.store.snapshot().changes)
	cmd := application.RenameOrganization{Workspace: e.ws, Key: e.key(), ID: o.ID(), ExpectedRevision: 1, Name: " Acme Synthetic "}
	res, err := e.svc.RenameOrganization(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	renamed := orgOf(c, res)
	c.Assert(renamed.ID(), qt.Equals, o.ID(), qt.Commentf("a rename keeps the identity"))
	c.Assert(renamed.Name(), qt.Equals, "Acme Synthetic")
	c.Assert(renamed.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(e.store.snapshot().orgs[o.ID()], qt.Equals, renamed)
	c.Assert(e.changesSince(seen), qt.HasLen, 1)
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{
		{Kind: "organization", ID: o.ID().String(), Before: 1, After: 2, Fields: []string{"name"}},
	})

	// The same name again changes nothing and records no change.
	seen = len(e.store.snapshot().changes)
	res, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: o.ID(), ExpectedRevision: 2, Name: "Acme Synthetic",
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(orgOf(c, res), qt.Equals, renamed)
	c.Assert(e.changesSince(seen), qt.HasLen, 0)
	c.Assert(e.lastAudit().Reason, qt.Equals, application.ReasonUnchanged)

	// A change of case is a rename of the organization's own name.
	res, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: o.ID(), ExpectedRevision: 2, Name: "ACME SYNTHETIC",
	})
	c.Assert(err, qt.IsNil)
	c.Assert(orgOf(c, res).Revision(), qt.Equals, domain.Revision(3))

	_, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: o.ID(), ExpectedRevision: 3, Name: "GLOBEX",
	})
	c.Assert(err, qt.ErrorMatches, "name: another organization has this name")

	_, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: o.ID(), ExpectedRevision: 3, Name: "\u200b",
	})
	c.Assert(err, qt.ErrorMatches, "name: the name has only invisible characters")
}

func TestRenameOrganizationConflictsAndMisses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	o := e.createOrg("Acme")
	_, err := e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: o.ID(), ExpectedRevision: 2, Name: "Acme",
	})
	rc, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(rc.Expected, qt.Equals, domain.Revision(2))
	c.Assert(rc.Current, qt.Equals, application.Entity(application.OrganizationEntity{Organization: o}))
	c.Assert(err, qt.ErrorMatches, "expected revision 2, but the organization is at revision 1")
	c.Assert((&application.RevisionConflictError{Expected: 2}).Error(), qt.Equals,
		"expected revision 2, but the entity is at another revision", qt.Commentf("a conflict without the entity names none"))

	_, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: e.orgID(), ExpectedRevision: 1, Name: "Acme",
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)

	for name, cmd := range map[string]application.RenameOrganization{
		"workspace_id":      {Key: e.key(), ID: o.ID(), ExpectedRevision: 1},
		"idempotency_key":   {Workspace: e.ws, ID: o.ID(), ExpectedRevision: 1},
		"id":                {Workspace: e.ws, Key: e.key(), ExpectedRevision: 1},
		"expected_revision": {Workspace: e.ws, Key: e.key(), ID: o.ID()},
	} {
		cmd.Name = "Acme"
		_, err = e.svc.RenameOrganization(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorMatches, name+": .*")
	}

	boom := errors.New("disk on fire")
	e.store.lookup = boom
	_, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: o.ID(), ExpectedRevision: 1, Name: "Acme",
	})
	c.Assert(err, qt.ErrorIs, boom)
}

func TestListOrganizations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	orgs, err := e.svc.ListOrganizations(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(orgs, qt.HasLen, 0)

	zeta := e.createOrg("zeta")
	alpha := e.createOrg("Alpha")
	beta := e.createOrg("beta")
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	_, err = e.svc.CreateOrganization(t.Context(), e.actor, application.CreateOrganization{Workspace: other, Key: e.key(), Name: "Elsewhere"})
	c.Assert(err, qt.IsNil)

	orgs, err = e.svc.ListOrganizations(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(orgs, qt.CmpEquals(cmpDomain), []domain.Organization{alpha, beta, zeta})

	_, err = e.svc.ListOrganizations(t.Context(), e.actor, domain.WorkspaceID{})
	c.Assert(err, qt.ErrorMatches, "workspace_id: the workspace ID is missing")
	_, err = e.svc.ListOrganizations(t.Context(), application.Actor{Principal: e.principal()}, e.ws)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

// TestListOrganizationsBreaksTiesByID lists two organizations whose names
// have one key, as only a store left by another build can hold, by ID.
func TestListOrganizationsBreaksTiesByID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	first := e.createOrg("Acme")
	r := first.Record()
	r.ID, r.Name = e.orgID(), "ACME"
	second, err := domain.RestoreOrganization(r)
	c.Assert(err, qt.IsNil)
	e.store.putOrganization(second)
	low, high := first, second
	if high.ID().String() < low.ID().String() {
		low, high = high, low
	}
	orgs, err := e.svc.ListOrganizations(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(orgs, qt.CmpEquals(cmpDomain), []domain.Organization{low, high})
}
