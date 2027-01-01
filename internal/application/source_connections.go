package application

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// CommandAddSource is the administrative command that registers a source
// connection with its acquisition profile.
const CommandAddSource = "sources.add"

// Source entity kinds in receipts, audit records and the change feed.
const (
	KindSourceConnection    = "source_connection"
	KindSourceAccessProfile = "source_access_profile"
)

// AddSource specifies an explicit acquisition identity and selected
// resources. Both records have the same organization, which is zero
// for a personal source.
type AddSource struct {
	Workspace    domain.WorkspaceID
	Key          domain.IdempotencyKey
	Organization domain.OrganizationID
	Provider     string
	Account      string
	Resources    []string
	Engine       domain.AcquisitionEngine
	Host         string
	Capabilities []domain.AcquisitionCapability
}

// SourceConnectionEntity is the metadata of a registered source.
type SourceConnectionEntity struct {
	Connection domain.SourceConnection
}

func (e SourceConnectionEntity) ref() Affected {
	r := e.Connection.Record()
	return Affected{Kind: KindSourceConnection, ID: r.ID.String(), Revision: r.Revision}
}

type sourceConnectionDoc struct {
	ID            string          `json:"id"`
	Workspace     string          `json:"workspace_id"`
	Revision      domain.Revision `json:"revision"`
	Organization  string          `json:"organization_id,omitzero"`
	Provider      string          `json:"provider"`
	Account       string          `json:"account"`
	Resources     []string        `json:"resources"`
	AccessProfile string          `json:"access_profile_id"`
	CreatedAt     time.Time       `json:"created_at"`
	CreatedBy     string          `json:"created_by"`
	UpdatedAt     time.Time       `json:"updated_at"`
	UpdatedBy     string          `json:"updated_by"`
}

func (e SourceConnectionEntity) encode() ([]byte, error) {
	r := e.Connection.Record()
	return encodeDoc(sourceConnectionDoc{
		ID: r.ID.String(), Workspace: r.WorkspaceID.String(), Revision: r.Revision, Organization: r.Organization.String(),
		Provider: r.Provider, Account: r.Account, Resources: r.Resources, AccessProfile: r.AccessProfile.String(),
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy.String(),
	})
}

func decodeSourceConnectionEntity(b []byte) (Entity, error) {
	var d sourceConnectionDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return nil, corruptSourceReceipt(err)
	}
	id, idErr := domain.ParseSourceConnectionID(d.ID)
	ws, wsErr := domain.ParseWorkspaceID(d.Workspace)
	org, orgErr := optionalID(d.Organization, domain.ParseOrganizationID)
	profile, profileErr := domain.ParseSourceAccessProfileID(d.AccessProfile)
	createdBy, createdErr := domain.ParsePrincipalID(d.CreatedBy)
	updatedBy, updatedErr := domain.ParsePrincipalID(d.UpdatedBy)
	if err := errors.Join(idErr, wsErr, orgErr, profileErr, createdErr, updatedErr); err != nil {
		return nil, corruptSourceReceipt(err)
	}
	conn, err := domain.RestoreSourceConnection(domain.SourceConnectionRecord{
		ID: id, WorkspaceID: ws, Revision: d.Revision, Organization: org, Provider: d.Provider, Account: d.Account,
		Resources: d.Resources, AccessProfile: profile, CreatedAt: d.CreatedAt, CreatedBy: createdBy,
		UpdatedAt: d.UpdatedAt, UpdatedBy: updatedBy,
	})
	if err != nil {
		return nil, corruptSourceReceipt(err)
	}
	return SourceConnectionEntity{Connection: conn}, nil
}

func corruptSourceReceipt(err error) error {
	return errx.ClassifyNew("decode the source receipt result: "+err.Error(), domain.ErrCorruptRecord)
}

// AddSource creates a connection and its profile together. Retrying the
// command returns the same IDs. Source authentication has its own secret
// store and the input, receipt and audit record carry metadata only.
func (s *Service) AddSource(ctx context.Context, actor Actor, cmd AddSource) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandAddSource, cmd.Workspace, struct {
		Organization string                         `json:"organization_id,omitzero"`
		Provider     string                         `json:"provider"`
		Account      string                         `json:"account"`
		Resources    []string                       `json:"resources"`
		Engine       domain.AcquisitionEngine       `json:"engine"`
		Host         string                         `json:"host"`
		Capabilities []domain.AcquisitionCapability `json:"capabilities"`
	}{
		cmd.Organization.String(), cmd.Provider, cmd.Account, cmd.Resources, cmd.Engine, cmd.Host, cmd.Capabilities,
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandAddSource, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return s.addSource(ctx, tx, actor, cmd, now)
		},
	})
}

