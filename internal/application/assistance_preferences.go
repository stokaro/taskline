package application

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

const (
	// CommandSetAssistance records the owner's exclusions for future assistance.
	CommandSetAssistance = "assistance.set"
	// KindAssistance identifies a destination's preferences independently of group edits.
	KindAssistance = "assistance"
)

// AssistancePolicy belongs to the destination, including Inbox. Exclusions
// affect only assistance. They never disable an independent scheduled scan.
type AssistancePolicy struct {
	Workspace string          `json:"workspace_id"`
	Group     string          `json:"group_id,omitzero"`
	Revision  domain.Revision `json:"revision"`
	Excluded  []string        `json:"excluded"`
}

// Check validates a policy read from a receipt, snapshot or client.
func (p AssistancePolicy) Check() error {
	if id, err := domain.ParseWorkspaceID(p.Workspace); err != nil || id.String() != p.Workspace {
		return domain.Invalid("workspace_id", domain.ReasonInvalidValue, "choose a workspace")
	}
	if id, err := optionalID(p.Group, domain.ParseGroupID); err != nil || id.String() != p.Group {
		return domain.Invalid("group_id", domain.ReasonInvalidValue, "choose a group")
	}
	if p.Revision < 1 || len(p.Excluded) > 1024 {
		return domain.Invalid("revision", domain.ReasonInvalidValue, "check the revision and number of exclusions")
	}
	seen := map[string]bool{}
	for _, v := range p.Excluded {
		kind, id, _ := strings.Cut(v, "/")
		var canonical string
		switch kind {
		case "source":
			cid, err := domain.ParseSourceConnectionID(id)
			if err != nil {
				return err
			}
			canonical = cid.String()
		case "key":
			key, err := domain.ParseCredentialID(id)
			if err != nil {
				return err
			}
			canonical = key.String()
		default:
			return domain.Invalid("excluded", domain.ReasonInvalidValue, "choose a source or a key")
		}
		if id != canonical || seen[v] {
			return domain.Invalid("excluded", domain.ReasonInvalidValue, "select distinct canonical identifiers")
		}
		seen[v] = true
	}
	return nil
}

func (p AssistancePolicy) ref() Affected {
	id := p.Group
	if id == "" {
		id = p.Workspace
	}
	return Affected{Kind: KindAssistance, ID: id, Revision: p.Revision}
}
func (p AssistancePolicy) encode() ([]byte, error) { return encodeDoc(p) }
func decodeAssistance(raw []byte) (Entity, error) {
	var p AssistancePolicy
	if err := json.Unmarshal(raw, &p, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	return p, p.Check()
}

// AllowsKey applies an additional restriction to the eligible credentials.
func (p AssistancePolicy) AllowsKey(id domain.CredentialID) bool {
	return !slices.Contains(p.Excluded, "key/"+id.String())
}

// AllowsSource never widens the acquisition grant.
func (p AssistancePolicy) AllowsSource(id domain.SourceConnectionID) bool {
	return !slices.Contains(p.Excluded, "source/"+id.String())
}

// SetAssistance replaces all the exclusions for one destination with a revision check.
type SetAssistance struct {
	Workspace domain.WorkspaceID
	Group     domain.GroupID
	Key       domain.IdempotencyKey
	Expected  domain.Revision
	Excluded  []string
}

// SetAssistance is an owner-only preference. Delegated clients cannot widen access.
func (s *Service) SetAssistance(ctx context.Context, actor Actor, cmd SetAssistance) (MutationResult, error) {
	if !actor.Client.IsZero() {
		return MutationResult{}, ErrForbidden
	}
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	p := AssistancePolicy{
		Workspace: cmd.Workspace.String(), Group: cmd.Group.String(),
		Revision: cmd.Expected + 1, Excluded: slices.Clone(cmd.Excluded),
	}
	slices.Sort(p.Excluded)
	if err := p.Check(); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandSetAssistance, cmd.Workspace, p)
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandSetAssistance, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, _ time.Time) (applied, error) {
			if !cmd.Group.IsZero() {
				if _, err := tx.Group(ctx, cmd.Workspace, cmd.Group); err != nil {
					return applied{}, err
				}
			}
			old, err := tx.AssistancePolicy(ctx, cmd.Workspace, cmd.Group)
			if err != nil {
				return applied{}, err
			}
			if old.Revision != cmd.Expected {
				return applied{}, domain.Invalid("expected_revision", domain.ReasonInvalidValue, "reload the destination's preferences")
			}
			if err := tx.SaveAssistancePolicy(ctx, p); err != nil {
				return applied{}, err
			}
			return applied{entity: p, touched: []AuditEntry{{Kind: KindAssistance, ID: p.ref().ID, Before: cmd.Expected, After: p.Revision}}}, nil
		},
	})
}

// AssistanceOption identifies what could be used for a destination. Each
// actual request also needs a fresh grant for every origin of the task.
type AssistanceOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Engine       string `json:"engine"`
	Organization string `json:"organization_id,omitzero"`
}

// AssistanceSettings is the current inventory, including later additions.
type AssistanceSettings struct {
	Policy  AssistancePolicy   `json:"policy"`
	Options []AssistanceOption `json:"options"`
}

// AssistanceSettings reads all identities, never their tokens or profile contents.
func (s *Service) AssistanceSettings(ctx context.Context, actor Actor, ws domain.WorkspaceID,
	group domain.GroupID,
) (AssistanceSettings, error) {
	if !actor.Client.IsZero() {
		return AssistanceSettings{}, ErrForbidden
	}
	var out AssistanceSettings
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); err != nil {
			return err
		}
		var err error
		out.Policy, err = tx.AssistancePolicy(ctx, ws, group)
		if err != nil {
			return err
		}
		return out.inventory(ctx, tx, ws)
	})
	return out, err
}

func (a *AssistanceSettings) inventory(ctx context.Context, tx ReadTx, ws domain.WorkspaceID) error {
	profiles, err := tx.SourceAccessProfiles(ctx, ws)
	if err != nil {
		return err
	}
	engines := map[domain.SourceAccessProfileID]string{}
	for i := range profiles {
		p := &profiles[i]
		engines[p.ID()] = string(p.Engine())
	}
	sources, err := tx.SourceConnections(ctx, ws)
	if err != nil {
		return err
	}
	for i := range sources {
		s := &sources[i]
		a.Options = append(a.Options, AssistanceOption{
			ID: "source/" + s.ID().String(), Name: s.Record().Provider + " · " + s.Account(),
			Engine: engines[s.AccessProfile()], Organization: s.Organization().String(),
		})
	}
	elig, err := tx.CredentialEligibilities(ctx, ws)
	if err != nil {
		return err
	}
	orgs := map[domain.CredentialID]string{}
	for i := range elig {
		e := &elig[i]
		orgs[e.ID()] = e.Organization().String()
	}
	creds, err := tx.ManagedCredentials(ctx, ws)
	if err != nil {
		return err
	}
	for i := range creds {
		v := &creds[i]
		rec := v.Control.Record()
		a.Options = append(a.Options, AssistanceOption{ID: "key/" + rec.ID.String(), Name: rec.Name, Engine: "key", Organization: orgs[rec.ID]})
	}
	return nil
}
