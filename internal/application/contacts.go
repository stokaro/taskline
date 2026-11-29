package application

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// CreateContact asks for a new contact (docs/data-model.md §6).
type CreateContact struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	// ID is the client-generated contact ID; zero lets the service
	// generate one, which the receipt keeps.
	ID               domain.ContactID
	DisplayName      string
	OrganizationName string
	Note             string
	// Methods are the contact's methods in order; a method with a zero
	// ID gets a generated one.
	Methods []domain.ContactMethod
}

// UpdateContact asks to edit a contact at the revision the caller last
// saw. Methods, when set, replace the list; a method with a zero ID gets
// a generated one.
type UpdateContact struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.ContactID
	ExpectedRevision domain.Revision
	Patch            domain.ContactPatch
}

// DeleteContact asks to delete a contact at the revision the caller last
// saw.
type DeleteContact struct {
	Workspace        domain.WorkspaceID
	Key              domain.IdempotencyKey
	ID               domain.ContactID
	ExpectedRevision domain.Revision
}

// ContactEntity is a contact as a command left it.
type ContactEntity struct {
	Contact domain.Contact
}

func (e ContactEntity) encode() ([]byte, error) { return encodeContact(e.Contact) }

func (e ContactEntity) ref() Affected {
	return Affected{Kind: KindContact, ID: e.Contact.ID().String(), Revision: e.Contact.Revision()}
}

// CreateContact creates a contact. A workspace holds at most
// [domain.MaxContacts]. Creating a contact sends nothing to anyone.
func (s *Service) CreateContact(ctx context.Context, actor Actor, cmd CreateContact) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandCreateContact, cmd.Workspace, struct {
		ID               string      `json:"id,omitzero"`
		DisplayName      string      `json:"display_name"`
		OrganizationName string      `json:"organization_name,omitzero"`
		Note             string      `json:"note,omitzero"`
		Methods          []methodArg `json:"methods,omitzero"`
	}{cmd.ID.String(), cmd.DisplayName, cmd.OrganizationName, cmd.Note, methodArgs(cmd.Methods)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandCreateContact,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.createContact(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) createContact(ctx context.Context, tx Tx, actor Actor, cmd CreateContact, now time.Time) (applied, error) {
	id, err := newID(s.ids, cmd.ID, domain.ContactIDFrom, "a contact")
	if err != nil {
		return applied{}, err
	}
	methods, err := s.methodIDs(cmd.Methods)
	if err != nil {
		return applied{}, err
	}
	c, err := domain.CreateContact(domain.NewContact{
		ID: id, WorkspaceID: cmd.Workspace, DisplayName: cmd.DisplayName, OrganizationName: cmd.OrganizationName,
		Note: cmd.Note, Methods: methods, At: now, By: actor.Principal,
	})
	if err != nil {
		return applied{}, err
	}
	contacts, err := tx.Contacts(ctx, cmd.Workspace)
	if err != nil {
		return applied{}, err
	}
	if len(contacts) >= domain.MaxContacts {
		return applied{}, tooMany("contacts", domain.MaxContacts)
	}
	if err := tx.InsertContact(ctx, c); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return applied{}, domain.Invalid("id", domain.ReasonDuplicate, "the contact ID or a method ID is already in use")
		}
		return applied{}, err
	}
	return applied{entity: ContactEntity{Contact: c}, touched: []AuditEntry{touchContact(domain.Contact{}, c)}}, nil
}

// keptMethodIDs returns the methods with the ID of a method of have for
// each that has none and has the kind and the trimmed value of one that no
// method before it took. Another method without an ID stays without one.
func keptMethodIDs(have, in []domain.ContactMethod) []domain.ContactMethod {
	out := slices.Clone(in)
	taken := map[domain.ContactMethodID]bool{}
	for _, m := range in {
		taken[m.ID] = !m.ID.IsZero()
	}
	for i := range out {
		if !out[i].ID.IsZero() {
			continue
		}
		v := strings.TrimSpace(out[i].Value)
		for _, h := range have {
			if !taken[h.ID] && h.Kind == out[i].Kind && h.Value == v {
				out[i].ID, taken[h.ID] = h.ID, true
				break
			}
		}
	}
	return out
}

// methodIDs returns the methods with a generated ID for each that has
// none.
func (s *Service) methodIDs(in []domain.ContactMethod) ([]domain.ContactMethod, error) {
	out := slices.Clone(in)
	for i := range out {
		id, err := newID(s.ids, out[i].ID, domain.ContactMethodIDFrom, "a contact method")
		if err != nil {
			return nil, err
		}
		out[i].ID = id
	}
	return out, nil
}