func (s *Service) addSource(ctx context.Context, tx Tx, actor Actor, cmd AddSource, now time.Time) (applied, error) {
	if err := checkOrganization(ctx, tx, cmd.Workspace, cmd.Organization); err != nil {
		return applied{}, err
	}
	profileID, err := newID(s.ids, domain.SourceAccessProfileID{}, domain.SourceAccessProfileIDFrom, "a source access profile")
	if err != nil {
		return applied{}, err
	}
	connectionID, err := newID(s.ids, domain.SourceConnectionID{}, domain.SourceConnectionIDFrom, "a source connection")
	if err != nil {
		return applied{}, err
	}
	profile, err := domain.CreateSourceAccessProfile(domain.NewSourceAccessProfile{
		ID: profileID, WorkspaceID: cmd.Workspace, Engine: cmd.Engine, Host: cmd.Host, SourceIdentity: cmd.Account,
		Organization: cmd.Organization, Capabilities: cmd.Capabilities, At: now, By: actor.Principal,
	})
	if err != nil {
		return applied{}, err
	}
	conn, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID: connectionID, WorkspaceID: cmd.Workspace, Provider: cmd.Provider, Account: cmd.Account, Organization: cmd.Organization,
		Resources: cmd.Resources, AccessProfile: profileID, At: now, By: actor.Principal,
	})
	if err != nil {
		return applied{}, err
	}
	if err := tx.InsertSourceAccessProfile(ctx, profile); err != nil {
		return applied{}, err
	}
	if err := tx.InsertSourceConnection(ctx, conn); err != nil {
		return applied{}, err
	}
	return applied{
		entity: SourceConnectionEntity{Connection: conn},
		touched: []AuditEntry{
			{Kind: KindSourceConnection, ID: connectionID.String(), After: conn.Record().Revision},
			{Kind: KindSourceAccessProfile, ID: profileID.String(), After: profile.Record().Revision},
		},
	}, nil
}

// GetSourceConnection reads the metadata of one administratively managed
// source in the current workspace.
func (s *Service) GetSourceConnection(
	ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	var conn domain.SourceConnection
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); err != nil {
			return err
		}
		var err error
		conn, err = tx.SourceConnection(ctx, ws, id)
		return err
	})
	return conn, err
}

// ListSourceConnections returns the registered source metadata, including
// sources that have yet to be scheduled.
func (s *Service) ListSourceConnections(
	ctx context.Context, actor Actor, ws domain.WorkspaceID,
) ([]domain.SourceConnection, error) {
	var out []domain.SourceConnection
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		var err error
		out, err = tx.SourceConnections(ctx, ws)
		return err
	})
	return out, err
}

// InstalledSource returns a profile's identity to the local owner. This
// lookup neither authorizes a source read nor grants inference access.
func (s *Service) InstalledSource(
	ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	return s.localSource(ctx, actor, ws, id, domain.EngineAgentCLI, domain.CapabilityModelAssisted)
}

// MCPSource binds a private MCP configuration to its exact, local acquisition identity.
func (s *Service) MCPSource(ctx context.Context, actor Actor, ws domain.WorkspaceID,
	id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	return s.localSource(ctx, actor, ws, id, domain.EngineMCP, domain.CapabilitySearch)
}

func (s *Service) localSource(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.SourceConnectionID,
	engine domain.AcquisitionEngine, capability domain.AcquisitionCapability,
) (domain.SourceConnection, error) {
	if !actor.Client.IsZero() {
		return domain.SourceConnection{}, ErrForbidden
	}
	var conn domain.SourceConnection
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, authErr := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); authErr != nil {
			return authErr
		}
		var readErr error
		conn, readErr = tx.SourceConnection(ctx, ws, id)
		if readErr != nil {
			return readErr
		}
		profiles, readErr := tx.SourceAccessProfiles(ctx, ws)
		if readErr != nil {
			return readErr
		}
		for index := range profiles {
			p := &profiles[index]
			if p.ID() == conn.AccessProfile() && p.Engine() == engine && p.Host() == localSourceHost &&
				p.SourceIdentity() == conn.Account() && p.Organization() == conn.Organization() && p.Allows(capability) {
				return nil
			}
		}
		return ErrForbidden
	})
	return conn, err
}
