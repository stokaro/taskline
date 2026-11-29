package domain_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func originID(c *qt.C) domain.SourceOriginID {
	c.Helper()
	id, err := domain.ParseSourceOriginID("5e000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	return id
}

func edgeID(c *qt.C, n byte) domain.ProvenanceEdgeID {
	c.Helper()
	id, err := domain.ParseProvenanceEdgeID("ed000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

func mcpClient(c *qt.C) domain.ClientID {
	c.Helper()
	id, err := domain.ParseClientID("c1000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	return id
}

func sourceOrigin(c *qt.C) domain.SourceOriginRecord {
	c.Helper()
	return domain.SourceOriginRecord{
		ID: originID(c), WorkspaceID: fixed(c).workspace, Kind: domain.SourceConnector, SourceRef: "slack:acme/C042",
		ExternalObjectID: "1700000000.000100", ExternalVersion: "3", URL: "https://acme.example/archives/C042",
		CapturedAt: created, Origin: domain.OrganizationOrigin(orgID(c, 1)),
	}
}

func TestSourceOrigin(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	r := sourceOrigin(c)
	o, err := domain.NewSourceOrigin(r)
	c.Assert(err, qt.IsNil)
	c.Assert(o.ID(), qt.Equals, r.ID)
	c.Assert(o.Origin(), qt.Equals, domain.OrganizationOrigin(orgID(c, 1)))
	c.Assert(o.Record().CapturedAt, qt.Equals, domain.Instant(created))
	back, err := domain.RestoreSourceOrigin(o.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, o)

	bare := r
	bare.ExternalObjectID, bare.ExternalVersion, bare.URL, bare.Origin = "", "", "", domain.PersonalOrigin()
	_, err = domain.NewSourceOrigin(bare)
	c.Assert(err, qt.IsNil, qt.Commentf("the external members and the URL are optional"))

	tests := []struct {
		name string
		edit func(*domain.SourceOriginRecord)
		msg  string
	}{
		{"no ID", func(r *domain.SourceOriginRecord) { r.ID = domain.SourceOriginID{} }, "the source origin ID or its workspace is missing"},
		{
			"no workspace", func(r *domain.SourceOriginRecord) { r.WorkspaceID = domain.WorkspaceID{} },
			"the source origin ID or its workspace is missing",
		},
		{"unknown kind", func(r *domain.SourceOriginRecord) { r.Kind = "email" }, `unknown source kind "email"`},
		{"no capture time", func(r *domain.SourceOriginRecord) { r.CapturedAt = time.Time{} }, "the capture time is missing"},
		{
			"organization scope without one", func(r *domain.SourceOriginRecord) { r.Origin.Organization = domain.OrganizationID{} },
			"the origin scope organization does not go with the organization",
		},
		{"no source", func(r *domain.SourceOriginRecord) { r.SourceRef = "" }, "source_ref: the source_ref is empty"},
		{
			"a long URL", func(r *domain.SourceOriginRecord) { r.URL = strings.Repeat("u", domain.MaxSourceURLLength+1) },
			"url: the url has 2049 characters; the limit is 2048",
		},
		{
			"a control character", func(r *domain.SourceOriginRecord) { r.ExternalVersion = "3\n" },
			"external_version: the external_version contains a control character",
		},
		{
			"a long object ID", func(r *domain.SourceOriginRecord) {
				r.ExternalObjectID = strings.Repeat("o", domain.MaxExternalLength+1)
			},
			"external_object_id: the external_object_id has 501 characters; the limit is 500",
		},
	}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			bad := sourceOrigin(c)
			tc.edit(&bad)
			_, err := domain.NewSourceOrigin(bad)
			c.Assert(errors.Is(err, domain.ErrValidation), qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(err, qt.ErrorMatches, "(?s).*"+regexp.QuoteMeta(tc.msg)+".*")
			_, err = domain.RestoreSourceOrigin(bad)
			c.Assert(errors.Is(err, domain.ErrCorruptRecord), qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(err, qt.ErrorMatches, "restore source origin .*"+regexp.QuoteMeta(tc.msg)+".*")
		})
	}
}

func manualEdge(c *qt.C) domain.ProvenanceEdgeRecord {
	c.Helper()
	f := fixed(c)
	return domain.ProvenanceEdgeRecord{
		ID: edgeID(c, 1), WorkspaceID: f.workspace, TaskID: f.task, Field: domain.FieldOrganization, Relation: domain.RelationManual,
		Author:        domain.Author{Principal: f.owner, Kind: domain.ClientMCP, Client: mcpClient(c), ClientName: "planner"},
		InputRevision: 2, OutputRevision: 3,
		Assignment: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: orgID(c, 1)}, CreatedAt: created,
	}
}

func TestProvenanceEdge(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	r := manualEdge(c)
	e, err := domain.NewProvenanceEdge(r)
	c.Assert(err, qt.IsNil)
	c.Assert(e.ID(), qt.Equals, r.ID)
	c.Assert(e.TypedContent(), qt.IsTrue)
	c.Assert(e.Creation(), qt.IsFalse)
	c.Assert(e.SourceOrigin().IsZero(), qt.IsTrue)
	back, err := domain.RestoreProvenanceEdge(e.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, e)

	f := fixed(c)
	valid := map[string]func(*domain.ProvenanceEdgeRecord){
		"a creation": func(r *domain.ProvenanceEdgeRecord) {
			r.Field, r.InputRevision, r.OutputRevision, r.Author = "", 0, 1, domain.Author{Principal: f.owner, Kind: domain.ClientLocal}
		},
		"an explicitly personal assignment": func(r *domain.ProvenanceEdgeRecord) { r.Assignment.ID = domain.OrganizationID{} },
		"a reset":                           func(r *domain.ProvenanceEdgeRecord) { r.Assignment = domain.Inherited() },
		"a typed title": func(r *domain.ProvenanceEdgeRecord) {
			r.Field, r.Assignment = "title", domain.TaskOrganization{}
		},
		"a copied excerpt": func(r *domain.ProvenanceEdgeRecord) {
			r.Field, r.Relation, r.SourceOrigin, r.Assignment = "excerpt", domain.RelationCopied, originID(c), domain.TaskOrganization{}
		},
		"evidence that is part of the revision it read": func(r *domain.ProvenanceEdgeRecord) {
			r.Field, r.Relation, r.SourceOrigin, r.Assignment = "details", domain.RelationCopied, originID(c), domain.TaskOrganization{}
			r.InputRevision = r.OutputRevision
		},
		"a summary without an origin": func(r *domain.ProvenanceEdgeRecord) {
			r.Field, r.Relation, r.Assignment, r.RunRef = "details", domain.RelationSummarized, domain.TaskOrganization{}, "run-7"
		},
		"a local program without a name": func(r *domain.ProvenanceEdgeRecord) {
			r.Author = domain.Author{Principal: f.owner, Kind: domain.ClientLocal}
		},
		"the core on its own": func(r *domain.ProvenanceEdgeRecord) {
			r.Author = domain.Author{Principal: f.owner, Kind: domain.ClientSystem, ClientName: "upgrade"}
		},
	}
	for name, edit := range valid {
		ok := manualEdge(c)
		edit(&ok)
		got, err := domain.NewProvenanceEdge(ok)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", name))
		c.Assert(got.Creation(), qt.Equals, name == "a creation", qt.Commentf("%s", name))
		c.Assert(got.TypedContent(), qt.Equals, ok.Relation == domain.RelationManual, qt.Commentf("%s", name))
	}

	tests := []struct {
		name string
		edit func(*domain.ProvenanceEdgeRecord)
		msg  string
	}{
		{"no ID", func(r *domain.ProvenanceEdgeRecord) { r.ID = domain.ProvenanceEdgeID{} }, "the edge ID, its workspace or its task is missing"},
		{"no task", func(r *domain.ProvenanceEdgeRecord) { r.TaskID = domain.TaskID{} }, "the edge ID, its workspace or its task is missing"},
		{
			"no workspace", func(r *domain.ProvenanceEdgeRecord) { r.WorkspaceID = domain.WorkspaceID{} },
			"the edge ID, its workspace or its task is missing",
		},
		{"unknown relation", func(r *domain.ProvenanceEdgeRecord) { r.Relation = "pasted" }, `unknown provenance relation "pasted"`},
		{"no principal", func(r *domain.ProvenanceEdgeRecord) { r.Author.Principal = domain.PrincipalID{} }, "the author's principal is missing"},
		{"unknown client kind", func(r *domain.ProvenanceEdgeRecord) { r.Author.Kind = "web" }, `unknown client kind "web"`},
		{
			"an MCP client without its ID", func(r *domain.ProvenanceEdgeRecord) { r.Author.Client = domain.ClientID{} },
			"the client kind mcp_client does not go with the client ID",
		},
		{
			"a local program with a client ID", func(r *domain.ProvenanceEdgeRecord) { r.Author.Kind = domain.ClientLocal },
			"the client kind local does not go with the client ID",
		},
		{"an MCP client without its name", func(r *domain.ProvenanceEdgeRecord) { r.Author.ClientName = "" }, "the MCP client's name is missing"},
		{
			"a long client name", func(r *domain.ProvenanceEdgeRecord) {
				r.Author.ClientName = strings.Repeat("n", domain.MaxClientNameLength+1)
			},
			"client_name: the client_name has 65 characters; the limit is 64",
		},
		{"output revision 0", func(r *domain.ProvenanceEdgeRecord) { r.InputRevision, r.OutputRevision = 0, 0 }, "do not make a contribution"},
		{"input after output", func(r *domain.ProvenanceEdgeRecord) { r.InputRevision = 4 }, "do not make a contribution"},
		{"negative input", func(r *domain.ProvenanceEdgeRecord) { r.InputRevision = -1 }, "do not make a contribution"},
		{"no creation time", func(r *domain.ProvenanceEdgeRecord) { r.CreatedAt = time.Time{} }, "the creation time is missing"},
		{
			"a manual edge with an origin", func(r *domain.ProvenanceEdgeRecord) { r.SourceOrigin = originID(c) },
			"a manual edge has no source origin",
		},
		{
			"a quote without its origin", func(r *domain.ProvenanceEdgeRecord) {
				r.Field, r.Relation, r.Assignment = "details", domain.RelationQuoted, domain.TaskOrganization{}
			},
			"a quoted edge needs its source origin",
		},
		{
			"a copy without its origin", func(r *domain.ProvenanceEdgeRecord) {
				r.Field, r.Relation, r.Assignment = "title", domain.RelationCopied, domain.TaskOrganization{}
			},
			"a copied edge needs its source origin",
		},
		{
			"a derived assignment", func(r *domain.ProvenanceEdgeRecord) {
				r.Relation, r.SourceOrigin = domain.RelationDerived, originID(c)
			},
			"only a manual edge records an organization assignment",
		},
		{
			"an organization edge without the assignment", func(r *domain.ProvenanceEdgeRecord) { r.Assignment = domain.TaskOrganization{} },
			"an edge of the organization records the assignment",
		},
		{
			"an assignment on the title", func(r *domain.ProvenanceEdgeRecord) { r.Field = "title" },
			"an edge of the field title records no organization assignment",
		},
		{
			"an inherited assignment with an organization",
			func(r *domain.ProvenanceEdgeRecord) { r.Assignment.Assignment = domain.AssignmentInherited },
			"an inherited assignment names no organization",
		},
		{
			"an unknown field", func(r *domain.ProvenanceEdgeRecord) { r.Field, r.Assignment = "sort_key", domain.TaskOrganization{} },
			`unknown task field "sort_key"`,
		},
		{
			"a control character in the run", func(r *domain.ProvenanceEdgeRecord) { r.RunRef = "run\t7" },
			"run_ref: the run_ref contains a control character",
		},
	}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			bad := manualEdge(c)
			tc.edit(&bad)
			_, err := domain.NewProvenanceEdge(bad)
			c.Assert(errors.Is(err, domain.ErrValidation), qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(err, qt.ErrorMatches, "(?s).*"+regexp.QuoteMeta(tc.msg)+".*")
			_, err = domain.RestoreProvenanceEdge(bad)
			c.Assert(errors.Is(err, domain.ErrCorruptRecord), qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(err, qt.ErrorMatches, "restore provenance edge .*"+regexp.QuoteMeta(tc.msg)+".*")
		})
	}
}

func override(c *qt.C) domain.FieldOverrideRecord {
	c.Helper()
	f := fixed(c)
	return domain.FieldOverrideRecord{
		WorkspaceID: f.workspace, TaskID: f.task, Field: "title", Author: domain.Author{Principal: f.owner, Kind: domain.ClientLocal},
		Revision: 2, At: created,
	}
}

func TestFieldOverride(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	c.Assert(domain.OverrideFields(), qt.DeepEquals,
		[]string{"title", "excerpt", "details", "urgency", "pinned", "deadline", "status", "group_id", "organization"})
	for _, field := range domain.OverrideFields() {
		r := override(c)
		r.Field = field
		o, err := domain.NewFieldOverride(r)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", field))
		c.Assert([]any{o.Field(), o.Revision()}, qt.DeepEquals, []any{field, domain.Revision(2)})
		back, err := domain.RestoreFieldOverride(o.Record())
		c.Assert(err, qt.IsNil)
		c.Assert(back, qt.Equals, o)
	}
	based := override(c)
	based.BaseOrigin = originID(c)
	_, err := domain.NewFieldOverride(based)
	c.Assert(err, qt.IsNil)
	first := override(c)
	first.Revision = 1
	_, err = domain.NewFieldOverride(first)
	c.Assert(err, qt.IsNil, qt.Commentf("a creation with an explicit organization overrides it at revision 1"))

	tests := []struct {
		name string
		edit func(*domain.FieldOverrideRecord)
		msg  string
	}{
		{"no task", func(r *domain.FieldOverrideRecord) { r.TaskID = domain.TaskID{} }, "the override's workspace or task is missing"},
		{
			"no workspace", func(r *domain.FieldOverrideRecord) { r.WorkspaceID = domain.WorkspaceID{} },
			"the override's workspace or task is missing",
		},
		{"a field without one", func(r *domain.FieldOverrideRecord) { r.Field = "sort_key" }, `the field "sort_key" takes no override`},
		{"the whole task", func(r *domain.FieldOverrideRecord) { r.Field = "" }, `the field "" takes no override`},
		{"no author", func(r *domain.FieldOverrideRecord) { r.Author = domain.Author{} }, "the author's principal is missing"},
		{"revision 0", func(r *domain.FieldOverrideRecord) { r.Revision = 0 }, "the revision 0 is below 1"},
		{"no time", func(r *domain.FieldOverrideRecord) { r.At = time.Time{} }, "the time of the override is missing"},
	}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			bad := override(c)
			tc.edit(&bad)
			_, err := domain.NewFieldOverride(bad)
			c.Assert(errors.Is(err, domain.ErrValidation), qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(err, qt.ErrorMatches, "(?s).*"+regexp.QuoteMeta(tc.msg)+".*")
			_, err = domain.RestoreFieldOverride(bad)
			c.Assert(errors.Is(err, domain.ErrCorruptRecord), qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(err, qt.ErrorMatches, "restore the "+regexp.QuoteMeta(bad.Field)+" override of task .*"+regexp.QuoteMeta(tc.msg)+".*")
		})
	}
}

