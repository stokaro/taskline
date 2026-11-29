package domain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

func contactID(c *qt.C, n byte) domain.ContactID {
	c.Helper()
	id, err := domain.ParseContactID("0b000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

func methodID(c *qt.C, n byte) domain.ContactMethodID {
	c.Helper()
	id, err := domain.ParseContactMethodID("0d000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

func newContact(c *qt.C, methods ...domain.ContactMethod) domain.Contact {
	c.Helper()
	f := fixed(c)
	ct, err := domain.CreateContact(domain.NewContact{
		ID: contactID(c, 1), WorkspaceID: f.workspace, DisplayName: " Ada Synthetic ", Methods: methods, At: created, By: f.owner,
	})
	c.Assert(err, qt.IsNil)
	return ct
}

func TestCreateContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	ct := newContact(c, domain.ContactMethod{ID: methodID(c, 1), Kind: domain.ContactEmail, Value: " ada@example.test\t"})
	r := ct.Record()
	c.Assert(r.DisplayName, qt.Equals, "Ada Synthetic")
	c.Assert(r.Revision, qt.Equals, domain.Revision(1))
	c.Assert(slices.Equal(r.Methods, []domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactEmail, Value: "ada@example.test"}}),
		qt.IsTrue, qt.Commentf("%+v", r.Methods))
	c.Assert(r.CreatedBy, qt.Equals, f.owner)
	c.Assert(ct.ChangedFields(ct), qt.HasLen, 0)
	c.Assert(domain.Contact{}.ChangedFields(ct), qt.DeepEquals, []string{"display_name", "methods"})

	back, err := domain.RestoreContact(r)
	c.Assert(err, qt.IsNil)
	c.Assert(ct.ChangedFields(back), qt.HasLen, 0)
	c.Assert(back.ID(), qt.Equals, ct.ID())
	c.Assert(back.Record().CreatedAt, qt.Equals, r.CreatedAt)
}

func TestCreateContactRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	email := func(v string) []domain.ContactMethod {
		return []domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactEmail, Value: v}}
	}
	withUserInfo := userInfoURL("a", "b", "x.test")
	many := make([]domain.ContactMethod, domain.MaxContactMethods+1)
	for i := range many {
		many[i] = domain.ContactMethod{ID: methodID(c, byte(i+1)), Kind: domain.ContactPhone, Value: "1"}
	}
	for _, tc := range []struct {
		name, field string
		in          domain.NewContact
	}{
		{"no display name", "display_name", domain.NewContact{DisplayName: " "}},
		{"a long display name", "display_name", domain.NewContact{DisplayName: strings.Repeat("a", 201)}},
		{"a long organization name", "organization_name", domain.NewContact{DisplayName: "A", OrganizationName: strings.Repeat("a", 201)}},
		{"a long note", "note", domain.NewContact{DisplayName: "A", Note: strings.Repeat("a", 1001)}},
		{"a note with a control", "note", domain.NewContact{DisplayName: "A", Note: "a\x01"}},
		{"too many methods", "methods", domain.NewContact{DisplayName: "A", Methods: many}},
		{"a method without an ID", "methods[0].id", domain.NewContact{
			DisplayName: "A", Methods: []domain.ContactMethod{{Kind: domain.ContactEmail, Value: "a@b"}},
		}},
		{"two methods with one ID", "methods[1].id", domain.NewContact{DisplayName: "A", Methods: append(email("a@b"), email("c@d")...)}},
		{"an unknown kind", "methods[0].kind", domain.NewContact{
			DisplayName: "A", Methods: []domain.ContactMethod{{ID: methodID(c, 1), Kind: "fax", Value: "1"}},
		}},
		{"an empty value", "methods[0].value", domain.NewContact{DisplayName: "A", Methods: email(" ")}},
		{"a long value", "methods[0].value", domain.NewContact{DisplayName: "A", Methods: email(strings.Repeat("a", 316) + "@b.cd")}},
		{"an email without a domain", "methods[0].value", domain.NewContact{DisplayName: "A", Methods: email("ada@")}},
		{"an email without a local part", "methods[0].value", domain.NewContact{DisplayName: "A", Methods: email("@example.test")}},
		{"an email with a space", "methods[0].value", domain.NewContact{DisplayName: "A", Methods: email("a da@example.test")}},
		{"a phone with letters", "methods[0].value", domain.NewContact{
			DisplayName: "A", Methods: []domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactPhone, Value: "call me"}},
		}},
		{"a phone without digits", "methods[0].value", domain.NewContact{
			DisplayName: "A", Methods: []domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactPhone, Value: "+()"}},
		}},
		{"a URL with a password", "methods[0].value", domain.NewContact{
			DisplayName: "A", Methods: []domain.ContactMethod{{ID: methodID(c, 1), Kind: domain.ContactURL, Value: withUserInfo}},
		}},
	} {
		in := tc.in
		in.ID, in.WorkspaceID, in.At, in.By = contactID(c, 1), f.workspace, created, f.owner
		_, err := domain.CreateContact(in)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		field, ok := errors.AsType[*domain.FieldError](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%s: %v", tc.name, err))
		c.Assert(field.Field, qt.Equals, tc.field, qt.Commentf("%s", tc.name))
	}
	_, err := domain.CreateContact(domain.NewContact{WorkspaceID: f.workspace, DisplayName: "A", At: created, By: f.owner})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("no ID"))
}

func TestUpdateContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	ct := newContact(c, domain.ContactMethod{ID: methodID(c, 1), Kind: domain.ContactPhone, Value: "+1 555 0100"})

	same, changed, err := ct.Update(domain.ContactPatch{DisplayName: domain.Set("Ada Synthetic ")}, created, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.HasLen, 0)
	c.Assert(same.Revision(), qt.Equals, domain.Revision(1))

	next, changed, err := ct.Update(domain.ContactPatch{
		OrganizationName: domain.Set("Acme"), Note: domain.Set("Calls\nafter noon"), Methods: domain.Clear[[]domain.ContactMethod](),
	}, created, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"organization_name", "note", "methods"})
	c.Assert(next.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(next.Record().UpdatedBy, qt.Equals, f.other)
	c.Assert(next.Record().Methods, qt.HasLen, 0)
	c.Assert(ct.Record().Methods, qt.HasLen, 1, qt.Commentf("the contact is a value"))

	_, _, err = ct.Update(domain.ContactPatch{DisplayName: domain.Clear[string]()}, created, f.other)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, _, err = ct.Update(domain.ContactPatch{}, created, domain.PrincipalID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// TestDeleteContact checks the contact a delete leaves for the change
// feed and the receipt: one revision on, stamped by the delete, with its
// fields and methods as they were.
func TestDeleteContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	ct := newContact(c, domain.ContactMethod{ID: methodID(c, 1), Kind: domain.ContactPhone, Value: "+1 555 0100"})
	at := created.AddDate(0, 0, 1)

	gone, err := ct.Delete(at, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(gone.Revision(), qt.Equals, ct.Revision()+1)
	c.Assert(gone.Record().UpdatedAt, qt.Equals, domain.Instant(at))
	c.Assert(gone.Record().UpdatedBy, qt.Equals, f.other)
	c.Assert(gone.Record().CreatedAt, qt.Equals, ct.Record().CreatedAt)
	c.Assert(ct.ChangedFields(gone), qt.HasLen, 0)
	c.Assert(slices.Equal(gone.Record().Methods, ct.Record().Methods), qt.IsTrue)
	c.Assert(ct.Revision(), qt.Equals, domain.Revision(1), qt.Commentf("the contact is a value"))

	_, err = ct.Delete(at, domain.PrincipalID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestRestoreContactRefusesStoredRows(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := newContact(c).Record()
	for _, tc := range []struct {
		name string
		edit func(*domain.ContactRecord)
	}{
		{"no revision", func(r *domain.ContactRecord) { r.Revision = 0 }},
		{"a control in the name", func(r *domain.ContactRecord) { r.DisplayName = "A\x01" }},
		{"an empty organization name is none", nil},
		{"a control in the organization name", func(r *domain.ContactRecord) { r.OrganizationName = "\x01" }},
		{"an unknown method kind", func(r *domain.ContactRecord) {
			r.Methods = []domain.ContactMethod{{ID: methodID(c, 1), Kind: "fax", Value: "1"}}
		}},
		{"a method without an ID", func(r *domain.ContactRecord) {
			r.Methods = []domain.ContactMethod{{Kind: domain.ContactEmail, Value: "a@b"}}
		}},
		{"too many methods", func(r *domain.ContactRecord) { r.Methods = make([]domain.ContactMethod, 11) }},
	} {
		rec := r
		if tc.edit == nil {
			_, err := domain.RestoreContact(rec)
			c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.name))
			continue
		}
		tc.edit(&rec)
		_, err := domain.RestoreContact(rec)
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
	}
}

// userInfoURL returns an HTTPS URL of host with a user name and a
// password, which [domain.CheckWebURL] refuses.
func userInfoURL(user, password, host string) string {
	return "https://" + user + ":" + password + "@" + host + "/"
}

func TestCheckWebURL(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	withUserInfo := userInfoURL("u", "p", "example.test")
	for _, ok := range []string{
		"https://example.test", "HTTP://example.test/a?b=c#d", "https://example.test/?X-Amz-Signature=abc&X-Amz-Expires=60",
		"https://example.test/?token_type=bearer", "https://example.test:8443/a@b", "https://[2001:db8::1]:8443/",
		"https://b\u00fccher.test/", "https://example.test/?q=a+b&r=%41", "https://example.test?", "https://example.test/#section-2",
		"https://example.test/#/route?tab=1", "https://example.test/#token_type=bearer&state=s", "https://example.test/#%zz=1",
		"https://example.test/a?path=/b/c", "https://example.test/#!/inbox/42",
		"https://example.test/file?sv=2024-05-04&se=2026-12-01&sig=abc", "https://example.test/f?X-Amz-Signature=abc",
		"https://example.test/?keyword=x&codec=h264&sessions=2",
	} {
		c.Assert(domain.CheckWebURL(ok, "url"), qt.IsNil, qt.Commentf("%s", ok))
	}
	for _, bad := range []string{
		"", "example.test", "ftp://example.test", "https://", "https://u@example.test", withUserInfo,
		"https://example.test/a b", "https://example.test/?access_token=x", "https://example.test/?API_KEY=x",
		"https://example.test/?a=1&password=2", "https://example.test/?%zz", "javascript:alert(1)", "file:///etc/hosts",
		"https://example.test/?pass%77ord=1", "https://example.test/?x&PASSWORD", "https://example.test/?a=1;b=2",
		"https://example.test/?a%2", "https:example.test", "https://:443/", "https://example.test:80a/", "https://[::1/",
		"https://[]/", "https://ex<ample.test/", "https://ex%zzample.test/", "mailto:a@example.test", "https://@example.test/",
		"https://example.test/?token=abc", "https://example.test/cb#access_token=abc&token_type=bearer",
		"https://example.test/cb#id_token=eyJ", "https://example.test/#/callback?id_token=x", "https://example.test/#?password=x",
		"https://example.test/#a=1;refresh_token=2", "https://example.test/#pass%77ord=1", "https://example.test/#x=1&TOKEN=2",
		"https://example.test/#/access_token=x", "https://example.test/#!/callback?refresh_token=x",
		"https://example.test/?AUTH_TOKEN=x", "https://example.test/?oauth_token=x",
		"https://example.test/?X-Amz-Signature=a&X-Amz-Security-Token=b", "https://example.test/?next=/cb/token=x",
		"https://example.test/?key=x", "https://example.test/?Session=x", "https://example.test/?jwt=x",
		"https://example.test/#bearer=x", "https://example.test/?access-token=x", "https://example.test/cb?code=x&state=s",
	} {
		c.Assert(domain.CheckWebURL(bad, "url"), qt.ErrorIs, domain.ErrValidation, qt.Commentf("%q", bad))
	}
}

// TestContactMethodsNormalizeOnce checks that normalized methods
// normalize to themselves, so a stored contact reads back unchanged.
func TestContactMethodsNormalizeOnce(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]domain.ContactMethodKind{domain.ContactEmail, domain.ContactPhone, domain.ContactURL}).Draw(rt, "kind")
		value := rapid.StringN(0, 40, -1).Draw(rt, "value")
		id, err := domain.ParseContactMethodID("0d000000-0000-4000-8000-000000000001")
		if err != nil {
			rt.Fatal(err)
		}
		out, err := domain.NormalizeContactMethods([]domain.ContactMethod{{ID: id, Kind: kind, Value: value}})
		if err != nil {
			return
		}
		again, err := domain.NormalizeContactMethods(out)
		if err != nil || again[0] != out[0] {
			rt.Fatalf("normalized %q to %q, then to %v, %v", value, out[0].Value, again, err)
		}
	})
}
