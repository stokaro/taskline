package application

import (
	"context"
	"errors"
	"slices"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// AssistScope binds a single read to an existing account and resource.
// A paused scope is never treated as an unscheduled connection.
type AssistScope struct {
	ConnectionID string `json:"connection_id"`
	Resource     string `json:"resource"`
	Capability   string `json:"capability"`
	Scheduled    bool   `json:"scheduled"`
}

// AssistScopes is a snapshot for presentation. Each actual scan repeats
// the grant and exclusion checks, including after a task move.
func (s *Service) AssistScopes(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.TaskID,
	scope domain.Scopes,
) ([]AssistScope, error) {
	var out []AssistScope
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, scope); err != nil {
			return err
		}
		d, err := gatherNote(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		policy, err := tx.AssistancePolicy(ctx, ws, d.Task.Task.GroupID())
		if err != nil {
			return err
		}
		candidates, err := assistanceCandidates(ctx, tx, ws, policy)
		if err != nil {
			return err
		}
		for _, candidate := range candidates {
			cid, err := domain.ParseSourceConnectionID(candidate.ConnectionID)
			if err != nil {
				return err
			}
			_, err = keyrouting.SelectAcquisition(ctx, tx, keyrouting.AcquisitionRequest{
				Workspace: ws, Connection: cid, Resource: candidate.Resource, Capability: domain.AcquisitionCapability(candidate.Capability),
				Content: []domain.NoteOrigins{d.Origins},
			})
			if errors.Is(err, keyrouting.ErrAcquisitionRefused) {
				continue
			}
			if err != nil {
				return err
			}
			out = append(out, candidate)
		}
		return nil
	})
	return out, err
}

func assistanceCandidates(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, policy AssistancePolicy) ([]AssistScope, error) {
	sources, err := tx.SourceConnections(ctx, ws)
	if err != nil {
		return nil, err
	}
	profiles, err := tx.SourceAccessProfiles(ctx, ws)
	if err != nil {
		return nil, err
	}
	schedules, err := tx.SourceSchedules(ctx, ws)
	if err != nil {
		return nil, err
	}
	known := map[string]SourceSchedule{}
	for i := range schedules {
		s := &schedules[i]
		known[SourceScheduleID(s.Connection, s.Resource)] = *s
	}
	var options []AssistScope
	for i := range sources {
		conn := &sources[i]
		if !policy.AllowsSource(conn.ID()) {
			continue
		}
		index := slices.IndexFunc(profiles, func(p domain.SourceAccessProfile) bool { return p.ID() == conn.AccessProfile() })
		if index < 0 || !supportsGather(profiles[index], conn.Record().Provider) {
			continue
		}
		for _, resource := range conn.Record().Resources {
			scope, found := known[SourceScheduleID(conn.ID(), resource)]
			if found && !scope.Enabled {
				continue
			}
			if ability := scopeCapability(profiles[index], scope); ability != "" {
				options = append(options, AssistScope{conn.ID().String(), resource, string(ability), found})
			}
		}
	}
	return options, nil
}

const localSourceHost = "local"

func supportsGather(profile domain.SourceAccessProfile, provider string) bool {
	if profile.Host() != localSourceHost {
		return false
	}
	switch profile.Engine() {
	case domain.EngineAPI:
		return true
	case domain.EngineMCP, domain.EngineAgentCLI:
		return provider == "slack" || provider == "jira"
	default:
		return false
	}
}

func scopeCapability(p domain.SourceAccessProfile, s SourceSchedule) domain.AcquisitionCapability {
	if !s.Connection.IsZero() {
		return s.Capability
	}
	if p.Engine() == domain.EngineAgentCLI && p.Allows(domain.CapabilityModelAssisted) {
		return domain.CapabilityModelAssisted
	}
	if p.Allows(domain.CapabilitySearch) {
		return domain.CapabilitySearch
	}
	if p.Allows(domain.CapabilityDelta) {
		return domain.CapabilityDelta
	}
	return ""
}

// QueueGather requests a coalesced refresh of an existing enabled schedule.
func (s *Service) QueueGather(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.TaskID, scope AssistScope) error {
	u, err := s.ids.NewUUID()
	if err != nil {
		return err
	}
	key, err := domain.IdempotencyKeyFrom(u)
	if err != nil {
		return err
	}
	cid, err := domain.ParseSourceConnectionID(scope.ConnectionID)
	if err != nil {
		return err
	}
	_, err = s.RefreshSource(ctx, actor, RefreshSource{Workspace: ws, Key: key, GatherTask: id, Connection: cid, Resource: scope.Resource})
	return err
}
