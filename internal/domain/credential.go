package domain

import (
	"slices"
	"strconv"
	"time"
	"uuid"

	"github.com/go-extras/errx"
)

type credentialTag struct{}

// CredentialID identifies an inference credential. Its eligibility
// ([CredentialEligibility]) has the same ID, and so do the secret
// reference, budget and health that credential management adds (P1-14).
type CredentialID = ID[credentialTag]

// ParseCredentialID parses a lowercase canonical UUIDv4 string.
func ParseCredentialID(s string) (CredentialID, error) { return parseID[credentialTag](s) }

// CredentialIDFrom checks that u is a UUIDv4 and returns it as a
// credential ID.
func CredentialIDFrom(u uuid.UUID) (CredentialID, error) { return idFrom[credentialTag](u) }

// CredentialScope says which notes an inference credential may process
// (docs/security-and-policy.md §1).
type CredentialScope string

// Credential scopes.
const (
	// CredentialGeneral may process every note: personal, of any
	// organization, or mixed ([NoteOrigins.GeneralKeyEligible]).
	CredentialGeneral CredentialScope = "general"
	// CredentialOrganization may process only a note that is wholly its
	// organization's ([NoteOrigins.OrganizationKeyEligible]).
	CredentialOrganization CredentialScope = "organization"
)

// CredentialScopes returns every credential scope.
func CredentialScopes() []CredentialScope {
	return []CredentialScope{CredentialGeneral, CredentialOrganization}
}

// Valid reports whether s is one of the defined scopes.
func (s CredentialScope) Valid() bool { return slices.Contains(CredentialScopes(), s) }

// Limits of a credential eligibility. Model and endpoint lengths are in
// code points.
const (
	MaxCredentialModels    = 50
	MaxCredentialEndpoints = 10
	MaxModelLength         = 200
	MaxEndpointLength      = 2048
)

// Wire names of the members of a credential eligibility.
const (
	fieldModels    = "models"
	fieldEndpoints = "endpoints"
)

// CredentialEligibilityRecord is the full state of a credential
// eligibility as plain fields.
type CredentialEligibilityRecord struct {
	ID          CredentialID
	WorkspaceID WorkspaceID
	Revision    Revision
	Scope       CredentialScope
	// Organization is the organization of an organization credential and
	// zero for a general one.
	Organization OrganizationID
	// Principal is the execution principal the credential is bound to:
	// only a request run for that principal in WorkspaceID may use it.
	Principal PrincipalID
	// Models and Endpoints are the models and endpoints the credential may
	// call: at least one of each, each once, in byte order.
	Models    []string
	Endpoints []string
	CreatedAt time.Time
	CreatedBy PrincipalID
	UpdatedAt time.Time
	UpdatedBy PrincipalID
}

// CredentialEligibility is the part of an inference credential that key
// routing reads (docs/data-model.md §8): its scope, general or one
// organization's, the models and endpoints it may call, and the execution
// principal and workspace it is bound to. Only the key router decides
// from it which requests the credential may serve. It is a value.
type CredentialEligibility struct{ r CredentialEligibilityRecord }

// NewCredentialEligibility is the input of [CreateCredentialEligibility].
type NewCredentialEligibility struct {
	ID           CredentialID
	WorkspaceID  WorkspaceID
	Scope        CredentialScope
	Organization OrganizationID
	Principal    PrincipalID
	Models       []string
	Endpoints    []string
	At           time.Time
	By           PrincipalID
}

// CreateCredentialEligibility returns a new credential eligibility at
// revision 1 with its models and endpoints trimmed ([NormalizeLine]) and
// sorted.
func CreateCredentialEligibility(in NewCredentialEligibility) (CredentialEligibility, error) {
	if err := requireNew(in.ID, "credential", in.WorkspaceID, in.By); err != nil {
		return CredentialEligibility{}, err
	}
	models, err := normalizeLines(fieldModels, in.Models, MaxCredentialModels, MaxModelLength)
	if err != nil {
		return CredentialEligibility{}, err
	}
	endpoints, err := normalizeLines(fieldEndpoints, in.Endpoints, MaxCredentialEndpoints, MaxEndpointLength)
	if err != nil {
		return CredentialEligibility{}, err
	}
	at := Instant(in.At)
	r := CredentialEligibilityRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Scope: in.Scope, Organization: in.Organization,
		Principal: in.Principal, Models: models, Endpoints: endpoints,
		CreatedAt: at, CreatedBy: in.By, UpdatedAt: at, UpdatedBy: in.By,
	}
	if err := checkCredentialBinding(r); err != nil {
		return CredentialEligibility{}, err
	}
	return CredentialEligibility{r: r}, nil
}