func TestProvenanceKinds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, k := range []domain.ClientKind{domain.ClientLocal, domain.ClientMCP, domain.ClientSystem} {
		c.Assert(k.Valid(), qt.IsTrue, qt.Commentf("%s", k))
	}
	c.Assert(domain.ClientKind("web").Valid(), qt.IsFalse)
	c.Assert(domain.SourceKinds(), qt.DeepEquals,
		[]domain.SourceKind{domain.SourceConnector, domain.SourceAgentCLI, domain.SourceMCPConnection})
	c.Assert(domain.ProvenanceRelations(), qt.HasLen, 5)
	for _, s := range domain.OriginScopes() {
		c.Assert(s.Valid(), qt.IsTrue)
	}
	c.Assert(domain.OriginScope("shared").Valid(), qt.IsFalse)
}

// edgeOf returns the edge of [manualEdge] after edit.
func edgeOf(c *qt.C, edit func(*domain.ProvenanceEdgeRecord)) domain.ProvenanceEdge {
	c.Helper()
	r := manualEdge(c)
	edit(&r)
	e, err := domain.NewProvenanceEdge(r)
	c.Assert(err, qt.IsNil)
	return e
}

// overrideOf returns the override of [override] for the field.
func overrideOf(c *qt.C, field string) domain.FieldOverride {
	c.Helper()
	r := override(c)
	r.Field = field
	o, err := domain.NewFieldOverride(r)
	c.Assert(err, qt.IsNil)
	return o
}

