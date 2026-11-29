package domain

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/go-extras/errx"
)

type (
	accessProfileTag struct{}
	connectionTag    struct{}
)

type (
	// SourceAccessProfileID identifies a source access profile.
	SourceAccessProfileID = ID[accessProfileTag]
	// SourceConnectionID identifies a source connection.
	SourceConnectionID = ID[connectionTag]
)

// ParseSourceAccessProfileID parses a lowercase canonical UUIDv4 string.
func ParseSourceAccessProfileID(s string) (SourceAccessProfileID, error) {
	return parseID[accessProfileTag](s)
}

// SourceAccessProfileIDFrom checks that u is a UUIDv4 and returns it as a
// source access profile ID.
func SourceAccessProfileIDFrom(u uuid.UUID) (SourceAccessProfileID, error) {
	return idFrom[accessProfileTag](u)
}

// ParseSourceConnectionID parses a lowercase canonical UUIDv4 string.
func ParseSourceConnectionID(s string) (SourceConnectionID, error) { return parseID[connectionTag](s) }

// SourceConnectionIDFrom checks that u is a UUIDv4 and returns it as a
// source connection ID.
func SourceConnectionIDFrom(u uuid.UUID) (SourceConnectionID, error) { return idFrom[connectionTag](u) }

// AcquisitionEngine is how a source access profile reaches its source
// (docs/connectors-and-agents.md §1).
type AcquisitionEngine string

// Acquisition engines.
const (
	EngineAPI      AcquisitionEngine = "api"
	EngineAgentCLI AcquisitionEngine = "agent_cli"
	EngineMCP      AcquisitionEngine = "mcp"
)

// AcquisitionEngines returns every acquisition engine.
func AcquisitionEngines() []AcquisitionEngine {
	return []AcquisitionEngine{EngineAPI, EngineAgentCLI, EngineMCP}
}

// AcquisitionCapability is a way of reading a source that a profile may
// be allowed to use (docs/refresh-and-reconciliation.md). Every one reads;
// writing to a source is a separate permission that no capability grants.
type AcquisitionCapability string

// Acquisition capabilities.
const (
	// CapabilityDelta reads a cursor, revision or change manifest and
	// acquires changed content only.
	CapabilityDelta AcquisitionCapability = "delta"
	// CapabilityConditionalRead reads an object again only when it
	// changed.
	CapabilityConditionalRead AcquisitionCapability = "conditional_read"
	// CapabilitySearch runs a bounded search or listing over a declared
	// window.
	CapabilitySearch AcquisitionCapability = "search"
	// CapabilityFullScan scans a selected resource in bounded resumable
	// pages.
	CapabilityFullScan AcquisitionCapability = "full_scan"
	// CapabilityModelAssisted lets an installed CLI or source tool run a
	// model to find changes, which spends acquisition usage.
	CapabilityModelAssisted AcquisitionCapability = "model_assisted"
)

// AcquisitionCapabilities returns every acquisition capability.
func AcquisitionCapabilities() []AcquisitionCapability {
	return []AcquisitionCapability{
		CapabilityDelta, CapabilityConditionalRead, CapabilitySearch, CapabilityFullScan, CapabilityModelAssisted,
	}
}

// Limits of source access records, in code points.
const (
	MaxHostLength           = 255
	MaxSourceIdentityLength = 500
	MaxProviderLength       = 64
	MaxAccountLength        = 500
	MaxResourceLength       = 500
	MaxSelectedResources    = 100
)

// Wire names of the members of source access records.
const (
	fieldHost           = "host"
	fieldSourceIdentity = "source_identity"
	fieldCapabilities   = "capabilities"
	fieldProvider       = "provider"
	fieldAccount        = "account"
	fieldResources      = "resources"
)

