package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func linkID(c *qt.C) domain.TaskLinkID {
	c.Helper()
	id, err := domain.ParseTaskLinkID("0e000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	return id
}

func newLink(c *qt.C, kind domain.LinkKind, target string) (domain.TaskLink, error) {
	c.Helper()
	f := fixed(c)
	var origin domain.SourceOriginID
	if kind == domain.LinkSourceReference {
		o, err := domain.ParseSourceOriginID("0f000000-0000-4000-8000-000000000001")
		c.Assert(err, qt.IsNil)
		origin = o
	}
	return domain.CreateTaskLink(domain.NewTaskLink{
		ID: linkID(c), WorkspaceID: f.workspace, TaskID: f.task, Kind: kind, Target: target, Label: " Brief ",
		SourceOrigin: origin, SortKey: "V", Author: domain.Author{Principal: f.owner, Kind: domain.ClientLocal}, At: created,
	})
}

func TestCreateTaskLink(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	l, err := newLink(c, domain.LinkExternalURL, " https://example.test/a?b=c ")
	c.Assert(err, qt.IsNil)
	r := l.Record()
	c.Assert(r.Target, qt.Equals, "https://example.test/a?b=c")
	c.Assert(r.Label, qt.Equals, "Brief")
	c.Assert(r.CreatedAt, qt.Equals, domain.Instant(created))
	back, err := domain.RestoreTaskLink(r)
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, l)

	other := "0c7d3b4e-1f2a-4b5c-8d6e-7f8091a2b3c5"
	_, err = newLink(c, domain.LinkTaskReference, other)
	c.Assert(err, qt.IsNil)
	_, err = newLink(c, domain.LinkSourceReference, "mail:message/42")
	c.Assert(err, qt.IsNil)
	_, err = newLink(c, domain.LinkSourceReference, "https://chat.example.test/archives/C042/p1700000000")
	c.Assert(err, qt.IsNil)

	for _, tc := range []struct {
		name        string
		kind        domain.LinkKind
		target      string
		reason, fld string
	}{
		{"an unknown kind", "file", "x", domain.ReasonInvalidValue, "kind"},
		{"an empty target", domain.LinkExternalURL, " ", domain.ReasonRequired, "target"},
		{"a long target", domain.LinkSourceReference, strings.Repeat("a", 2049), domain.ReasonTooLong, "target"},
		{"a control in the target", domain.LinkSourceReference, "a\x01", domain.ReasonInvalidText, "target"},
		{"a line separator in the target", domain.LinkSourceReference, "a b", domain.ReasonInvalidText, "target"},
		{"a relative URL", domain.LinkExternalURL, "/a", domain.ReasonInvalidValue, "target"},
		{"a task reference that is no ID", domain.LinkTaskReference, "task 1", domain.ReasonInvalidID, "target"},
		{"a task reference to itself", domain.LinkTaskReference, f.task.String(), domain.ReasonInvalidValue, "target"},
		{"a URL token in the fragment", domain.LinkExternalURL, "https://app.example/cb#access_token=abc", domain.ReasonInvalidValue, "target"},
		{"a token parameter", domain.LinkExternalURL, "https://app.example/x?token=abc", domain.ReasonInvalidValue, "target"},
		{
			"a source reference with a token", domain.LinkSourceReference, "https://app.example/x?access_token=abc",
			domain.ReasonInvalidValue, "target",
		},
		{
			"a source reference with user information", domain.LinkSourceReference, userInfoURL("user", "pass", "app.example/x"),
			domain.ReasonInvalidValue, "target",
		},
		{"a source reference that is no web URL", domain.LinkSourceReference, "HTTPS://", domain.ReasonInvalidValue, "target"},
	} {
		_, linkErr := newLink(c, tc.kind, tc.target)
		field, ok := errors.AsType[*domain.FieldError](linkErr)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%s: %v", tc.name, linkErr))
		c.Assert([]string{field.Field, field.Reason}, qt.DeepEquals, []string{tc.fld, tc.reason}, qt.Commentf("%s", tc.name))
	}

	_, err = domain.CreateTaskLink(domain.NewTaskLink{
		ID: linkID(c), WorkspaceID: f.workspace, TaskID: f.task, Kind: domain.LinkSourceReference, Target: "mail:1",
		SortKey: "V", Author: domain.Author{Principal: f.owner, Kind: domain.ClientLocal}, At: created,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("a source reference without its origin"))
	_, err = domain.CreateTaskLink(domain.NewTaskLink{
		ID: linkID(c), WorkspaceID: f.workspace, TaskID: f.task, Kind: domain.LinkExternalURL, Target: "https://x.test",
		SortKey: "V0", Author: domain.Author{Principal: f.owner, Kind: domain.ClientLocal}, At: created,
	})
	c.Assert(err, qt.Not(qt.IsNil), qt.Commentf("a bad sort key"))
	_, err = domain.CreateTaskLink(domain.NewTaskLink{
		ID: linkID(c), WorkspaceID: f.workspace, TaskID: f.task, Kind: domain.LinkExternalURL, Target: "https://x.test",
		SortKey: "V", Author: domain.Author{Principal: f.owner, Kind: domain.ClientMCP}, At: created,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an MCP author without the client"))
}

func TestRelabelAndPlaceTaskLink(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l, err := newLink(c, domain.LinkExternalURL, "https://example.test")
	c.Assert(err, qt.IsNil)
	later := created.Add(time.Hour)

	same, changed, err := l.Relabel("Brief", later)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse)
	c.Assert(same, qt.Equals, l)
	none, changed, err := l.Relabel("", later)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	c.Assert(none.Record().Label, qt.Equals, "")
	c.Assert(none.Record().UpdatedAt, qt.Equals, domain.Instant(later))
	_, _, err = l.Relabel(strings.Repeat("a", 201), later)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)

	c.Assert(l.Placed("V", later), qt.Equals, l)
	moved := l.Placed("W", later)
	c.Assert([]any{moved.SortKey(), moved.Record().UpdatedAt}, qt.DeepEquals, []any{domain.SortKey("W"), domain.Instant(later)})
}

func TestRestoreTaskLinkRefusesStoredRows(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	l, err := newLink(c, domain.LinkExternalURL, "https://example.test")
	c.Assert(err, qt.IsNil)
	for _, tc := range []struct {
		name string
		edit func(*domain.TaskLinkRecord)
	}{
		{"an unknown kind", func(r *domain.TaskLinkRecord) { r.Kind = "file" }},
		{"an empty target", func(r *domain.TaskLinkRecord) { r.Target = "" }},
		{"an origin on an external URL", func(r *domain.TaskLinkRecord) {
			o, err := domain.ParseSourceOriginID("0f000000-0000-4000-8000-000000000001")
			c.Assert(err, qt.IsNil)
			r.SourceOrigin = o
		}},
		{"a control in the label", func(r *domain.TaskLinkRecord) { r.Label = "\x7f" }},
		{"no update time", func(r *domain.TaskLinkRecord) { r.UpdatedAt = time.Time{} }},
		{"no task", func(r *domain.TaskLinkRecord) { r.TaskID = domain.TaskID{} }},
	} {
		r := l.Record()
		tc.edit(&r)
		_, err := domain.RestoreTaskLink(r)
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
	}
}

func TestTaskContactRelation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	id, err := domain.ParseTaskContactID("0a100000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	rec := domain.TaskContactRecord{
		ID: id, WorkspaceID: f.workspace, TaskID: f.task, ContactID: contactID(c, 1), Role: domain.RoleAssignee, SortKey: "V",
		Author: domain.Author{Principal: f.owner, Kind: domain.ClientLocal}, CreatedAt: created,
	}
	rel, err := domain.NewTaskContact(rec)
	c.Assert(err, qt.IsNil)
	c.Assert(rel.Placed("W").SortKey(), qt.Equals, domain.SortKey("W"))
	back, err := domain.RestoreTaskContact(rel.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, rel)

	for _, tc := range []struct {
		name string
		edit func(*domain.TaskContactRecord)
	}{
		{"an unknown role", func(r *domain.TaskContactRecord) { r.Role = "owner" }},
		{"no contact", func(r *domain.TaskContactRecord) { r.ContactID = domain.ContactID{} }},
		{"no ID", func(r *domain.TaskContactRecord) { r.ID = domain.TaskContactID{} }},
		{"no time", func(r *domain.TaskContactRecord) { r.CreatedAt = time.Time{} }},
	} {
		r := rec
		tc.edit(&r)
		_, err := domain.NewTaskContact(r)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		_, err = domain.RestoreTaskContact(r)
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
	}
}