// contentEdges are the edges a task's provenance can hold, by what they
// record.
type contentEdges struct {
	typedCreation, collectedCreation, unattributedCreation domain.ProvenanceEdge
	assigned, copied, derived, summarized                  domain.ProvenanceEdge
}

func newContentEdges(c *qt.C) contentEdges {
	c.Helper()
	creation := func(relation domain.ProvenanceRelation, origin domain.SourceOriginID) domain.ProvenanceEdge {
		return edgeOf(c, func(r *domain.ProvenanceEdgeRecord) {
			r.Field, r.Relation, r.SourceOrigin, r.InputRevision, r.OutputRevision = "", relation, origin, 0, 1
			if relation != domain.RelationManual {
				r.Assignment = domain.TaskOrganization{}
			}
		})
	}
	later := func(field string, relation domain.ProvenanceRelation, origin domain.SourceOriginID) domain.ProvenanceEdge {
		return edgeOf(c, func(r *domain.ProvenanceEdgeRecord) {
			r.Field, r.Relation, r.SourceOrigin, r.Assignment = field, relation, origin, domain.TaskOrganization{}
		})
	}
	return contentEdges{
		typedCreation:        creation(domain.RelationManual, domain.SourceOriginID{}),
		collectedCreation:    creation(domain.RelationSummarized, originID(c)),
		unattributedCreation: creation(domain.RelationSummarized, domain.SourceOriginID{}),
		assigned:             edgeOf(c, func(*domain.ProvenanceEdgeRecord) {}),
		copied:               later("details", domain.RelationCopied, originID(c)),
		derived:              later("details", domain.RelationDerived, domain.SourceOriginID{}),
		summarized:           later("excerpt", domain.RelationSummarized, domain.SourceOriginID{}),
	}
}