// UpdateContact edits a contact at the expected revision. A request that
// changes nothing returns [OutcomeUnchanged]; a method sent without an ID
// keeps the ID of a method of the contact with the same kind and value
// ([keptMethodIDs]), so sending the methods the contact has changes
// nothing. The tasks that relate the
// contact keep their revisions: a task read shows the contact's current
// display name.
func (s *Service) UpdateContact(ctx context.Context, actor Actor, cmd UpdateContact) (MutationResult, error) {
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "contact", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	p := cmd.Patch
	hash, err := requestHash(CommandUpdateContact, cmd.Workspace, struct {
		ID               string                `json:"id"`
		ExpectedRevision int64                 `json:"expected_revision"`
		DisplayName      patchArg[string]      `json:"display_name,omitzero"`
		OrganizationName patchArg[string]      `json:"organization_name,omitzero"`
		Note             patchArg[string]      `json:"note,omitzero"`
		Methods          patchArg[[]methodArg] `json:"methods,omitzero"`
	}{
		cmd.ID.String(), int64(cmd.ExpectedRevision),
		patchArg[string]{p.DisplayName},
		patchArg[string]{p.OrganizationName},
		patchArg[string]{p.Note},
		methodsPatch(p.Methods),
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandUpdateContact,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    contactTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.updateContact(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) updateContact(ctx context.Context, tx Tx, actor Actor, cmd UpdateContact, now time.Time) (applied, error) {
	c, err := tx.Contact(ctx, cmd.Workspace, cmd.ID)
	if err != nil {
		return applied{}, err
	}
	if c.Revision() != cmd.ExpectedRevision {
		return applied{}, revisionConflict(cmd.ExpectedRevision, ContactEntity{Contact: c})
	}
	patch := cmd.Patch
	if v, ok := patch.Methods.Value(); ok {
		methods, idErr := s.methodIDs(keptMethodIDs(c.Record().Methods, v))
		if idErr != nil {
			return applied{}, idErr
		}
		patch.Methods = domain.Set(methods)
	}
	next, changed, err := c.Update(patch, now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if len(changed) > 0 {
		if err := tx.UpdateContact(ctx, next, c.Revision()); err != nil {
			if errors.Is(err, ErrDuplicate) {
				return applied{}, domain.Invalid("methods", domain.ReasonDuplicate, "a method ID is already in use")
			}
			return applied{}, err
		}
	}
	return applied{entity: ContactEntity{Contact: next}, touched: []AuditEntry{touchContact(c, next)}}, nil
}

// DeleteContact deletes a contact and its methods at the expected
// revision, which frees its place under [domain.MaxContacts]. It refuses,
// with [domain.ReasonInUse], a contact that a task relates, a deleted task
// included until it is purged, and names how many tasks do. The result
// and the receipt keep the contact as the delete left it
// ([domain.Contact.Delete]). A delete cannot be undone, so it is the
// owner's: an actor acting through an MCP client gets [ErrForbidden].
func (s *Service) DeleteContact(ctx context.Context, actor Actor, cmd DeleteContact) (MutationResult, error) {
	if !actor.Client.IsZero() {
		return MutationResult{}, s.refuse(ctx, actor, CommandDeleteContact, contactTarget(cmd.ID), errDenied(ReasonOwnerOnly,
			"only the owner deletes contacts, from the taskline command line"))
	}
	if err := requireEntity(cmd.Workspace, cmd.Key, cmd.ID, "contact", cmd.ExpectedRevision); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandDeleteContact, cmd.Workspace, struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expected_revision"`
	}{cmd.ID.String(), int64(cmd.ExpectedRevision)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command:   CommandDeleteContact,
		workspace: cmd.Workspace,
		key:       cmd.Key,
		hash:      hash,
		target:    contactTarget(cmd.ID),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return deleteContact(ctx, tx, actor, cmd, now)
		},
	})
}

func deleteContact(ctx context.Context, tx Tx, actor Actor, cmd DeleteContact, now time.Time) (applied, error) {
	c, err := tx.Contact(ctx, cmd.Workspace, cmd.ID)
	if err != nil {
		return applied{}, err
	}
	if c.Revision() != cmd.ExpectedRevision {
		return applied{}, revisionConflict(cmd.ExpectedRevision, ContactEntity{Contact: c})
	}
	n, err := tx.ContactTaskCount(ctx, cmd.Workspace, cmd.ID)
	if err != nil {
		return applied{}, err
	}
	if n > 0 {
		tasks := "1 task relates"
		if n > 1 {
			tasks = strconv.Itoa(n) + " tasks relate"
		}
		return applied{}, domain.Invalid("id", domain.ReasonInUse,
			tasks+" the contact, deleted tasks included; remove it from them first")
	}
	next, err := c.Delete(now, actor.Principal)
	if err != nil {
		return applied{}, err
	}
	if err := tx.DeleteContact(ctx, cmd.Workspace, cmd.ID, c.Revision()); err != nil {
		return applied{}, err
	}
	return applied{entity: ContactEntity{Contact: next}, touched: []AuditEntry{touchContact(c, next)}}, nil
}

// ListContacts returns the contacts of the workspace by display name,
// compared by [domain.NameKey], then ID.
func (s *Service) ListContacts(ctx context.Context, actor Actor, ws domain.WorkspaceID) ([]domain.Contact, error) {
	if ws.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var out []domain.Contact
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		contacts, err := tx.Contacts(ctx, ws)
		out = contacts
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b domain.Contact) int {
		return cmp.Or(cmp.Compare(domain.NameKey(a.DisplayName()), domain.NameKey(b.DisplayName())),
			cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out, nil
}

// GetContact returns one contact of the workspace with its methods.
func (s *Service) GetContact(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.ContactID) (domain.Contact, error) {
	if ws.IsZero() || id.IsZero() {
		return domain.Contact{}, domain.Invalid("id", domain.ReasonRequired, "the workspace ID or the contact ID is missing")
	}
	var out domain.Contact
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		c, err := tx.Contact(ctx, ws, id)
		out = c
		return err
	})
	if err != nil {
		return domain.Contact{}, err
	}
	return out, nil
}

