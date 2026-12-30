package domain

import (
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"
)

// ClientKind says how a principal reached the core when it ran a command
// or wrote content.
type ClientKind string

// Client kinds.
const (
	// ClientLocal is a local program acting for the principal directly,
	// such as the CLI or the app.
	ClientLocal ClientKind = "local"
	// ClientMCP is a registered MCP client.
	ClientMCP ClientKind = "mcp_client"
	// ClientSystem is the core acting on its own, at start or in a
	// scheduled job, never for a request.
	ClientSystem ClientKind = "system"
	// ClientChannel is a notification channel: a task captured through it
	// and an action its peer took are its owner's, with the channel as
	// the client. The core builds this kind itself, from a channel whose
	// peer it verified.
	ClientChannel ClientKind = "channel"
)

// ClientKinds returns every client kind.
func ClientKinds() []ClientKind {
	return []ClientKind{ClientLocal, ClientMCP, ClientSystem, ClientChannel}
}

// Valid reports whether k is one of the defined client kinds.
func (k ClientKind) Valid() bool { return slices.Contains(ClientKinds(), k) }

// Identified reports whether a record of the kind names its client by ID
// and by name: a registered MCP client and a channel are, a local program
// and the core are not.
func (k ClientKind) Identified() bool { return k == ClientMCP || k == ClientChannel }

// ChannelClient returns the client ID that records name a channel by: the
// channel's own ID.
func ChannelClient(id ChannelID) ClientID { return ClientID(id) }

// Author is who wrote a piece of a note or set one of its fields: the
// principal, and the client it acted through. A local program's name
// proves nothing; an MCP client's or a channel's ID identifies it, and
// its name is kept after the client is revoked or the channel removed.
type Author struct {
	Principal  PrincipalID
	Kind       ClientKind
	Client     ClientID
	ClientName string
}

// check reports an author no record can have: a missing principal, an
// unknown client kind, or a client ID that does not go with the kind.
func (a Author) check() error {
	if a.Principal.IsZero() {
		return errors.New("the author's principal is missing")
	}
	if !a.Kind.Valid() {
		return errors.New("unknown client kind " + strconv.Quote(string(a.Kind)))
	}
	if a.Kind.Identified() == a.Client.IsZero() {
		return errors.New("the client kind " + string(a.Kind) + " does not go with the client ID " + strconv.Quote(a.Client.String()))
	}
	if a.ClientName == "" {
		if a.Kind == ClientMCP {
			return errors.New("the MCP client's name is missing")
		}
		if a.Kind == ClientChannel {
			return errors.New("the channel's name is missing")
		}
		return nil
	}
	return checkStoredLine("client_name", a.ClientName, MaxClientNameLength)
}

// SourceKind is the kind of source that acquired evidence.
type SourceKind string

// Source kinds.
const (
	SourceConnector     SourceKind = "connector"
	SourceAgentCLI      SourceKind = "agent_cli"
	SourceMCPConnection SourceKind = "mcp_connection"
)

// SourceKinds returns every source kind.
func SourceKinds() []SourceKind {
	return []SourceKind{SourceConnector, SourceAgentCLI, SourceMCPConnection}
}

// Limits of the text members of a source origin, in code points.
const (
	MaxSourceRefLength = 500
	MaxExternalLength  = 500
	MaxSourceURLLength = 2048
)

// SourceOriginRecord is the full state of a source origin as plain fields.
type SourceOriginRecord struct {
	ID          SourceOriginID
	WorkspaceID WorkspaceID
	Kind        SourceKind
	// SourceRef names the source connection and resource; it is opaque
	// until the source work defines it.
	SourceRef        string
	ExternalObjectID string
	ExternalVersion  string
	URL              string
	CapturedAt       time.Time
	// Origin is the origin of everything collected under it.
	Origin Origin
}

// SourceOrigin is the immutable identity of evidence collected from a
// source: which source, which object and version, when, and whose
// (docs/data-model.md §8). Only acquisition creates one, and nothing
// changes it: the evidence keeps its origin after the task moves, is
// assigned another organization or loses its visible source link.
type SourceOrigin struct{ r SourceOriginRecord }

// NewSourceOrigin checks r and returns it as a source origin.
func NewSourceOrigin(r SourceOriginRecord) (SourceOrigin, error) {
	if err := checkSourceOrigin(r); err != nil {
		return SourceOrigin{}, errx.Classify(err, ErrValidation)
	}
	r.CapturedAt = Instant(r.CapturedAt)
	return SourceOrigin{r: r}, nil
}