// TestContentOf decides from a task's provenance whether its author typed
// some of its content and whether some of it is not attributed. Only a
// manual creation and an edit of the text are typed; a categorization or
// an edit of another field adds no content. A task with no creation edge,
// and a summary or derivation that names no source origin, have content
// of unknown origin. The evidence passes through unchanged.
func TestContentOf(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newContentEdges(c)
	edges := func(es ...domain.ProvenanceEdge) []domain.ProvenanceEdge { return es }
	overrides := func(fields ...string) []domain.FieldOverride {
		var out []domain.FieldOverride
		for _, f := range fields {
			out = append(out, overrideOf(c, f))
		}
		return out
	}
	typed, untyped := domain.TaskContent{Typed: true}, domain.TaskContent{}
	unknown, typedUnknown := domain.TaskContent{Unknown: true}, domain.TaskContent{Typed: true, Unknown: true}
	tests := []struct {
		name      string
		edges     []domain.ProvenanceEdge
		overrides []domain.FieldOverride
		want      domain.TaskContent
	}{
		{"no creation edge", nil, nil, unknown},
		{"an assignment without a creation edge", edges(e.assigned), overrides(domain.FieldOrganization), unknown},
		{"a title typed into a task without a creation edge", nil, overrides("title"), typedUnknown},
		{"a typed creation", edges(e.typedCreation), nil, typed},
		{"a collected creation", edges(e.collectedCreation), nil, untyped},
		{"a creation summarized from nothing it names", edges(e.unattributedCreation), nil, unknown},
		{"a collected creation assigned", edges(e.collectedCreation, e.assigned), overrides(domain.FieldOrganization), untyped},
		{"a collected creation moved", edges(e.collectedCreation), overrides("group_id"), untyped},
		{"a collected creation with a copy", edges(e.collectedCreation, e.copied), nil, untyped},
		{"a typed creation with a derivation from nothing it names", edges(e.typedCreation, e.derived), nil, typedUnknown},
		{"a collected creation with a summary of nothing it names", edges(e.collectedCreation, e.summarized), nil, unknown},
	}
	for _, f := range []string{"status", "urgency", "pinned", "deadline"} {
		tests = append(tests, struct {
			name      string
			edges     []domain.ProvenanceEdge
			overrides []domain.FieldOverride
			want      domain.TaskContent
		}{"a collected creation with an edit of " + f, edges(e.collectedCreation), overrides(f), untyped})
	}
	for _, f := range []string{"title", "excerpt", "details"} {
		tests = append(tests, struct {
			name      string
			edges     []domain.ProvenanceEdge
			overrides []domain.FieldOverride
			want      domain.TaskContent
		}{"a collected creation with a typed " + f, edges(e.collectedCreation), overrides("group_id", f), typed})
	}
	for _, tc := range tests {
		c.Check(domain.ContentOf(tc.edges, tc.overrides, nil), qt.DeepEquals, tc.want, qt.Commentf("%s", tc.name))
	}

	evidence := []domain.Origin{domain.PersonalOrigin(), domain.OrganizationOrigin(orgID(c, 2))}
	got := domain.ContentOf(edges(e.collectedCreation, e.copied), nil, evidence)
	c.Assert([]bool{got.Typed, got.Unknown}, qt.DeepEquals, []bool{false, false})
	c.Assert(slices.Equal(got.Evidence, evidence), qt.IsTrue, qt.Commentf("%+v", got.Evidence))
	got.Evidence[0] = domain.UnknownOrigin()
	c.Assert(evidence[0], qt.Equals, domain.PersonalOrigin(), qt.Commentf("the content holds its own copy"))
}
