package application_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// TestAgentsCategorizeWithoutApproval checks the owner's rule that CLI and
// MCP clients assign organizations without a manual approval: an MCP
// client with the write scope creates and renames organizations and
// creates, edits and moves groups, and each command applies at once.
func TestAgentsCategorizeWithoutApproval(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	_, tok := e.register("codex-personal", 0)
	agent := e.login("codex-personal", tok)
	ctx := t.Context()

	res, err := e.svc.CreateOrganization(ctx, agent, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "Acme"})
	c.Assert(err, qt.IsNil)
	acme := orgOf(c, res)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	res, err = e.svc.RenameOrganization(ctx, agent, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: acme.ID(), ExpectedRevision: 1, Name: "Acme Synthetic",
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)

	res, err = e.svc.CreateGroup(ctx, agent, application.CreateGroup{Workspace: e.ws, Key: e.key(), Name: "Work", Organization: acme.ID()})
	c.Assert(err, qt.IsNil)
	work := groupOf(c, res)
	c.Assert(work.Organization, qt.Equals, acme.ID())
	res, err = e.svc.CreateGroup(ctx, agent, application.CreateGroup{Workspace: e.ws, Key: e.key(), Name: "Home"})
	c.Assert(err, qt.IsNil)
	home := groupOf(c, res).Group
	res, err = e.svc.UpdateGroup(ctx, agent, application.UpdateGroup{
		Workspace: e.ws, Key: e.key(), ID: home.ID(), ExpectedRevision: 1,
		Patch: domain.GroupPatch{Organization: domain.Set(acme.ID())},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Organization, qt.Equals, acme.ID())
	res, err = e.svc.MoveGroup(ctx, agent, application.MoveGroup{
		Workspace: e.ws, Key: e.key(), ID: home.ID(), ExpectedRevision: 2, Parent: work.Group.ID(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	audit := e.lastAudit()
	c.Assert(audit.ClientKind, qt.Equals, application.ClientMCP)
	c.Assert(audit.ClientName, qt.Equals, "codex-personal")

	groups, err := e.svc.ListGroups(ctx, agent, application.ListGroups{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(names(groups), qt.DeepEquals, []string{"Work", "Work/Home"})
	orgs, err := e.svc.ListOrganizations(ctx, agent, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(orgs, qt.HasLen, 1)
}

// TestGroupAndOrganizationDenialsAreAudited refuses group and organization
// commands to MCP clients and checks the targets their denials keep: a
// group or an organization that exists, nothing for one that does not.
// Archiving and unarchiving groups are the owner's.
func TestGroupAndOrganizationDenialsAreAudited(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		work := e.root("Work")
		acme := e.createOrg("Acme")
		reader, tok := e.register("codex-reader", domain.ScopeRead)
		readOnly := e.login("codex-reader", tok)
		writer, tok := e.register("codex-writer", 0)
		agent := e.login("codex-writer", tok)
		start := e.store.snapshot()

		// Each denial starts a burst of its own, as in
		// [TestPolicyDenialsAreAudited].
		d := denier{e: e, agent: readOnly}
		owner := denier{e: e, agent: agent}
		rename := func(id domain.OrganizationID) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := e.svc.RenameOrganization(ctx, readOnly, application.RenameOrganization{
					Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Name: "x",
				})
				return err
			}
		}
		update := func(id domain.GroupID) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := e.svc.UpdateGroup(ctx, readOnly, application.UpdateGroup{
					Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Patch: domain.GroupPatch{Name: domain.Set("x")},
				})
				return err
			}
		}
		d.deny("o-1", rename(acme.ID()))
		d.deny("o-2", rename(e.orgID()))
		d.deny("o-3", func(ctx context.Context) error {
			_, err := e.svc.CreateOrganization(ctx, readOnly, application.CreateOrganization{Workspace: e.ws, Key: e.key(), Name: "x"})
			return err
		})
		d.deny("g-1", update(work.ID()))
		d.deny("g-2", update(e.groupID()))
		d.deny("g-3", func(ctx context.Context) error {
			_, err := e.svc.MoveGroup(ctx, readOnly, application.MoveGroup{Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: 1})
			return err
		})
		d.deny("g-4", func(ctx context.Context) error {
			_, err := e.svc.CreateGroup(ctx, readOnly, application.CreateGroup{Workspace: e.ws, Key: e.key(), Name: "x"})
			return err
		})
		owner.deny("g-5", func(ctx context.Context) error {
			_, err := e.svc.ArchiveGroup(ctx, agent, application.ChangeGroup{Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: 1})
			const refusal = "only the owner archives and unarchives groups, from the taskline command line"
			if !errors.Is(err, application.ErrForbidden) || err.Error() != refusal {
				return fmt.Errorf("unexpected refusal: %w", err)
			}
			return err
		})
		owner.deny("g-6", func(ctx context.Context) error {
			_, err := e.svc.UnarchiveGroup(ctx, agent, application.ChangeGroup{})
			return err
		})

		state := e.store.snapshot()
		var rows []string
		for _, r := range state.audits[len(start.audits):] {
			row := []string{r.ClientName, r.CommandType, string(r.Reason)}
			for _, a := range r.Affected {
				row = append(row, a.Kind+":"+a.ID)
			}
			rows = append(rows, strings.Join(row, " "))
		}
		c.Assert(rows, qt.DeepEquals, []string{
			"codex-reader organizations.rename missing_scope organization:" + acme.ID().String(),
			"codex-reader organizations.rename missing_scope",
			"codex-reader organizations.create missing_scope",
			"codex-reader groups.update missing_scope group:" + work.ID().String(),
			"codex-reader groups.update missing_scope",
			"codex-reader groups.move missing_scope group:" + work.ID().String(),
			"codex-reader groups.create missing_scope",
			"codex-writer groups.archive owner_only group:" + work.ID().String(),
			"codex-writer groups.unarchive owner_only",
		})
		c.Assert(reader.ID, qt.Not(qt.Equals), writer.ID)
		c.Assert(state.groups[work.ID()], qt.Equals, work, qt.Commentf("no denied command changed the group"))
		c.Assert(state.receipts, qt.HasLen, len(start.receipts))
		c.Assert(state.changes, qt.HasLen, len(start.changes))
	})
}

