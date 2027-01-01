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
		detail, err := gatherNote(ctx, tx, ws, id)
		if err != nil {
			return err
		}
		policy, err := tx.AssistancePolicy(ctx, ws, detail.Task.Task.GroupID())
		if err != nil {
			return err
		}
		return plan.addGatherScopes(ctx, tx, ws, detail.Origins, policy)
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
	detail, err := gatherNote(ctx, tx, cmd.Workspace, cmd.GatherTask)
	if err != nil {
		return err
	}
	policy, err := tx.AssistancePolicy(ctx, cmd.Workspace, detail.Task.Task.GroupID())
	if err != nil {
		return err
	}
	if !policy.AllowsSource(scope.Connection) {
		return ErrForbidden
	}
	_, err = gatherGrant(ctx, tx, cmd.Workspace, scope, detail.Origins)
	if errors.Is(err, keyrouting.ErrAcquisitionRefused) {
		return ErrForbidden
	}
	return err
}

func (plan *SourceOverview) addGatherScopes(ctx context.Context, tx ReadTx, ws domain.WorkspaceID,
	origins domain.NoteOrigins, policy AssistancePolicy,
) error {
	schedules, err := tx.SourceSchedules(ctx, ws)
	if err != nil {
		return err
	}
	used := map[domain.SourceConnectionID]bool{}
	for i := range schedules {
		scope := &schedules[i]
		if !scope.Enabled || !policy.AllowsSource(scope.Connection) {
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

// A group move, new schedule or exclusion while the source was
// reading must also fence the write of the returned evidence.
func recheckGatherPage(ctx context.Context, tx ReadTx, cmd CommitSourcePage) error {
	if cmd.GatherTask.IsZero() {
		return nil
	}
	return recheckGatherScope(ctx, tx, cmd.Workspace, cmd.GatherTask, &SourceSchedule{
		Connection: cmd.Connection, Resource: cmd.Resource, Capability: cmd.Access.Capability,
	})
}

func recheckGatherScope(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID, scope *SourceSchedule) error {
	_, scheduled, err := tx.SourceSchedule(ctx, ws, scope.Connection, scope.Resource)
	if err != nil {
		return err
	}
	if scheduled {
		return ErrForbidden
	}
	return checkGatherRefresh(ctx, tx, RefreshSource{Workspace: ws, GatherTask: id}, scope)
}

func gatherNote(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, id domain.TaskID) (TaskDetail, error) {
	d, err := readTaskDetail(ctx, tx, ws, id)
	if err != nil {
		return TaskDetail{}, err
	}
	if d.Task.Task.Deleted() {
		return TaskDetail{}, ErrNotFound
	}
	return d, nil
}
