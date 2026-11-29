package domain

import (
	"errors"
	"time"

	"github.com/go-extras/errx"
)

// OrganizationRecord is the full state of an organization as plain fields,
// used to store it and to restore it.
type OrganizationRecord struct {
	ID          OrganizationID
	WorkspaceID WorkspaceID
	Revision    Revision
	Name        string
	// NameKey is the key the name is unique by, computed when the name
	// was set ([NameKey]).
	NameKey string
	// PersonalSourcesAllowed says whether personal channels may receive
	// the organization's content ([OriginSet.PersonalChannelEligible]);
	// false for a new organization. It decides no key eligibility.
	PersonalSourcesAllowed bool
	CreatedAt              time.Time
	CreatedBy              PrincipalID
	UpdatedAt              time.Time
	UpdatedBy              PrincipalID
}

// Organization is a workspace-scoped organization that groups, explicit
// task assignments, source origins and organization keys refer to
// (docs/data-model.md §3). Its ID is its identity: a rename keeps it, and
// no two organizations share one, so nothing that refers to an
// organization ever starts to mean another. Its name is unique in its
// workspace by [NameKey]. It is a value: methods that change it return a
// new Organization.
type Organization struct{ r OrganizationRecord }

// NewOrganization is the input of [CreateOrganization].
type NewOrganization struct {
	ID          OrganizationID
	WorkspaceID WorkspaceID
	Name        string
	At          time.Time
	By          PrincipalID
}

// CreateOrganization returns a new organization at revision 1 with its
// name normalized ([NormalizeName]).
func CreateOrganization(in NewOrganization) (Organization, error) {
	if err := requireNew(in.ID, "organization", in.WorkspaceID, in.By); err != nil {
		return Organization{}, err
	}
	name, err := NormalizeName(in.Name)
	if err != nil {
		return Organization{}, err
	}
	at := Instant(in.At)
	return Organization{r: OrganizationRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Name: name, NameKey: NameKey(name),
		CreatedAt: at, CreatedBy: in.By, UpdatedAt: at, UpdatedBy: in.By,
	}}, nil
}

// requireNew checks the identifiers every new entity needs: its own ID,
// the workspace and the acting principal; the argument noun names the
// entity in the message.
func requireNew[K any](id ID[K], noun string, ws WorkspaceID, by PrincipalID) error {
	if id.IsZero() {
		return Invalid("id", ReasonRequired, "the "+noun+" ID is missing")
	}
	if ws.IsZero() {
		return Invalid("workspace_id", ReasonRequired, "the workspace ID is missing")
	}
	if by.IsZero() {
		return Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	return nil
}

// RestoreOrganization rebuilds an organization from a stored record and
// checks the rules that the record alone shows. The name and its key are
// checked as stored text ([checkStoredName]), and the stored key is kept.
func RestoreOrganization(r OrganizationRecord) (Organization, error) {
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return Organization{}, corruptOrganization(r.ID, err)
	}
	if err := requireNew(r.ID, "organization", r.WorkspaceID, r.CreatedBy); err != nil {
		return Organization{}, corruptOrganization(r.ID, err)
	}
	if err := checkStoredName(r.Name, r.NameKey); err != nil {
		return Organization{}, corruptOrganization(r.ID, err)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	return Organization{r: r}, nil
}

func corruptOrganization(id OrganizationID, err error) error {
	return errx.ClassifyNew("restore organization "+id.String()+": "+err.Error(), ErrCorruptRecord)
}

// checkStamps checks the revision and the update stamps of a stored
// entity.
func checkStamps(rev Revision, created, updated time.Time, updatedBy PrincipalID) error {
	if rev < 1 {
		return errors.New("the revision " + rev.String() + " is below 1")
	}
	if created.IsZero() || updated.IsZero() {
		return errors.New("a creation or update time is missing")
	}
	if updatedBy.IsZero() {
		return errors.New("the updating principal is missing")
	}
	return nil
}

// Rename returns the organization with the new name, normalized, and the
// wire names of the fields that changed: name, or none when the name is
// already the same, which keeps the stored key too. A rename keeps the
// ID, so everything that refers to the organization keeps referring to
// it.
func (o Organization) Rename(name string, at time.Time, by PrincipalID) (next Organization, changed []string, err error) {
	if by.IsZero() {
		return Organization{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	if name, err = NormalizeName(name); err != nil {
		return Organization{}, nil, err
	}
	if name == o.r.Name {
		return o, nil, nil
	}
	next = o
	next.r.Name, next.r.NameKey = name, NameKey(name)
	next.r.Revision++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, []string{nameField}, nil
}

// OrganizationPatch is a change of an organization's settings:
// [Organization.Update]. The name has a command of its own
// ([Organization.Rename]).
type OrganizationPatch struct {
	// PersonalSourcesAllowed widens the channels the organization's
	// content may reach, never the keys that may process it
	// (docs/security-and-policy.md §1). It cannot be cleared.
	PersonalSourcesAllowed Patch[bool]
}

// Check reports the invalid members of the patch, as [Organization.Update]
// would.
func (p OrganizationPatch) Check() error {
	if p.PersonalSourcesAllowed.Cleared() {
		return Invalid(personalSourcesField, ReasonRequired,
			"personal_sources_allowed cannot be cleared: set it to true or false, or leave it out to keep it")
	}
	return nil
}

// Update returns the organization with the settings of the patch set, and
// the wire names of the fields that changed ([Organization.ChangedFields]).
// A patch that changes nothing returns the organization as it is with no
// fields. Only the owner changes the settings (docs/security-and-policy.md
// §1).
func (o Organization) Update(p OrganizationPatch, at time.Time, by PrincipalID) (Organization, []string, error) {
	if err := p.Check(); err != nil {
		return Organization{}, nil, err
	}
	if by.IsZero() {
		return Organization{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	next := o
	if v, ok := p.PersonalSourcesAllowed.Value(); ok {
		next.r.PersonalSourcesAllowed = v
	}
	changed := o.ChangedFields(next)
	if len(changed) == 0 {
		return o, nil, nil
	}
	next.r.Revision++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, changed, nil
}

// personalSourcesField is the wire name of personal_sources_allowed.
const personalSourcesField = "personal_sources_allowed"

// ChangedFields returns the wire names of the fields whose values differ
// between o and next; compared with the zero Organization, a new one gives
// name. The identity, the revision and the stamps are left out.
func (o Organization) ChangedFields(next Organization) []string {
	var out []string
	if o.r.Name != next.r.Name {
		out = append(out, nameField)
	}
	if o.r.PersonalSourcesAllowed != next.r.PersonalSourcesAllowed {
		out = append(out, personalSourcesField)
	}
	return out
}

// Record returns the organization's state as plain fields.
func (o Organization) Record() OrganizationRecord { return o.r }

// ID returns the organization's identifier.
func (o Organization) ID() OrganizationID { return o.r.ID }

// WorkspaceID returns the workspace the organization belongs to.
func (o Organization) WorkspaceID() WorkspaceID { return o.r.WorkspaceID }

// Revision returns the organization's current revision.
func (o Organization) Revision() Revision { return o.r.Revision }

// Name returns the organization's name.
func (o Organization) Name() string { return o.r.Name }

// PersonalSourcesAllowed reports whether personal channels may receive the
// organization's content.
func (o Organization) PersonalSourcesAllowed() bool { return o.r.PersonalSourcesAllowed }

// NameKey returns the key its name is unique by: the stored one, or for a
// new name the one [NameKey] computed.
func (o Organization) NameKey() string { return o.r.NameKey }
