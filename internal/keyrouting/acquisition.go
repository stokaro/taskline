package keyrouting

import (
	"context"
	"slices"
	"strconv"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// AcquisitionRequest is one acquisition to route: a selected resource of
// a source connection, the capability the job uses, and the notes whose
// content the job sends to the source.
type AcquisitionRequest struct {
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	Capability domain.AcquisitionCapability
	// Content holds the origins of each note whose content the job sends
	// to the source, such as a search query or an acquisition prompt built
	// from it, read as key routing reads them. It is empty when the job
	// sends no content, as a scheduled scan does.
	Content []domain.NoteOrigins
}

func (r AcquisitionRequest) check() error {
	switch {
	case r.Workspace.IsZero():
		return domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	case r.Connection.IsZero():
		return domain.Invalid("connection_id", domain.ReasonRequired, "the source connection is missing")
	case r.Resource == "":
		return domain.Invalid("resource", domain.ReasonRequired, "the resource is missing")
	case !slices.Contains(domain.AcquisitionCapabilities(), r.Capability):
		return domain.Invalid("capability", domain.ReasonInvalidValue,
			"unknown acquisition capability "+strconv.Quote(string(r.Capability)))
	}
	return nil
}

// AcquisitionReason says why an acquisition is refused.
type AcquisitionReason string

// Acquisition refusal reasons, in the order [SelectProfile] checks them.
const (
	// RefusedConnection is a connection that is not the one requested, or
	// of another workspace.
	RefusedConnection AcquisitionReason = "connection"
	// RefusedResource is a resource the connection has not selected.
	RefusedResource AcquisitionReason = "resource"
	// RefusedProfileMissing is a connection whose access profile no
	// longer exists in its workspace.
	RefusedProfileMissing AcquisitionReason = "profile_missing"
	// RefusedProfileOwner is a profile of another organization than the
	// connection's, or a personal profile for an organization's source,
	// or the reverse.
	RefusedProfileOwner AcquisitionReason = "profile_owner"
	// RefusedIdentity is a profile authorized as another source identity
	// than the connection's account.
	RefusedIdentity AcquisitionReason = "identity"
	// RefusedCapability is a capability the profile may not use.
	RefusedCapability AcquisitionReason = "capability"
	// RefusedContent is content the source may not receive: for an
	// organization's source, content not wholly that organization's, and
	// for a model-assisted job also a note that now belongs to another
	// organization or to nobody; for a personal source, content of an
	// organization that does not allow personal sources, or of unknown
	// origin.
	RefusedContent AcquisitionReason = "content"
)

// ErrAcquisitionRefused classifies a refused acquisition. The error is an
// [*AcquisitionRefusedError] too.
var ErrAcquisitionRefused = errx.NewSentinel("acquisition refused")

// AcquisitionRefusedError is an acquisition that may not run, and why. Nothing
// is substituted for it: a refused organization acquisition is reported as
// unavailable rather than run with another profile or any key.
type AcquisitionRefusedError struct {
	Connection domain.SourceConnectionID
	Resource   string
	Reason     AcquisitionReason
}

// Error describes the refusal.
func (r *AcquisitionRefusedError) Error() string {
	return "the acquisition of " + strconv.Quote(r.Resource) + " through source connection " + r.Connection.String() +
		" is refused: " + string(r.Reason)
}

func refuseAcquisition(req AcquisitionRequest, reason AcquisitionReason) error {
	return errx.Classify(&AcquisitionRefusedError{Connection: req.Connection, Resource: req.Resource, Reason: reason},
		ErrAcquisitionRefused)
}

// AcquisitionGrant lets one acquisition job read one resource through one
// source access profile. Only [SelectProfile] builds one; the zero
// AcquisitionGrant grants nothing. It holds no inference credential.
type AcquisitionGrant struct {
	connection domain.SourceConnection
	profile    domain.SourceAccessProfile
	resource   string
	capability domain.AcquisitionCapability
}

// Profile returns the profile the job uses, or an error classified
// [ErrNoGrant] for the zero AcquisitionGrant.
func (g AcquisitionGrant) Profile() (domain.SourceAccessProfile, error) {
	if g.IsZero() {
		return domain.SourceAccessProfile{}, errx.ClassifyNew("the acquisition grant names no profile", ErrNoGrant)
	}
	return g.profile, nil
}

// IsZero reports whether g is the zero AcquisitionGrant.
func (g AcquisitionGrant) IsZero() bool { return g.profile.ID().IsZero() }

// Connection returns the connection the job reads.
func (g AcquisitionGrant) Connection() domain.SourceConnection { return g.connection }

// Resource returns the selected resource the job reads.
func (g AcquisitionGrant) Resource() string { return g.resource }

// Capability returns the capability the job uses.
func (g AcquisitionGrant) Capability() domain.AcquisitionCapability { return g.capability }

// Origin returns the origin of the evidence the job collects: the
// connection's organization, or personal.
func (g AcquisitionGrant) Origin() domain.Origin { return g.connection.Origin() }

// AcquisitionState is what acquisition selection reads, as it is at the
// call: the requested connection, the profiles of its workspace and the
// personal sources setting of each organization.
type AcquisitionState struct {
	Connection domain.SourceConnection
	Profiles   []domain.SourceAccessProfile
	// PersonalSourcesAllowed reports an organization's
	// personal_sources_allowed setting. Nil allows none.
	PersonalSourcesAllowed func(domain.OrganizationID) bool
}

// SelectProfile returns the grant for the acquisition: the connection's
// own access profile, when the connection has selected the resource, the
// profile has the connection's organization (or is personal for a
// personal connection), is authorized as the connection's account and may
// use the capability, and the source may receive the content the job
// sends. It trusts the state it is given, so only this package calls it,
// from [SelectAcquisition] (internal/archtest). It never looks at another
// profile: an organization's resource is
// acquired only through that organization's profile, and a refusal is an
// error classified [ErrAcquisitionRefused] rather than a general profile,
// another organization's profile or an inference key in its place. An
// invalid request is refused with an error classified
// [domain.ErrValidation].
func SelectProfile(state AcquisitionState, req AcquisitionRequest) (AcquisitionGrant, error) {
	if err := req.check(); err != nil {
		return AcquisitionGrant{}, err
	}
	conn := state.Connection
	if conn.ID() != req.Connection || conn.WorkspaceID() != req.Workspace {
		return AcquisitionGrant{}, refuseAcquisition(req, RefusedConnection)
	}
	if !conn.Selects(req.Resource) {
		return AcquisitionGrant{}, refuseAcquisition(req, RefusedResource)
	}
	i := slices.IndexFunc(state.Profiles, func(p domain.SourceAccessProfile) bool {
		return p.ID() == conn.AccessProfile() && p.WorkspaceID() == conn.WorkspaceID()
	})
	if i < 0 {
		return AcquisitionGrant{}, refuseAcquisition(req, RefusedProfileMissing)
	}
	profile := state.Profiles[i]
	switch {
	case profile.Organization() != conn.Organization():
		return AcquisitionGrant{}, refuseAcquisition(req, RefusedProfileOwner)
	case profile.SourceIdentity() != conn.Account():
		return AcquisitionGrant{}, refuseAcquisition(req, RefusedIdentity)
	case !profile.Allows(req.Capability):
		return AcquisitionGrant{}, refuseAcquisition(req, RefusedCapability)
	case !receives(conn, profile, req, state.PersonalSourcesAllowed):
		return AcquisitionGrant{}, refuseAcquisition(req, RefusedContent)
	}
	return AcquisitionGrant{connection: conn, profile: profile, resource: req.Resource, capability: req.Capability}, nil
}

// receives reports whether the connection's source may receive the
// request's content (docs/security-and-policy.md §1): any source when
// there is none; an organization's source only notes whose content is
// wholly of that organization, and, for a model-assisted job or a profile
// whose engine is an installed agent CLI, whose current effective
// organization is that organization too, since a model on the
// organization's credentials then processes them (rule 5); a personal
// source only content that personal channels may receive.
func receives(
	conn domain.SourceConnection, profile domain.SourceAccessProfile, req AcquisitionRequest, allows func(domain.OrganizationID) bool,
) bool {
	if allows == nil {
		allows = func(domain.OrganizationID) bool { return false }
	}
	org := conn.Organization()
	modelRuns := req.Capability == domain.CapabilityModelAssisted || profile.Engine() == domain.EngineAgentCLI
	for i := range req.Content {
		n := &req.Content[i]
		switch {
		case org.IsZero():
			if !n.Origins.PersonalChannelEligible(allows) {
				return false
			}
		case !n.Origins.OrganizationChannelEligible(org):
			return false
		case modelRuns && n.Effective != org:
			return false
		}
	}
	return true
}

// Sources reads what acquisition selection needs, as it is now. The
// store's read transaction is one.
type Sources interface {
	SourceConnection(ctx context.Context, ws domain.WorkspaceID, id domain.SourceConnectionID) (domain.SourceConnection, error)
	SourceAccessProfiles(ctx context.Context, ws domain.WorkspaceID) ([]domain.SourceAccessProfile, error)
	Organizations(ctx context.Context, ws domain.WorkspaceID) ([]domain.Organization, error)
}

// SelectAcquisition reads the connection, the profiles of its workspace
// and the personal sources setting of each organization from src, and
// selects as [SelectProfile] does. It trusts the origins of the request's
// content, so only the command layer calls it, after it read them in the
// read transaction that src is (application.Service.RouteAcquisition,
// internal/archtest). It reads them at every call, so a
// profile removed, a resource deselected or a setting turned off since the
// previous call is refused at once.
func SelectAcquisition(ctx context.Context, src Sources, req AcquisitionRequest) (AcquisitionGrant, error) {
	if err := req.check(); err != nil {
		return AcquisitionGrant{}, err
	}
	conn, err := src.SourceConnection(ctx, req.Workspace, req.Connection)
	if err != nil {
		return AcquisitionGrant{}, errx.Wrap("read source connection "+req.Connection.String(), err)
	}
	profiles, err := src.SourceAccessProfiles(ctx, req.Workspace)
	if err != nil {
		return AcquisitionGrant{}, errx.Wrap("read the source access profiles of workspace "+req.Workspace.String(), err)
	}
	orgs, err := src.Organizations(ctx, req.Workspace)
	if err != nil {
		return AcquisitionGrant{}, errx.Wrap("read the organizations of workspace "+req.Workspace.String(), err)
	}
	allowed := make(map[domain.OrganizationID]bool, len(orgs))
	for i := range orgs {
		allowed[orgs[i].ID()] = orgs[i].PersonalSourcesAllowed()
	}
	return SelectProfile(AcquisitionState{
		Connection: conn, Profiles: profiles,
		PersonalSourcesAllowed: func(id domain.OrganizationID) bool { return allowed[id] },
	}, req)
}