// SourceAccessProfileRecord is the full state of a source access profile
// as plain fields.
type SourceAccessProfileRecord struct {
	ID          SourceAccessProfileID
	WorkspaceID WorkspaceID
	Revision    Revision
	Engine      AcquisitionEngine
	// Host is the execution host the profile runs on: where the source
	// can be reached with its identity.
	Host string
	// SourceIdentity is the source account the profile is authorized as.
	SourceIdentity string
	// Organization is the organization the profile acquires for, or zero
	// for a personal profile.
	Organization OrganizationID
	// Capabilities are the acquisition capabilities the profile may use:
	// at least one, each once, in byte order.
	Capabilities []AcquisitionCapability
	CreatedAt    time.Time
	CreatedBy    PrincipalID
	UpdatedAt    time.Time
	UpdatedBy    PrincipalID
}

// SourceAccessProfile is the canonical acquisition record
// (docs/connectors-and-agents.md §1): an engine on a host, the source
// identity it is authorized as, whose it is, personal or one
// organization's, and the acquisition capabilities it may use. It is
// separate from every inference credential: no profile is a key, and no
// key acquires a resource. It is a value.
type SourceAccessProfile struct{ r SourceAccessProfileRecord }

// NewSourceAccessProfile is the input of [CreateSourceAccessProfile].
type NewSourceAccessProfile struct {
	ID             SourceAccessProfileID
	WorkspaceID    WorkspaceID
	Engine         AcquisitionEngine
	Host           string
	SourceIdentity string
	Organization   OrganizationID
	Capabilities   []AcquisitionCapability
	At             time.Time
	By             PrincipalID
}

// CreateSourceAccessProfile returns a new source access profile at
// revision 1 with its host and source identity trimmed ([NormalizeLine])
// and its capabilities sorted.
func CreateSourceAccessProfile(in NewSourceAccessProfile) (SourceAccessProfile, error) {
	if err := requireNew(in.ID, "source access profile", in.WorkspaceID, in.By); err != nil {
		return SourceAccessProfile{}, err
	}
	host, err := NormalizeLine(in.Host, fieldHost, MaxHostLength)
	if err != nil {
		return SourceAccessProfile{}, err
	}
	identity, err := NormalizeLine(in.SourceIdentity, fieldSourceIdentity, MaxSourceIdentityLength)
	if err != nil {
		return SourceAccessProfile{}, err
	}
	at := Instant(in.At)
	r := SourceAccessProfileRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Engine: in.Engine, Host: host, SourceIdentity: identity,
		Organization: in.Organization, Capabilities: in.Capabilities,
		CreatedAt: at, CreatedBy: in.By, UpdatedAt: at, UpdatedBy: in.By,
	}
	if r.Capabilities, err = checkProfile(r); err != nil {
		return SourceAccessProfile{}, err
	}
	return SourceAccessProfile{r: r}, nil
}

