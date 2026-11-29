package domain

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	qt "github.com/frankban/quicktest"
)

// unaudited are the fields of a task record that the audit trail never
// names as changed: the identity of the task, and the bookkeeping that
// every change updates.
var unaudited = map[string]bool{
	"id": true, "workspace_id": true, "revision": true,
	"created_at": true, "created_by": true, "updated_at": true, "updated_by": true,
}

// snake returns the stored name of a field of the record: ActivationSeq is
// activation_seq.
func snake(field string) string {
	var b strings.Builder
	for i, r := range field {
		if unicode.IsUpper(r) {
			if i > 0 && !unicode.IsUpper(rune(field[i-1])) {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// TestChangedFieldsNamesEveryField is white-box: it changes one field of a
// task record at a time, whatever the rules of the lifecycle allow, which
// the exported constructors refuse. Every field the record gains is either
// named by [Task.ChangedFields] when it changes or listed in unaudited, so
// a new field cannot be left out of the audit trail by accident.
func TestChangedFieldsNamesEveryField(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	base := TaskRecord{
		Title: "Base", Status: StatusOpen, Urgency: UrgencyNormal, CreatedAt: at, UpdatedAt: at, ActivationSeq: 1,
		SortKey: "V", Organization: Inherited(),
	}
	const other = "aaaaaaaa-0000-4000-8000-000000000001"
	must := func(id any, err error) any {
		c.Helper()
		c.Assert(err, qt.IsNil)
		return id
	}
	org, orgErr := ParseOrganizationID(other)
	c.Assert(orgErr, qt.IsNil)
	type change struct {
		set  func(r *TaskRecord)
		want []string
	}
	// The fields audited as several fields, each under its wire name: the
	// assignment and its organization, and the note and its time.
	composite := map[reflect.Type][]change{
		reflect.TypeFor[TaskOrganization](): {
			{func(r *TaskRecord) { r.Organization = TaskOrganization{Assignment: AssignmentExplicit} }, []string{"organization_assignment"}},
			{func(r *TaskRecord) { r.Organization = TaskOrganization{Assignment: AssignmentInherited, ID: org} }, []string{"organization_id"}},
			{
				func(r *TaskRecord) { r.Organization = TaskOrganization{Assignment: AssignmentExplicit, ID: org} },
				[]string{"organization_assignment", "organization_id"},
			},
		},
		reflect.TypeFor[ResumeNote](): {
			{func(r *TaskRecord) { r.Resume = ResumeNote{Text: "x"} }, []string{"resume_note"}},
			{func(r *TaskRecord) { r.Resume = ResumeNote{UpdatedAt: at} }, []string{"resume_updated_at"}},
			{func(r *TaskRecord) { r.Resume = ResumeNote{Text: "x", UpdatedAt: at} }, []string{"resume_note", "resume_updated_at"}},
		},
	}
	typ := reflect.TypeFor[TaskRecord]()
	seen := map[string]bool{}
	for i := range typ.NumField() {
		f := typ.Field(i)
		name := snake(f.Name)
		seen[name] = true
		if changes, ok := composite[f.Type]; ok {
			for _, ch := range changes {
				next := base
				ch.set(&next)
				c.Assert(Task{r: base}.ChangedFields(Task{r: next}), qt.DeepEquals, ch.want)
			}
			continue
		}
		next := base
		v := reflect.ValueOf(&next).Elem().Field(i)
		switch {
		case f.Type == reflect.TypeFor[time.Time]():
			v.Set(reflect.ValueOf(at.Add(time.Hour)))
		case f.Type.Kind() == reflect.String:
			v.SetString(v.String() + "x")
		case f.Type.Kind() == reflect.Int64:
			v.SetInt(v.Int() + 1)
		case f.Type.Kind() == reflect.Bool:
			v.SetBool(!v.Bool())
		case f.Type == reflect.TypeFor[TaskID]():
			v.Set(reflect.ValueOf(must(ParseTaskID(other))))
		case f.Type == reflect.TypeFor[WorkspaceID]():
			v.Set(reflect.ValueOf(must(ParseWorkspaceID(other))))
		case f.Type == reflect.TypeFor[PrincipalID]():
			v.Set(reflect.ValueOf(must(ParsePrincipalID(other))))
		case f.Type == reflect.TypeFor[Deadline]():
			v.Set(reflect.ValueOf(Deadline{kind: DeadlineDatetime, at: at, zone: "UTC", overdueAt: at}))
		case f.Type == reflect.TypeFor[GroupID]():
			v.Set(reflect.ValueOf(must(ParseGroupID(other))))
		default:
			c.Fatalf("the test cannot change field %s of type %s; teach it", f.Name, f.Type)
		}
		got := Task{r: base}.ChangedFields(Task{r: next})
		if unaudited[name] {
			c.Assert(got, qt.IsNil, qt.Commentf("%s is not audited", name))
			continue
		}
		c.Assert(got, qt.DeepEquals, []string{name}, qt.Commentf("a change of %s", f.Name))
	}
	for name := range unaudited {
		c.Assert(seen[name], qt.IsTrue, qt.Commentf("unaudited lists %s, which the record lacks", name))
	}
	c.Assert(Task{r: base}.ChangedFields(Task{r: base}), qt.IsNil)
}