func TestTouchRelations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	task, err := domain.CreateTask(newTask(c))
	c.Assert(err, qt.IsNil)
	later := created.Add(time.Minute)
	next, err := task.TouchRelations(later, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(next.Revision(), qt.Equals, task.Revision()+1)
	c.Assert(next.Record().UpdatedBy, qt.Equals, f.other)
	c.Assert(task.ChangedFields(next), qt.DeepEquals, []string(nil), qt.Commentf("no field of the task changes"))
	_, err = task.TouchRelations(later, domain.PrincipalID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// TestSourceReferenceOfAnyScheme checks that a source reference written as
// scheme://authority, whatever its scheme, or as a scheme-relative
// //authority, carries no user information and no credential parameter,
// since a link target reaches a model with the task's content, while
// references of other forms pass as given.
func TestSourceReferenceOfAnyScheme(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, ok := range []string{
		"git+https://git.example.test/acme/web", "ssh://git.example.test/acme/web.git", "notes:7", "mail:message/42",
		"custom://host/x?page=2#section", "not a scheme://user@host", "1x://user@host",
		"//git.example.test/acme/web?page=2",
	} {
		_, err := newLink(c, domain.LinkSourceReference, ok)
		c.Assert(err, qt.IsNil, qt.Commentf("%q", ok))
	}
	for _, bad := range []string{
		"git+https://" + "user" + ":" + "tok" + "@git.example.test/acme/web",
		"ssh://" + "git" + ":" + "tok" + "@git.example.test/acme/web.git",
		"ssh://git@git.example.test/acme/web.git",
		"git+https://git.example.test/acme/web?private_token=x",
		"custom://host/x#/access_token=y",
		"s3://bucket/key?X-Amz-Security-Token=z",
		"//git.example.test/acme/web?access_token=x",
		"//" + "user" + ":" + "tok" + "@git.example.test/acme/web",
		"//git.example.test/cb#code=x",
	} {
		_, err := newLink(c, domain.LinkSourceReference, bad)
		field, ok := errors.AsType[*domain.FieldError](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%q: %v", bad, err))
		c.Assert([]string{field.Field, field.Reason}, qt.DeepEquals, []string{"target", domain.ReasonInvalidValue}, qt.Commentf("%q", bad))
	}
}
