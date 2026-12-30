package application

import (
	"context"
	"errors"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// GatherSources is the plan for one saved note. Read the current note,
// inherited organization, source profiles and policy in one transaction.
// No body or title leaves the workspace. Gathering requests ordinary
// incremental scans and matches their results locally.
func (s *Service) GatherSources(ctx context.Context, actor Actor, ws domain.WorkspaceID, id domain.TaskID) (SourceOverview, error) {
	var plan SourceOverview
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeRead); err != nil {
			return err
		}
		detail, err := readTaskDetail(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		return plan.addGatherScopes(ctx, tx, ws, detail.Origins)
	})
	if err != nil {
		return SourceOverview{}, err
	}
	return plan, nil
}

func gatherGrant(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, scope *SourceSchedule, note domain.NoteOrigins) (
	keyrouting.AcquisitionGrant, error,
) {
	return keyrouting.SelectAcquisition(ctx, tx, keyrouting.AcquisitionRequest{
		Workspace: ws, Connection: scope.Connection, Resource: scope.Resource, Capability: scope.Capability, Content: []domain.NoteOrigins{note},
	})
}

func checkGatherRefresh(ctx context.Context, tx ReadTx, cmd RefreshSource, scope *SourceSchedule) error {
	if cmd.GatherTask.IsZero() {
		return nil
	}
	detail, err := readTaskDetail(ctx, tx, cmd.Workspace, cmd.GatherTask)
	if err != nil {
		return err
	}
	_, err = gatherGrant(ctx, tx, cmd.Workspace, scope, detail.Origins)
	if errors.Is(err, keyrouting.ErrAcquisitionRefused) {
		return ErrForbidden
	}
	return err
}

func (plan *SourceOverview) addGatherScopes(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, origins domain.NoteOrigins) error {
	schedules, err := tx.SourceSchedules(ctx, ws)
	if err != nil {
		return err
	}
	used := map[domain.SourceConnectionID]bool{}
	for i := range schedules {
		scope := &schedules[i]
		if !scope.Enabled {
			continue
		}
		grant, routeErr := gatherGrant(ctx, tx, ws, scope, origins)
		if errors.Is(routeErr, keyrouting.ErrAcquisitionRefused) {
			continue
		}
		if routeErr != nil {
			return routeErr
		}
		if !used[scope.Connection] {
			plan.Connections = append(plan.Connections, grant.Connection())
			used[scope.Connection] = true
		}
		progress, readErr := tx.SourceProgress(ctx, ws, scope.Connection, scope.Resource)
		if readErr != nil {
			return readErr
		}
		stage, stageErr := tx.SourceProcessing(ctx, FlowScope{Workspace: ws, Connection: scope.Connection, Resource: scope.Resource})
		if stageErr != nil {
			return stageErr
		}
		plan.Scopes = append(plan.Scopes, SourceScope{Schedule: *scope, Progress: progress, Processing: stage})
	}
	return nil
}
