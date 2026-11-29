package domain_test

import (
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func orgID(c *qt.C, n byte) domain.OrganizationID {
	c.Helper()
	id, err := domain.ParseOrganizationID("0a000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

func hex2(n byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[n>>4], digits[n&15]})
}

func newOrganization(c *qt.C) domain.Organization {
	c.Helper()
	f := fixed(c)
	o, err := domain.CreateOrganization(domain.NewOrganization{
		ID: orgID(c, 1), WorkspaceID: f.workspace, Name: "  Acme Synthetic ", At: created, By: f.owner,
	})
	c.Assert(err, qt.IsNil)
	return o
}

func TestCreateOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	o := newOrganization(c)
	at := time.Date(2026, 11, 26, 8, 30, 0, 123456000, time.UTC)
	c.Assert(o.Record(), qt.Equals, domain.OrganizationRecord{
		ID: orgID(c, 1), WorkspaceID: f.workspace, Revision: 1, Name: "Acme Synthetic", NameKey: "acme synthetic",
		CreatedAt: at, CreatedBy: f.owner, UpdatedAt: at, UpdatedBy: f.owner,
	})
	c.Assert(o.ID(), qt.Equals, orgID(c, 1))
	c.Assert(o.WorkspaceID(), qt.Equals, f.workspace)
	c.Assert(o.Revision(), qt.Equals, domain.Revision(1))
	c.Assert(o.Name(), qt.Equals, "Acme Synthetic")
	c.Assert(o.NameKey(), qt.Equals, "acme synthetic")
	c.Assert(domain.Organization{}.ChangedFields(o), qt.DeepEquals, []string{"name"})
}

func TestCreateOrganizationRefuses(t *testing.T) {
	t.Parallel()
	f := fixed(qt.New(t))
	ok := domain.NewOrganization{ID: orgID(qt.New(t), 1), WorkspaceID: f.workspace, Name: "Acme", At: created, By: f.owner}
	tests := []struct {
		name   string
		edit   func(*domain.NewOrganization)
		field  string
		reason string
	}{
		{"no ID", func(n *domain.NewOrganization) { n.ID = domain.OrganizationID{} }, "id", domain.ReasonRequired},
		{"no workspace", func(n *domain.NewOrganization) { n.WorkspaceID = domain.WorkspaceID{} }, "workspace_id", domain.ReasonRequired},
		{"no actor", func(n *domain.NewOrganization) { n.By = domain.PrincipalID{} }, "actor", domain.ReasonRequired},
		{"no name", func(n *domain.NewOrganization) { n.Name = " " }, "name", domain.ReasonRequired},
		{"a name of two lines", func(n *domain.NewOrganization) { n.Name = "a\u2028b" }, "name", domain.ReasonInvalidText},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			in := ok
			tc.edit(&in)
			_, err := domain.CreateOrganization(in)
			assertFieldError(c, err, tc.field, tc.reason)
		})
	}
	_, err := domain.CreateOrganization(domain.NewOrganization{WorkspaceID: f.workspace, By: f.owner, Name: "x"})
	qt.Assert(t, err, qt.ErrorMatches, "id: the organization ID is missing")
}

func TestRenameOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	o := newOrganization(c)
	later := created.Add(time.Hour)
	next, changed, err := o.Rename("  ACME Synthetic Ltd ", later, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"name"})
	c.Assert(next.Name(), qt.Equals, "ACME Synthetic Ltd")
	c.Assert(next.ID(), qt.Equals, o.ID(), qt.Commentf("a rename keeps the identity"))
	c.Assert(next.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(next.Record().UpdatedAt, qt.Equals, domain.Instant(later))
	c.Assert(next.Record().UpdatedBy, qt.Equals, f.other)
	c.Assert(next.Record().CreatedAt, qt.Equals, o.Record().CreatedAt)
	c.Assert(o.ChangedFields(next), qt.DeepEquals, []string{"name"})

	same, changed, err := next.Rename(" ACME Synthetic Ltd", later.Add(time.Hour), f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(same, qt.Equals, next, qt.Commentf("the same name changes nothing"))
	c.Assert(next.ChangedFields(same), qt.IsNil)

	recased, changed, err := next.Rename("acme synthetic ltd", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"name"}, qt.Commentf("a change of case is a rename"))
	c.Assert(recased.NameKey(), qt.Equals, next.NameKey())

	// A stored key is computed again only for a new name.
	r := next.Record()
	r.NameKey = "ACME SYNTHETIC LTD"
	drifted, err := domain.RestoreOrganization(r)
	c.Assert(err, qt.IsNil)
	kept, _, err := drifted.Rename("ACME Synthetic Ltd", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(kept.NameKey(), qt.Equals, "ACME SYNTHETIC LTD")
	renamed, _, err := drifted.Rename("Acme", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(renamed.NameKey(), qt.Equals, "acme")

	_, _, err = o.Rename("\u200b", later, f.owner)
	assertFieldError(c, err, "name", domain.ReasonRequired)
	_, _, err = o.Rename("Acme", later, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
}

func allowPersonal(v bool) domain.OrganizationPatch {
	return domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(v)}
}

func TestUpdateOrganizationSettings(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	o := newOrganization(c)
	c.Assert(o.PersonalSourcesAllowed(), qt.IsFalse, qt.Commentf("off for a new organization"))
	later := created.Add(time.Hour)
	on, changed, err := o.Update(allowPersonal(true), later, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"personal_sources_allowed"})
	c.Assert(on.PersonalSourcesAllowed(), qt.IsTrue)
	c.Assert(on.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(on.Record().UpdatedAt, qt.Equals, domain.Instant(later))
	c.Assert(on.Record().UpdatedBy, qt.Equals, f.other)
	c.Assert(on.Name(), qt.Equals, o.Name())
	c.Assert(o.ChangedFields(on), qt.DeepEquals, []string{"personal_sources_allowed"})

	for _, p := range []domain.OrganizationPatch{allowPersonal(true), {}} {
		var same domain.Organization
		same, changed, err = on.Update(p, later.Add(time.Hour), f.owner)
		c.Assert(err, qt.IsNil)
		c.Assert(changed, qt.IsNil)
		c.Assert(same, qt.Equals, on, qt.Commentf("the same value, or none, changes nothing"))
	}

	renamed, _, err := on.Rename("Beta Synthetic", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(renamed.PersonalSourcesAllowed(), qt.IsTrue, qt.Commentf("a rename keeps the setting"))
	c.Assert(o.ChangedFields(renamed), qt.DeepEquals, []string{"name", "personal_sources_allowed"})

	off, changed, err := renamed.Update(allowPersonal(false), later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"personal_sources_allowed"})
	c.Assert(off.PersonalSourcesAllowed(), qt.IsFalse)
	back, err := domain.RestoreOrganization(on.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, on)

	_, _, err = o.Update(allowPersonal(true), later, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
	cleared := domain.OrganizationPatch{PersonalSourcesAllowed: domain.Clear[bool]()}
	_, _, err = on.Update(cleared, later, f.owner)
	assertFieldError(c, err, "personal_sources_allowed", domain.ReasonRequired)
	assertFieldError(c, cleared.Check(), "personal_sources_allowed", domain.ReasonRequired)
	c.Assert(allowPersonal(false).Check(), qt.IsNil)
}

func TestRestoreOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	good := newOrganization(c).Record()
	local := good
	local.CreatedAt = good.CreatedAt.In(time.FixedZone("X", 7200))
	local.UpdatedAt = good.UpdatedAt.Add(1).In(time.FixedZone("Y", -3600))
	o, err := domain.RestoreOrganization(local)
	c.Assert(err, qt.IsNil)
	c.Assert(o.Record(), qt.Equals, good, qt.Commentf("instants are normalized to UTC microseconds"))

	// A stored name is read as stored, with its stored key: no rule that
	// reads this build's Unicode tables applies (TestRestoreGroup).
	for _, name := range []string{" Acme", "\u200b"} {
		r := good
		r.Name, r.NameKey = name, strings.Repeat("k", utf8.RuneCountInString(name))
		kept, err := domain.RestoreOrganization(r)
		c.Assert(err, qt.IsNil, qt.Commentf("%q", name))
		c.Assert(kept.Record(), qt.Equals, r)
	}

	tests := []struct {
		name string
		edit func(*domain.OrganizationRecord)
		msg  string
	}{
		{"revision 0", func(r *domain.OrganizationRecord) { r.Revision = 0 }, "the revision 0 is below 1"},
		{"no creation time", func(r *domain.OrganizationRecord) { r.CreatedAt = time.Time{} }, "a creation or update time is missing"},
		{"no update time", func(r *domain.OrganizationRecord) { r.UpdatedAt = time.Time{} }, "a creation or update time is missing"},
		{"no updater", func(r *domain.OrganizationRecord) { r.UpdatedBy = domain.PrincipalID{} }, "the updating principal is missing"},
		{"no ID", func(r *domain.OrganizationRecord) { r.ID = domain.OrganizationID{} }, "id: the organization ID is missing"},
		{
			"no workspace", func(r *domain.OrganizationRecord) { r.WorkspaceID = domain.WorkspaceID{} },
			"workspace_id: the workspace ID is missing",
		},
		{"no creator", func(r *domain.OrganizationRecord) { r.CreatedBy = domain.PrincipalID{} }, "actor: the acting principal is missing"},
		{
			"a control character", func(r *domain.OrganizationRecord) { r.Name, r.NameKey = "Ac\tme", "ac\tme" },
			"name: the name contains a control character",
		},
		{
			"a name key of another length", func(r *domain.OrganizationRecord) { r.NameKey = "acme" },
			`the name key "acme" does not have as many characters as the name`,
		},
	}
	for _, tc := range tests {
		r := good
		tc.edit(&r)
		_, err := domain.RestoreOrganization(r)
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, `restore organization [0-9a-f-]*: `+regexp.QuoteMeta(tc.msg), qt.Commentf("%s", tc.name))
	}
}