// RestoreSourceAccessProfile rebuilds a stored source access profile and
// checks it; its host and source identity as stored text
// ([checkStoredLine]).
func RestoreSourceAccessProfile(r SourceAccessProfileRecord) (SourceAccessProfile, error) {
	corrupt := func(err error) error {
		return errx.ClassifyNew("restore source access profile "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return SourceAccessProfile{}, corrupt(err)
	}
	if err := requireNew(r.ID, "source access profile", r.WorkspaceID, r.CreatedBy); err != nil {
		return SourceAccessProfile{}, corrupt(err)
	}
	if err := checkStoredLine(fieldHost, r.Host, MaxHostLength); err != nil {
		return SourceAccessProfile{}, corrupt(err)
	}
	if err := checkStoredLine(fieldSourceIdentity, r.SourceIdentity, MaxSourceIdentityLength); err != nil {
		return SourceAccessProfile{}, corrupt(err)
	}
	var err error
	if r.Capabilities, err = checkProfile(r); err != nil {
		return SourceAccessProfile{}, corrupt(err)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	return SourceAccessProfile{r: r}, nil
}

// checkProfile checks the engine and the capabilities, and returns the
// capabilities sorted.
func checkProfile(r SourceAccessProfileRecord) ([]AcquisitionCapability, error) {
	if !slices.Contains(AcquisitionEngines(), r.Engine) {
		return nil, Invalid("engine", ReasonInvalidValue, "unknown acquisition engine "+strconv.Quote(string(r.Engine)))
	}
	if err := checkListSize(fieldCapabilities, len(r.Capabilities), len(AcquisitionCapabilities())); err != nil {
		return nil, err
	}
	for _, c := range r.Capabilities {
		if !slices.Contains(AcquisitionCapabilities(), c) {
			return nil, Invalid(fieldCapabilities, ReasonInvalidValue, "unknown acquisition capability "+strconv.Quote(string(c)))
		}
	}
	return sortedDistinct(fieldCapabilities, r.Capabilities)
}

// Record returns the profile's state as plain fields.
func (p SourceAccessProfile) Record() SourceAccessProfileRecord {
	r := p.r
	r.Capabilities = slices.Clone(r.Capabilities)
	return r
}

// ID returns the profile's identifier.
func (p SourceAccessProfile) ID() SourceAccessProfileID { return p.r.ID }

// WorkspaceID returns the profile's workspace.
func (p SourceAccessProfile) WorkspaceID() WorkspaceID { return p.r.WorkspaceID }

// Engine returns the profile's acquisition engine.
func (p SourceAccessProfile) Engine() AcquisitionEngine { return p.r.Engine }

// Host returns the execution host the profile runs on.
func (p SourceAccessProfile) Host() string { return p.r.Host }

// SourceIdentity returns the source account the profile is authorized as.
func (p SourceAccessProfile) SourceIdentity() string { return p.r.SourceIdentity }

// Organization returns the organization the profile acquires for, or zero
// for a personal profile.
func (p SourceAccessProfile) Organization() OrganizationID { return p.r.Organization }

// Allows reports whether the profile may use the capability.
func (p SourceAccessProfile) Allows(c AcquisitionCapability) bool {
	_, ok := slices.BinarySearch(p.r.Capabilities, c)
	return ok
}

// SourceConnectionRecord is the full state of a source connection as
// plain fields.
type SourceConnectionRecord struct {
	ID          SourceConnectionID
	WorkspaceID WorkspaceID
	Revision    Revision
	// Provider names the kind of source, such as github or gmail: 1 to
	// [MaxProviderLength] lowercase ASCII letters, digits and underscores.
	Provider string
	// Account is the exact provider account the connection reads.
	Account string
	// Organization is the organization whose source the connection is, or
	// zero for a personal source. Evidence it collects has this origin.
	Organization OrganizationID
	// Resources are the selected resources, such as repositories,
	// channels or folders: at least one, each once, in byte order.
	Resources []string
	// AccessProfile is the profile that acquires the resources. It has
	// the connection's organization, or is personal for a personal
	// connection.
	AccessProfile SourceAccessProfileID
	CreatedAt     time.Time
	CreatedBy     PrincipalID
	UpdatedAt     time.Time
	UpdatedBy     PrincipalID
}

// SourceConnection is one exact provider account, whose it is, personal
// or one organization's, the resources selected in it and the access
// profile that acquires them (docs/connectors-and-agents.md §1). Cursors,
// schedules and availability come with source ingestion (P1-07). It is a
// value.
type SourceConnection struct{ r SourceConnectionRecord }

// NewSourceConnection is the input of [CreateSourceConnection].
type NewSourceConnection struct {
	ID            SourceConnectionID
	WorkspaceID   WorkspaceID
	Provider      string
	Account       string
	Organization  OrganizationID
	Resources     []string
	AccessProfile SourceAccessProfileID
	At            time.Time
	By            PrincipalID
}

// CreateSourceConnection returns a new source connection at revision 1
// with its account and resources trimmed ([NormalizeLine]) and its
// resources sorted. That its profile has the same organization is checked
// by acquisition selection and by the store, which hold both records.
func CreateSourceConnection(in NewSourceConnection) (SourceConnection, error) {
	if err := requireNew(in.ID, "source connection", in.WorkspaceID, in.By); err != nil {
		return SourceConnection{}, err
	}
	if err := checkProvider(in.Provider); err != nil {
		return SourceConnection{}, err
	}
	account, err := NormalizeLine(in.Account, fieldAccount, MaxAccountLength)
	if err != nil {
		return SourceConnection{}, err
	}
	resources, err := normalizeLines(fieldResources, in.Resources, MaxSelectedResources, MaxResourceLength)
	if err != nil {
		return SourceConnection{}, err
	}
	if in.AccessProfile.IsZero() {
		return SourceConnection{}, Invalid("access_profile_id", ReasonRequired, "the access profile is missing")
	}
	at := Instant(in.At)
	return SourceConnection{r: SourceConnectionRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, Provider: in.Provider, Account: account,
		Organization: in.Organization, Resources: resources, AccessProfile: in.AccessProfile,
		CreatedAt: at, CreatedBy: in.By, UpdatedAt: at, UpdatedBy: in.By,
	}}, nil
}

// RestoreSourceConnection rebuilds a stored source connection and checks
// it; its account and resources as stored text ([checkStoredLine]).
func RestoreSourceConnection(r SourceConnectionRecord) (SourceConnection, error) {
	corrupt := func(err error) error {
		return errx.ClassifyNew("restore source connection "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return SourceConnection{}, corrupt(err)
	}
	if err := requireNew(r.ID, "source connection", r.WorkspaceID, r.CreatedBy); err != nil {
		return SourceConnection{}, corrupt(err)
	}
	if err := checkProvider(r.Provider); err != nil {
		return SourceConnection{}, corrupt(err)
	}
	if err := checkStoredLine(fieldAccount, r.Account, MaxAccountLength); err != nil {
		return SourceConnection{}, corrupt(err)
	}
	var err error
	if r.Resources, err = storedLines(fieldResources, r.Resources, MaxSelectedResources, MaxResourceLength); err != nil {
		return SourceConnection{}, corrupt(err)
	}
	if r.AccessProfile.IsZero() {
		return SourceConnection{}, corrupt(Invalid("access_profile_id", ReasonRequired, "the access profile is missing"))
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	return SourceConnection{r: r}, nil
}

func checkProvider(s string) error {
	if s == "" {
		return Invalid(fieldProvider, ReasonRequired, "the provider is empty")
	}
	if strings.ContainsFunc(s, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' }) {
		return Invalid(fieldProvider, ReasonInvalidText, "the provider may hold only lowercase ASCII letters, digits and underscores")
	}
	if len(s) > MaxProviderLength {
		return tooLong(fieldProvider, MaxProviderLength, len(s))
	}
	return nil
}

// Record returns the connection's state as plain fields.
func (c SourceConnection) Record() SourceConnectionRecord {
	r := c.r
	r.Resources = slices.Clone(r.Resources)
	return r
}

// ID returns the connection's identifier.
func (c SourceConnection) ID() SourceConnectionID { return c.r.ID }

// WorkspaceID returns the connection's workspace.
func (c SourceConnection) WorkspaceID() WorkspaceID { return c.r.WorkspaceID }

// Account returns the exact provider account the connection reads.
func (c SourceConnection) Account() string { return c.r.Account }

// Organization returns the organization whose source the connection is,
// or zero for a personal source.
func (c SourceConnection) Organization() OrganizationID { return c.r.Organization }

// Origin returns the origin of the evidence the connection collects: its
// organization's, or personal.
func (c SourceConnection) Origin() Origin { return TypedOrigin(c.r.Organization) }

// AccessProfile returns the profile that acquires the connection's
// resources.
func (c SourceConnection) AccessProfile() SourceAccessProfileID { return c.r.AccessProfile }

// Selects reports whether the resource is one of the connection's
// selected resources.
func (c SourceConnection) Selects(resource string) bool {
	_, ok := slices.BinarySearch(c.r.Resources, resource)
	return ok
}

// OrganizationChannelEligible reports whether content with these origins
// may reach a channel of the organization: one of its connections, its
// acquisition profiles or its MCP connections
// (docs/connectors-and-agents.md, docs/security-and-policy.md §1). Only
// content whose every origin is that organization's may; personal,
// unknown and another organization's content may not, and an empty set
// carries nothing to send.
func (s OriginSet) OrganizationChannelEligible(id OrganizationID) bool {
	return !id.IsZero() && s.onlyOrganization(id)
}
