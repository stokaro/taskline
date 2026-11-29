package application

import (
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// organizationDoc is the stored form of an organization in a receipt
// result. Like [taskDoc] it is independent of the wire format; members
// added later are omitted when zero.
type organizationDoc struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Revision    int64  `json:"revision"`
	Name        string `json:"name"`
	NameKey     string `json:"name_key"`
	// PersonalSourcesAllowed is left out when false, as every receipt
	// stored before the setting existed has it.
	PersonalSourcesAllowed bool      `json:"personal_sources_allowed,omitzero"`
	CreatedAt              time.Time `json:"created_at"`
	CreatedBy              string    `json:"created_by"`
	UpdatedAt              time.Time `json:"updated_at"`
	UpdatedBy              string    `json:"updated_by"`
}

// groupDoc is the stored form of a group in a receipt result, with the
// effective organization the command returned.
type groupDoc struct {
	ID             string `json:"id"`
	WorkspaceID    string `json:"workspace_id"`
	Revision       int64  `json:"revision"`
	ParentID       string `json:"parent_id,omitzero"`
	Name           string `json:"name"`
	NameKey        string `json:"name_key"`
	SortKey        string `json:"sort_key"`
	OrganizationID string `json:"organization_id,omitzero"`
	// Effective is the effective organization; absent for a personal
	// group.
	Effective  string    `json:"effective_organization_id,omitzero"`
	CreatedAt  time.Time `json:"created_at"`
	CreatedBy  string    `json:"created_by"`
	UpdatedAt  time.Time `json:"updated_at"`
	UpdatedBy  string    `json:"updated_by"`
	ArchivedAt time.Time `json:"archived_at,omitzero"`
	DeletedAt  time.Time `json:"deleted_at,omitzero"`
	// The resume note is absent from results stored before schema 12 and
	// when the group has none.
	ResumeNote      string    `json:"resume_note,omitzero"`
	ResumeUpdatedAt time.Time `json:"resume_updated_at,omitzero"`
}

func encodeOrganization(o domain.Organization) ([]byte, error) {
	r := o.Record()
	return encodeDoc(organizationDoc{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), Name: r.Name, NameKey: r.NameKey,
		PersonalSourcesAllowed: r.PersonalSourcesAllowed,
		CreatedAt:              r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
	})
}

func encodeGroup(e GroupEntity) ([]byte, error) {
	r := e.Group.Record()
	return encodeDoc(groupDoc{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), ParentID: r.ParentID.String(),
		Name: r.Name, NameKey: r.NameKey, SortKey: string(r.SortKey), OrganizationID: r.OrganizationID.String(),
		Effective: e.Organization.String(),
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
		ArchivedAt: r.ArchivedAt, DeletedAt: r.DeletedAt,
		ResumeNote: r.Resume.Text, ResumeUpdatedAt: r.Resume.UpdatedAt,
	})
}

func encodeDoc(doc any) ([]byte, error) {
	b, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		return nil, errx.Wrap("encode the receipt result", err)
	}
	return b, nil
}

// decodeOrganizationEntity and decodeGroupEntity restore the entity stored
// in a receipt result. As for a task, any failure means the stored result
// is corrupt, so the error carries only [domain.ErrCorruptRecord].
func decodeOrganizationEntity(b []byte) (Entity, error) {
	o, err := restoreOrganizationDoc(b)
	if err != nil {
		return nil, errx.ClassifyNew("decode the receipt result: "+err.Error(), domain.ErrCorruptRecord)
	}
	return OrganizationEntity{Organization: o}, nil
}

func decodeGroupEntity(b []byte) (Entity, error) {
	e, err := restoreGroupDoc(b)
	if err != nil {
		return nil, errx.ClassifyNew("decode the receipt result: "+err.Error(), domain.ErrCorruptRecord)
	}
	return e, nil
}

func restoreOrganizationDoc(b []byte) (domain.Organization, error) {
	var d organizationDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return domain.Organization{}, err
	}
	r := domain.OrganizationRecord{
		Revision: domain.Revision(d.Revision), Name: d.Name, NameKey: d.NameKey, PersonalSourcesAllowed: d.PersonalSourcesAllowed,
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
	var ids idParser
	r.ID = parseIDOf(&ids, "id", d.ID, domain.ParseOrganizationID)
	r.WorkspaceID = parseIDOf(&ids, "workspace_id", d.WorkspaceID, domain.ParseWorkspaceID)
	r.CreatedBy = parseIDOf(&ids, "created_by", d.CreatedBy, domain.ParsePrincipalID)
	r.UpdatedBy = parseIDOf(&ids, "updated_by", d.UpdatedBy, domain.ParsePrincipalID)
	if ids.err != nil {
		return domain.Organization{}, ids.err
	}
	return domain.RestoreOrganization(r)
}

func restoreGroupDoc(b []byte) (GroupEntity, error) {
	var d groupDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return GroupEntity{}, err
	}
	r := domain.GroupRecord{
		Revision: domain.Revision(d.Revision), Name: d.Name, NameKey: d.NameKey, SortKey: domain.SortKey(d.SortKey),
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt, ArchivedAt: d.ArchivedAt, DeletedAt: d.DeletedAt,
		Resume: domain.ResumeNote{Text: d.ResumeNote, UpdatedAt: d.ResumeUpdatedAt},
	}
	var ids idParser
	r.ID = parseIDOf(&ids, "id", d.ID, domain.ParseGroupID)
	r.WorkspaceID = parseIDOf(&ids, "workspace_id", d.WorkspaceID, domain.ParseWorkspaceID)
	r.CreatedBy = parseIDOf(&ids, "created_by", d.CreatedBy, domain.ParsePrincipalID)
	r.UpdatedBy = parseIDOf(&ids, "updated_by", d.UpdatedBy, domain.ParsePrincipalID)
	r.ParentID = parseOptional(&ids, "parent_id", d.ParentID, domain.ParseGroupID)
	r.OrganizationID = parseOptional(&ids, "organization_id", d.OrganizationID, domain.ParseOrganizationID)
	effective := parseOptional(&ids, "effective_organization_id", d.Effective, domain.ParseOrganizationID)
	if ids.err != nil {
		return GroupEntity{}, ids.err
	}
	g, err := domain.RestoreGroup(r)
	if err != nil {
		return GroupEntity{}, err
	}
	// A group with an organization of its own, and a root group, have
	// their own as the effective one.
	if (g.IsRoot() || !g.OrganizationID().IsZero()) && effective != g.OrganizationID() {
		return GroupEntity{}, errors.New("the effective organization is not the group's own")
	}
	return GroupEntity{Group: g, Organization: effective}, nil
}

// idParser keeps the first identifier of a document that did not parse.
type idParser struct{ err error }

func parseIDOf[T any](p *idParser, member, s string, parse func(string) (T, error)) T {
	v, err := parse(s)
	if err != nil && p.err == nil {
		p.err = errx.Wrap(member, err)
	}
	return v
}

// parseOptional parses an identifier that is absent, "", for none.
func parseOptional[T any](p *idParser, member, s string, parse func(string) (T, error)) T {
	var zero T
	if s == "" {
		return zero
	}
	return parseIDOf(p, member, s, parse)
}
