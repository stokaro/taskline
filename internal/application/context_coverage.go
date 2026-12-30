package application

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// MaxContextGaps limits the explanation on a compact context card. An
// omitted dependency always leaves the card marked incomplete.
const (
	MaxContextGaps      = 6
	omittedDependencies = "more"
)

// ContextGap describes a source the current picture depends on. No
// resource name is returned after its selection is withdrawn.
type ContextGap struct {
	Provider  string    `json:"provider,omitzero"`
	Resource  string    `json:"resource,omitzero"`
	Reason    string    `json:"reason"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
}

type coverageCheck struct {
	ws   domain.WorkspaceID
	gaps []ContextGap
	seen map[domain.EvidenceID]bool
}

func (c *coverageCheck) add(gap ContextGap) {
	if !slices.Contains(c.gaps, gap) {
		c.gaps = append(c.gaps, gap)
	}
}

func contextGaps(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, target domain.ContextTarget) ([]ContextGap, error) {
	c := coverageCheck{ws: ws, seen: map[domain.EvidenceID]bool{}}
	if err := c.linked(ctx, tx, target); err != nil {
		return nil, err
	}
	if err := c.citations(ctx, tx, target); err != nil {
		return nil, err
	}
	return c.compact(), nil
}

func (c *coverageCheck) compact() []ContextGap {
	if len(c.gaps) > MaxContextGaps {
		c.gaps = c.gaps[:MaxContextGaps]
		c.gaps[MaxContextGaps-1] = ContextGap{Reason: omittedDependencies}
	}
	return c.gaps
}

// Include accepted obligations, even if the user has recorded no fact
// about them. Use the same task and subgroup selection as the card.
func (c *coverageCheck) linked(ctx context.Context, tx ReadTx, target domain.ContextTarget) error {
	if id := target.Task(); !id.IsZero() {
		return c.task(ctx, tx, id)
	}
	scope, err := groupCardScope(ctx, tx, c.ws, target.Group())
	if err != nil {
		return err
	}
	tasks, err := tasksForSnapshot(ctx, tx, c.ws, scope)
	if err != nil {
		return err
	}
	if len(tasks) > MaxSnapshotObligations {
		c.add(ContextGap{Reason: omittedDependencies})
	}
	for i := range min(len(tasks), MaxSnapshotObligations) {
		if err := c.task(ctx, tx, tasks[i].ID()); err != nil {
			return err
		}
	}
	return nil
}

func (c *coverageCheck) task(ctx context.Context, tx ReadTx, id domain.TaskID) error {
	links, err := tx.Proposals(ctx, c.ws, ProposalFilter{Task: id}, maxConflictSources+1)
	if err != nil {
		return err
	}
	if len(links) > maxConflictSources {
		c.add(ContextGap{Reason: omittedDependencies})
	}
	for i := range min(len(links), maxConflictSources) {
		if err := c.check(ctx, tx, links[i].Evidence()); err != nil {
			return err
		}
	}
	return nil
}

func (c *coverageCheck) citations(ctx context.Context, tx ReadTx, target domain.ContextTarget) error {
	ids, err := tx.ContextItemIDs(ctx, c.ws, target, domain.ContextItemID{}, MaxContextItems+1, time.Time{})
	if err != nil {
		return err
	}
	if len(ids) > MaxContextItems {
		c.add(ContextGap{Reason: omittedDependencies})
	}
	for _, id := range ids[:min(len(ids), MaxContextItems)] {
		item, err := tx.ContextItem(ctx, c.ws, id, 0)
		if err != nil {
			return err
		}
		if item.Statement.State == domain.ContextRetracted || item.Statement.State == domain.ContextSuperseded {
			continue
		}
		for _, ref := range item.Statement.Evidence {
			if err := c.check(ctx, tx, ref.Evidence); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *coverageCheck) check(ctx context.Context, tx ReadTx, id domain.EvidenceID) error {
	if c.seen[id] {
		return nil
	}
	c.seen[id] = true
	e, err := tx.Evidence(ctx, c.ws, id)
	if err != nil {
		return err
	}
	conn, err := tx.SourceConnection(ctx, c.ws, e.Connection)
	if errors.Is(err, ErrNotFound) || err == nil && !conn.Selects(e.Resource) {
		c.add(ContextGap{Reason: "unavailable"})
		return nil
	}
	if err != nil {
		return err
	}
	gap := ContextGap{Provider: conn.Record().Provider, Resource: e.Resource}
	if e.State != EvidencePresent || e.VerifiedAt.IsZero() || !e.ContentRemovedAt.IsZero() {
		gap.Reason = "unavailable"
		c.add(gap)
		return nil
	}
	if readErr := c.collection(ctx, tx, &e, gap); readErr != nil {
		return readErr
	}
	stage, err := tx.PendingEvidenceStage(ctx, c.ws, domain.EvidenceRef{Evidence: id, Revision: e.Revision})
	if err != nil {
		return err
	}
	if stage != "" {
		gap.Reason = stage
		gap.CheckedAt = e.VerifiedAt
		c.add(gap)
	}
	return nil
}

func (c *coverageCheck) collection(ctx context.Context, tx ReadTx, e *Evidence, gap ContextGap) error {
	runs, err := tx.SourceRuns(ctx, c.ws, e.Connection, e.Resource, 1)
	if err != nil {
		return err
	}
	gap.Reason = "unchecked"
	if len(runs) > 0 {
		run := &runs[0]
		gap.CheckedAt = run.FinishedAt
		gap.Reason = collectionGap(run)
	}
	if gap.Reason != "" {
		c.add(gap)
	}
	schedule, found, err := tx.SourceSchedule(ctx, c.ws, e.Connection, e.Resource)
	if err != nil || !found {
		return err
	}
	if !schedule.Enabled {
		gap.Reason = "paused"
		c.add(gap)
	} else if schedule.Dirty {
		gap.Reason = "queued"
		c.add(gap)
	}
	return nil
}

func collectionGap(run *SourceRun) string {
	if run.FinishedAt.IsZero() || run.InFlight {
		return "checking"
	}
	if run.Failure != "" {
		return run.Failure
	}
	if run.Coverage != CoverageComplete {
		return "partial"
	}
	return ""
}