// RestoreCredentialEligibility rebuilds a stored credential eligibility
// and checks it. The stored models and endpoints are checked as stored
// text ([checkStoredLine]) and sorted.
func RestoreCredentialEligibility(r CredentialEligibilityRecord) (CredentialEligibility, error) {
	corrupt := func(err error) error {
		return errx.ClassifyNew("restore credential eligibility "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return CredentialEligibility{}, corrupt(err)
	}
	if err := requireNew(r.ID, "credential", r.WorkspaceID, r.CreatedBy); err != nil {
		return CredentialEligibility{}, corrupt(err)
	}
	if err := checkCredentialBinding(r); err != nil {
		return CredentialEligibility{}, corrupt(err)
	}
	var err error
	if r.Models, err = storedLines(fieldModels, r.Models, MaxCredentialModels, MaxModelLength); err != nil {
		return CredentialEligibility{}, corrupt(err)
	}
	if r.Endpoints, err = storedLines(fieldEndpoints, r.Endpoints, MaxCredentialEndpoints, MaxEndpointLength); err != nil {
		return CredentialEligibility{}, corrupt(err)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	return CredentialEligibility{r: r}, nil
}

// checkCredentialBinding checks the scope, its organization and the
// execution principal.
func checkCredentialBinding(r CredentialEligibilityRecord) error {
	if !r.Scope.Valid() {
		return Invalid("scope", ReasonInvalidValue, "unknown credential scope "+strconv.Quote(string(r.Scope)))
	}
	if (r.Scope == CredentialOrganization) == r.Organization.IsZero() {
		return Invalid("organization_id", ReasonInvalidValue, "the credential scope "+string(r.Scope)+
			" does not go with the organization "+strconv.Quote(r.Organization.String()))
	}
	if r.Principal.IsZero() {
		return Invalid("principal_id", ReasonRequired, "the execution principal is missing")
	}
	return nil
}

// Record returns the eligibility's state as plain fields.
func (c CredentialEligibility) Record() CredentialEligibilityRecord {
	r := c.r
	r.Models, r.Endpoints = slices.Clone(r.Models), slices.Clone(r.Endpoints)
	return r
}

// ID returns the credential's identifier.
func (c CredentialEligibility) ID() CredentialID { return c.r.ID }

// Revision is the version of this credential's eligibility.
func (c CredentialEligibility) Revision() Revision { return c.r.Revision }

// WorkspaceID returns the workspace the credential is bound to.
func (c CredentialEligibility) WorkspaceID() WorkspaceID { return c.r.WorkspaceID }

// Scope returns the credential's scope.
func (c CredentialEligibility) Scope() CredentialScope { return c.r.Scope }

// Organization returns the organization of an organization credential,
// or zero for a general one.
func (c CredentialEligibility) Organization() OrganizationID { return c.r.Organization }

// Principal returns the execution principal the credential is bound to.
func (c CredentialEligibility) Principal() PrincipalID { return c.r.Principal }

// AllowsModel reports whether the credential may call the model.
func (c CredentialEligibility) AllowsModel(model string) bool {
	_, ok := slices.BinarySearch(c.r.Models, model)
	return ok
}

// AllowsEndpoint reports whether the credential may call the endpoint.
func (c CredentialEligibility) AllowsEndpoint(endpoint string) bool {
	_, ok := slices.BinarySearch(c.r.Endpoints, endpoint)
	return ok
}

// Admits reports whether the credential's scope admits the note: a
// general credential every note, an organization credential only a note
// that is wholly its organization's (docs/security-and-policy.md §1,
// rules 1 to 5 and 7). A credential of no known scope, such as the zero
// value, admits none.
func (c CredentialEligibility) Admits(n NoteOrigins) bool {
	switch c.r.Scope {
	case CredentialGeneral:
		return n.GeneralKeyEligible()
	case CredentialOrganization:
		return !c.r.Organization.IsZero() && n.OrganizationKeyEligible(c.r.Organization)
	default:
		return false
	}
}

// normalizeLines trims and checks each member of a list of single lines
// ([NormalizeLine]) and returns them sorted: at least one and at most
// maxItems members, each of 1 to limit code points, and none twice.
func normalizeLines(field string, items []string, maxItems, limit int) ([]string, error) {
	if err := checkListSize(field, len(items), maxItems); err != nil {
		return nil, err
	}
	out := make([]string, len(items))
	for i, s := range items {
		n, err := NormalizeLine(s, field, limit)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return sortedDistinct(field, out)
}

// storedLines checks a stored list of single lines as [normalizeLines]
// does, but each member as stored text ([checkStoredLine]), and returns
// them sorted.
func storedLines(field string, items []string, maxItems, limit int) ([]string, error) {
	if err := checkListSize(field, len(items), maxItems); err != nil {
		return nil, err
	}
	for _, s := range items {
		if err := checkStoredLine(field, s, limit); err != nil {
			return nil, err
		}
	}
	return sortedDistinct(field, items)
}

func checkListSize(field string, n, maxItems int) error {
	if n == 0 {
		return Invalid(field, ReasonRequired, "the "+field+" list is empty")
	}
	if n > maxItems {
		return Invalid(field, ReasonTooLong, "the "+field+" list has "+strconv.Itoa(n)+" members, more than "+
			strconv.Itoa(maxItems))
	}
	return nil
}

// sortedDistinct returns a sorted copy of items and refuses a member that
// occurs twice.
func sortedDistinct[S ~string](field string, items []S) ([]S, error) {
	out := slices.Clone(items)
	slices.Sort(out)
	for i := 1; i < len(out); i++ {
		if out[i] == out[i-1] {
			return nil, Invalid(field, ReasonDuplicate, "the "+field+" list has "+strconv.Quote(string(out[i]))+" twice")
		}
	}
	return out, nil
}