// TestAFailedGroupLookupRecordsNoDenial fails the lookup of the group or
// the organization a denied command names, as
// [TestAFailedTargetLookupRecordsNoDenial] does for tasks.
func TestAFailedGroupLookupRecordsNoDenial(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		run  func(e *clientEnv, agent application.Actor, g domain.GroupID, o domain.OrganizationID) func(context.Context) error
		log  string
	}{{
		name: "a group",
		run: func(e *clientEnv, agent application.Actor, g domain.GroupID, _ domain.OrganizationID) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := e.svc.ArchiveGroup(ctx, agent, application.ChangeGroup{Workspace: e.ws, Key: e.key(), ID: g, ExpectedRevision: 1})
				return err
			}
		},
		log: `command=groups.archive client_id=%s reason=owner_only target_kind=group`,
	}, {
		name: "an organization",
		run: func(e *clientEnv, agent application.Actor, _ domain.GroupID, o domain.OrganizationID) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := e.svc.RenameOrganization(ctx, agent, application.RenameOrganization{
					Workspace: e.ws, Key: e.key(), ID: o, ExpectedRevision: 1, Name: "x",
				})
				return err
			}
		},
		log: `command=organizations.rename client_id=%s reason=missing_scope target_kind=organization`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				var log bytes.Buffer
				e := newClientEnvWith(c, slog.New(slog.NewTextHandler(&log, nil)))
				errIO := errors.New("disk I/O error")
				g := e.root("Work")
				o := e.createOrg("Acme")
				_, tok := e.register("codex-personal", domain.ScopeRead)
				agent := e.login("codex-personal", tok)
				before := e.store.snapshot()

				e.store.lookup = errIO
				err := tc.run(e, agent, g.ID(), o.ID())(application.WithRequestID(t.Context(), "b-9"))
				synctest.Wait()
				e.store.lookup = nil
				c.Assert(err, qt.ErrorIs, application.ErrForbidden)
				c.Assert(e.store.snapshot(), qt.CmpEquals(append(cmpState, cmpopts.EquateEmpty())...), before)
				c.Assert(log.String(), qt.Matches, `(?s).*level=ERROR msg="write the audit record of a denied command" request_id=b-9 `+
					fmt.Sprintf(tc.log, agent.Client)+` denials=1 error=.*disk I/O error.*`)
			})
		})
	}
}