// touchContact describes what a command did to a contact that was before
// and is after; before is the zero Contact for one the command created.
func touchContact(before, after domain.Contact) AuditEntry {
	return AuditEntry{
		Kind: KindContact, ID: after.ID().String(), Before: before.Revision(), After: after.Revision(),
		Fields: before.ChangedFields(after),
	}
}

// methodArg is a contact method as a request hash covers it.
type methodArg struct {
	ID    string `json:"id,omitzero"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

func methodArgs(in []domain.ContactMethod) []methodArg {
	if len(in) == 0 {
		return nil
	}
	out := make([]methodArg, 0, len(in))
	for _, m := range in {
		out = append(out, methodArg{ID: m.ID.String(), Kind: string(m.Kind), Value: m.Value})
	}
	return out
}

// methodsPatch returns the hashed form of a patch of the methods.
func methodsPatch(p domain.Patch[[]domain.ContactMethod]) patchArg[[]methodArg] {
	if v, ok := p.Value(); ok {
		args := methodArgs(v)
		if args == nil {
			args = []methodArg{}
		}
		return patchArg[[]methodArg]{domain.Set(args)}
	}
	if p.Cleared() {
		return patchArg[[]methodArg]{domain.Clear[[]methodArg]()}
	}
	return patchArg[[]methodArg]{}
}

// contactDoc is the stored form of a contact in a receipt result.
type contactDoc struct {
	ID               string      `json:"id"`
	WorkspaceID      string      `json:"workspace_id"`
	Revision         int64       `json:"revision"`
	DisplayName      string      `json:"display_name"`
	OrganizationName string      `json:"organization_name,omitzero"`
	Note             string      `json:"note,omitzero"`
	Methods          []methodArg `json:"methods,omitzero"`
	CreatedAt        time.Time   `json:"created_at"`
	CreatedBy        string      `json:"created_by"`
	UpdatedAt        time.Time   `json:"updated_at"`
	UpdatedBy        string      `json:"updated_by"`
}

func encodeContact(c domain.Contact) ([]byte, error) {
	r := c.Record()
	return encodeDoc(contactDoc{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), Revision: int64(r.Revision), DisplayName: r.DisplayName,
		OrganizationName: r.OrganizationName, Note: r.Note, Methods: methodArgs(r.Methods),
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
	})
}

func decodeContactEntity(b []byte) (Entity, error) {
	c, err := restoreContactDoc(b)
	if err != nil {
		return nil, errx.ClassifyNew("decode the receipt result: "+err.Error(), domain.ErrCorruptRecord)
	}
	return ContactEntity{Contact: c}, nil
}

func restoreContactDoc(b []byte) (domain.Contact, error) {
	var d contactDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return domain.Contact{}, err
	}
	r := domain.ContactRecord{
		Revision: domain.Revision(d.Revision), DisplayName: d.DisplayName, OrganizationName: d.OrganizationName, Note: d.Note,
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
	var ids idParser
	r.ID = parseIDOf(&ids, "id", d.ID, domain.ParseContactID)
	r.WorkspaceID = parseIDOf(&ids, "workspace_id", d.WorkspaceID, domain.ParseWorkspaceID)
	r.CreatedBy = parseIDOf(&ids, "created_by", d.CreatedBy, domain.ParsePrincipalID)
	r.UpdatedBy = parseIDOf(&ids, "updated_by", d.UpdatedBy, domain.ParsePrincipalID)
	for _, m := range d.Methods {
		id := parseIDOf(&ids, "methods.id", m.ID, domain.ParseContactMethodID)
		r.Methods = append(r.Methods, domain.ContactMethod{ID: id, Kind: domain.ContactMethodKind(m.Kind), Value: m.Value})
	}
	if ids.err != nil {
		return domain.Contact{}, ids.err
	}
	return domain.RestoreContact(r)
}
