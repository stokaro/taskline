package application

import (
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// RemoteLease keeps a remote attempt tied to its source and schedule
// versions inside the same transaction that advances the source cursor.
type RemoteLease struct {
	ScheduleRevision   domain.Revision
	Run                domain.SourceRunID
	Generation         int64
	Deadline           time.Time
	ConnectionRevision domain.Revision
	ProfileRevision    domain.Revision
}

func (s *Service) checkRemotePage(ctx context.Context, tx ReadTx, conn domain.SourceConnection, cmd CommitSourcePage) error {
	lease := cmd.Remote
	if lease == nil {
		return nil
	}
	run, err := tx.SourceRun(ctx, cmd.Workspace, lease.Run)
	if err != nil {
		return err
	}
	sched, found, err := tx.SourceSchedule(ctx, cmd.Workspace, cmd.Connection, cmd.Resource)
	if err != nil {
		return err
	}
	now := s.now()
	if !found || !holds(sched, run, lease.Generation) || !now.Before(lease.Deadline) || !now.Before(run.LeaseUntil) ||
		sched.Capability != cmd.Access.Capability || sched.Revision != lease.ScheduleRevision ||
		run.Connection != conn.ID() || run.Resource != cmd.Resource {
		return ErrRunFenced
	}
	if conn.Record().Revision != lease.ConnectionRevision || conn.AccessProfile() != cmd.Access.Profile {
		return ErrSourceMoved
	}
	return checkRemoteProfile(ctx, tx, cmd)
}

func checkRemoteProfile(ctx context.Context, tx ReadTx, cmd CommitSourcePage) error {
	profiles, err := tx.SourceAccessProfiles(ctx, cmd.Workspace)
	if err != nil {
		return err
	}
	a := cmd.Access
	for i := range profiles {
		profile := &profiles[i]
		if profile.ID() != a.Profile {
			continue
		}
		record := profile.Record()
		if record.Revision == cmd.Remote.ProfileRevision && record.Engine == a.Engine && record.Host == a.Host &&
			record.SourceIdentity == a.Identity && slices.Contains(record.Capabilities, a.Capability) {
			return nil
		}
	}
	return ErrSourceMoved
}

// CheckRemoteStart verifies the outstanding lease and source immediately
// before authorizing a worker to run. CommitSourcePage checks again.
func (s *Service) CheckRemoteStart(ctx context.Context, owner domain.PrincipalID, cmd CommitSourcePage) error {
	if cmd.Remote == nil || !cmd.Progress.Scanning {
		return ErrRunFenced
	}
	return s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		conn, err := sourceOf(ctx, tx, owner, cmd.Workspace, cmd.Connection, cmd.Resource)
		if err != nil {
			return err
		}
		if checkErr := s.checkRemotePage(ctx, tx, conn, cmd); checkErr != nil {
			return checkErr
		}
		return requirePosition(ctx, tx, cmd.Workspace, cmd.Connection, cmd.Resource, cmd.Progress)
	})
}