// RestoreSourceOrigin rebuilds a stored source origin and checks it.
func RestoreSourceOrigin(r SourceOriginRecord) (SourceOrigin, error) {
	if err := checkSourceOrigin(r); err != nil {
		return SourceOrigin{}, errx.ClassifyNew("restore source origin "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CapturedAt = Instant(r.CapturedAt)
	return SourceOrigin{r: r}, nil
}

func checkSourceOrigin(r SourceOriginRecord) error {
	if r.ID.IsZero() || r.WorkspaceID.IsZero() {
		return errors.New("the source origin ID or its workspace is missing")
	}
	if !slices.Contains(SourceKinds(), r.Kind) {
		return errors.New("unknown source kind " + strconv.Quote(string(r.Kind)))
	}
	if r.CapturedAt.IsZero() {
		return errors.New("the capture time is missing")
	}
	if err := r.Origin.Check(); err != nil {
		return err
	}
	if err := checkStoredLine("source_ref", r.SourceRef, MaxSourceRefLength); err != nil {
		return err
	}
	for _, f := range []struct {
		name, value string
		limit       int
	}{
		{"external_object_id", r.ExternalObjectID, MaxExternalLength},
		{"external_version", r.ExternalVersion, MaxExternalLength},
		{"url", r.URL, MaxSourceURLLength},
	} {
		if f.value == "" {
			continue
		}
		if err := checkStoredLine(f.name, f.value, f.limit); err != nil {
			return err
		}
	}
	return nil
}

// Record returns the origin's state as plain fields.
func (o SourceOrigin) Record() SourceOriginRecord { return o.r }

// ID returns the source origin's identifier.
func (o SourceOrigin) ID() SourceOriginID { return o.r.ID }

// Origin returns the origin of the evidence collected under it.
func (o SourceOrigin) Origin() Origin { return o.r.Origin }

// ProvenanceRelation says how a source or the author contributed to a
// task or one of its fields.
type ProvenanceRelation string

// Provenance relations.
const (
	RelationCopied     ProvenanceRelation = "copied"
	RelationQuoted     ProvenanceRelation = "quoted"
	RelationSummarized ProvenanceRelation = "summarized"
	RelationDerived    ProvenanceRelation = "derived"
	// RelationManual records typed content, or an organization
	// assignment: it has no source origin and names the author.
	RelationManual ProvenanceRelation = "manual"
)

// ProvenanceRelations returns every relation.
func ProvenanceRelations() []ProvenanceRelation {
	return []ProvenanceRelation{RelationCopied, RelationQuoted, RelationSummarized, RelationDerived, RelationManual}
}

// FieldOrganization names the organization assignment of a task in its
// provenance edges and field overrides: its organization_assignment and
// organization_id together.
const FieldOrganization = "organization"

// ProvenanceEdgeRecord is the full state of a provenance edge as plain
// fields.
type ProvenanceEdgeRecord struct {
	ID          ProvenanceEdgeID
	WorkspaceID WorkspaceID
	TaskID      TaskID
	// Field is the field the edge contributed to, or "" for the whole
	// task, as the edge that records its creation.
	Field    string
	Relation ProvenanceRelation
	// SourceOrigin is the origin of the evidence the edge copied, quoted,
	// summarized or derived; a copied or quoted edge has one and a manual
	// edge has none.
	SourceOrigin SourceOriginID
	Author       Author
	// RunRef names the run that produced the contribution; "" for none.
	RunRef string
	// InputRevision is the task revision the contribution read, or 0;
	// OutputRevision is the revision it produced.
	InputRevision  Revision
	OutputRevision Revision
	// Assignment is the organization assignment a manual edge records:
	// the one a task was created with, or the one an assignment set. The
	// zero value means the edge records none.
	Assignment TaskOrganization
	CreatedAt  time.Time
}

// ProvenanceEdge records one contribution to a task: which source origin
// or author, how, to which field, and at which revision
// (docs/data-model.md §8). Edges are only ever added, never changed, so
// an organization assignment that a later one replaced stays on record
// without taking part in routing.
type ProvenanceEdge struct{ r ProvenanceEdgeRecord }

// NewProvenanceEdge checks r and returns it as an edge.
func NewProvenanceEdge(r ProvenanceEdgeRecord) (ProvenanceEdge, error) {
	if err := checkEdge(r); err != nil {
		return ProvenanceEdge{}, errx.Classify(err, ErrValidation)
	}
	r.CreatedAt = Instant(r.CreatedAt)
	return ProvenanceEdge{r: r}, nil
}

// RestoreProvenanceEdge rebuilds a stored edge and checks it.
func RestoreProvenanceEdge(r ProvenanceEdgeRecord) (ProvenanceEdge, error) {
	if err := checkEdge(r); err != nil {
		return ProvenanceEdge{}, errx.ClassifyNew("restore provenance edge "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt = Instant(r.CreatedAt)
	return ProvenanceEdge{r: r}, nil
}

func checkEdge(r ProvenanceEdgeRecord) error {
	if r.ID.IsZero() || r.WorkspaceID.IsZero() || r.TaskID.IsZero() {
		return errors.New("the edge ID, its workspace or its task is missing")
	}
	if !slices.Contains(ProvenanceRelations(), r.Relation) {
		return errors.New("unknown provenance relation " + strconv.Quote(string(r.Relation)))
	}
	if err := r.Author.check(); err != nil {
		return err
	}
	if r.OutputRevision < 1 || r.InputRevision < 0 || r.InputRevision > r.OutputRevision {
		return errors.New("the input revision " + r.InputRevision.String() + " and the output revision " +
			r.OutputRevision.String() + " do not make a contribution")
	}
	if r.CreatedAt.IsZero() {
		return errors.New("the creation time is missing")
	}
	if err := checkEdgeSource(r); err != nil {
		return err
	}
	if r.Field != "" && !slices.Contains(OverrideFields(), r.Field) {
		return errors.New("unknown task field " + strconv.Quote(r.Field))
	}
	if r.RunRef != "" {
		return checkStoredLine("run_ref", r.RunRef, MaxSourceRefLength)
	}
	return nil
}

// checkEdgeSource checks the source origin and the assignment of an edge
// against its relation: copied and quoted content names its origin, and
// only a manual edge, which has none, records an assignment.
func checkEdgeSource(r ProvenanceEdgeRecord) error {
	if r.Relation == RelationManual {
		if !r.SourceOrigin.IsZero() {
			return errors.New("a manual edge has no source origin")
		}
	} else if r.Assignment != (TaskOrganization{}) {
		return errors.New("only a manual edge records an organization assignment")
	}
	if (r.Relation == RelationCopied || r.Relation == RelationQuoted) && r.SourceOrigin.IsZero() {
		return errors.New("a " + string(r.Relation) + " edge needs its source origin")
	}
	if r.Field == FieldOrganization && r.Assignment == (TaskOrganization{}) {
		return errors.New("an edge of the organization records the assignment")
	}
	if r.Assignment == (TaskOrganization{}) {
		return nil
	}
	if r.Field != "" && r.Field != FieldOrganization {
		return errors.New("an edge of the field " + r.Field + " records no organization assignment")
	}
	return r.Assignment.Check()
}

// Record returns the edge's state as plain fields.
func (e ProvenanceEdge) Record() ProvenanceEdgeRecord { return e.r }

// ID returns the edge's identifier.
func (e ProvenanceEdge) ID() ProvenanceEdgeID { return e.r.ID }

// TypedContent reports whether the edge records content the author
// typed.
func (e ProvenanceEdge) TypedContent() bool { return e.r.Relation == RelationManual }

// Creation reports whether the edge records the creation of its task:
// it covers the whole task and produced its first revision.
func (e ProvenanceEdge) Creation() bool { return e.r.Field == "" && e.r.OutputRevision == 1 }

// SourceOrigin returns the source origin of the evidence the edge brought,
// or the zero ID for a manual edge.
func (e ProvenanceEdge) SourceOrigin() SourceOriginID { return e.r.SourceOrigin }

// OverrideFields returns the fields of a task that an explicit edit
// protects with a [FieldOverride]: the fields a person writes, the
// status, the group and the organization ([FieldOrganization]).
func OverrideFields() []string {
	return []string{fieldTitle, fieldExcerpt, fieldDetails, "urgency", "pinned", fieldDeadline, fieldStatus, fieldGroup, FieldOrganization}
}

// FieldOverrideRecord is the full state of a field override as plain
// fields.
type FieldOverrideRecord struct {
	WorkspaceID WorkspaceID
	TaskID      TaskID
	Field       string
	Author      Author
	// Revision is the task revision the explicit edit produced.
	Revision Revision
	// BaseOrigin is the source origin whose value the edit replaced or
	// confirmed, or zero.
	BaseOrigin SourceOriginID
	At         time.Time
}

// FieldOverride says that a field of a task was set deliberately by the
// user or an explicit command of a CLI or MCP client: later scans propose
// a change of it rather than overwrite it (docs/data-model.md §8). A task
// has at most one per field, the latest; the history stays in provenance
// and audit.
type FieldOverride struct{ r FieldOverrideRecord }

// NewFieldOverride checks r and returns it as an override.
func NewFieldOverride(r FieldOverrideRecord) (FieldOverride, error) {
	if err := checkOverride(r); err != nil {
		return FieldOverride{}, errx.Classify(err, ErrValidation)
	}
	r.At = Instant(r.At)
	return FieldOverride{r: r}, nil
}

// RestoreFieldOverride rebuilds a stored override and checks it.
func RestoreFieldOverride(r FieldOverrideRecord) (FieldOverride, error) {
	if err := checkOverride(r); err != nil {
		return FieldOverride{}, errx.ClassifyNew("restore the "+r.Field+" override of task "+r.TaskID.String()+": "+err.Error(),
			ErrCorruptRecord)
	}
	r.At = Instant(r.At)
	return FieldOverride{r: r}, nil
}

func checkOverride(r FieldOverrideRecord) error {
	if r.WorkspaceID.IsZero() || r.TaskID.IsZero() {
		return errors.New("the override's workspace or task is missing")
	}
	if !slices.Contains(OverrideFields(), r.Field) {
		return errors.New("the field " + strconv.Quote(r.Field) + " takes no override")
	}
	if err := r.Author.check(); err != nil {
		return err
	}
	if r.Revision < 1 {
		return errors.New("the revision " + r.Revision.String() + " is below 1")
	}
	if r.At.IsZero() {
		return errors.New("the time of the override is missing")
	}
	return nil
}

// Record returns the override's state as plain fields.
func (o FieldOverride) Record() FieldOverrideRecord { return o.r }

// Field returns the overridden field.
func (o FieldOverride) Field() string { return o.r.Field }

// Revision returns the task revision the explicit edit produced.
func (o FieldOverride) Revision() Revision { return o.r.Revision }

// ContentOf returns what a task's provenance says about its content
// (docs/data-model.md §8): its edges, its field overrides and evidence,
// the origin of each source origin its edges name.
//
// The task has typed content when its creation edge is manual or an
// explicit edit set its title, excerpt or details ([typedFields]). A
// categorization (a move or an organization assignment) and an edit of
// its status, urgency, pin or deadline add no content.
//
// The task has content of unknown origin when no edge records its
// creation, or when a summarized or derived edge names no source origin.
// Migration 0011 gave every task that existed a creation edge and the
// core writes one with each new task, so a missing edge is a store this
// build did not write; nothing records that an origin-less summary came
// only from the task's own typed text. Either way key routing must not
// assume the content is the task's organization's.
func ContentOf(edges []ProvenanceEdge, overrides []FieldOverride, evidence []Origin) TaskContent {
	created, typed, unattributed := false, false, false
	for i := range edges {
		e := &edges[i]
		if e.Creation() {
			created = true
			typed = typed || e.TypedContent()
		}
		if !e.TypedContent() && e.SourceOrigin().IsZero() {
			unattributed = true
		}
	}
	for i := range overrides {
		if slices.Contains(typedFields(), overrides[i].r.Field) {
			typed = true
		}
	}
	return TaskContent{Typed: typed, Unknown: !created || unattributed, Evidence: slices.Clone(evidence)}
}

// typedFields returns the fields of a task whose explicit edit adds typed
// content: the text a person writes.
func typedFields() []string { return []string{fieldTitle, fieldExcerpt, fieldDetails} }

// The wire names of a task's text, of its group and of its status.
const (
	fieldTitle    = "title"
	fieldExcerpt  = "excerpt"
	fieldDetails  = "details"
	fieldGroup    = "group_id"
	fieldStatus   = "status"
	fieldDeadline = "deadline"
)
