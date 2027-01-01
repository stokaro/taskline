package application_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// memCollection holds the records of source collection of memState. They
// follow the port as the SQLite store does: one piece of evidence per
// connection and external ID, the versions seen kept apart from the
// evidence, and a proposal refused when its ID or its deduplication key
// is taken.
type memCollection struct {
	assistance  map[domain.GroupID]application.AssistancePolicy
	guides      map[[32]byte]application.GuideChoice
	processing  map[string]application.EvidenceWork
	deferred    map[string]time.Time
	progress    map[progressKey]contract.Progress
	evidence    map[domain.EvidenceID]application.Evidence
	revisions   map[evidenceRevisionKey]application.EvidenceRevision
	items       map[contextItemKey]domain.ContextItem
	changes     []memContextChange
	preferences map[application.AttentionQuery]application.AttentionRule
	changeReads map[memContextRead]bool
	feedback    map[memContextRead]time.Time
	reviews     map[domain.ReviewConditionID]domain.ReviewCondition
	checks      map[domain.ReviewConditionID]domain.Revision
	versions    map[versionKey]bool
	proposals   map[domain.ProposalID]domain.CaptureProposal
	schedules   map[progressKey]application.SourceSchedule
	runs        map[domain.SourceRunID]application.SourceRun
}

type progressKey struct {
	conn     domain.SourceConnectionID
	resource string
}

type versionKey struct {
	conn                domain.SourceConnectionID
	externalID, version string
}

type evidenceRevisionKey struct {
	workspace domain.WorkspaceID
	id        domain.EvidenceID
	revision  domain.Revision
}

func (c memCollection) clone() memCollection {
	return memCollection{
		processing: maps.Clone(c.processing), deferred: maps.Clone(c.deferred),
		progress: maps.Clone(c.progress), evidence: maps.Clone(c.evidence), versions: maps.Clone(c.versions),
		revisions: maps.Clone(c.revisions), proposals: maps.Clone(c.proposals), schedules: maps.Clone(c.schedules),
		runs: maps.Clone(c.runs), items: maps.Clone(c.items), reviews: maps.Clone(c.reviews), checks: maps.Clone(c.checks),
		preferences: maps.Clone(c.preferences), assistance: maps.Clone(c.assistance), guides: maps.Clone(c.guides),
		changes: slices.Clone(c.changes), changeReads: maps.Clone(c.changeReads), feedback: maps.Clone(c.feedback),
	}
}

// Equal reports whether c and o hold the same records, by their printed
// fields, as [memRouting.Equal] does.
func (c memCollection) Equal(o memCollection) bool { return slices.Equal(c.printed(), o.printed()) }

func (c memCollection) printed() []string {
	var out []string
	for k := range c.progress {
		out = append(out, fmt.Sprintf("progress %v %+v", k, c.progress[k]))
	}
	for id := range c.evidence {
		out = append(out, fmt.Sprintf("evidence %+v", c.evidence[id]))
	}
	for k := range c.versions {
		out = append(out, fmt.Sprintf("version %v", k))
	}
	for k := range c.revisions {
		out = append(out, fmt.Sprintf("revision %v %+v", k, c.revisions[k]))
	}
	for k := range c.items {
		out = append(out, fmt.Sprintf("context item %v %+v", k, c.items[k]))
	}
	for i := range c.changes {
		delta := &c.changes[i]
		out = append(out, fmt.Sprintf("context change %+v", delta))
	}
	for key, seen := range c.changeReads {
		out = append(out, fmt.Sprintf("context change read %+v %t", key, seen))
	}
	for k := range c.reviews {
		out = append(out, fmt.Sprintf("review %v %+v", k, c.reviews[k]))
	}
	for id, revision := range c.checks {
		out = append(out, fmt.Sprintf("review check %s %d", id, revision))
	}
	for id := range c.proposals {
		out = append(out, fmt.Sprintf("proposal %+v", c.proposals[id].Record()))
	}
	for k := range c.schedules {
		out = append(out, fmt.Sprintf("schedule %+v", c.schedules[k]))
	}
	for id := range c.runs {
		out = append(out, fmt.Sprintf("run %+v", c.runs[id]))
	}
	slices.Sort(out)
	return out
}

func (tx *memTx) SourceConnections(_ context.Context, ws domain.WorkspaceID) ([]domain.SourceConnection, error) {
	return byID(tx.s.routing.connections, ws, domain.SourceConnection.WorkspaceID, domain.SourceConnection.ID), nil
}

func (tx *memTx) SourceProgress(
	_ context.Context, _ domain.WorkspaceID, c domain.SourceConnectionID, resource string,
) (contract.Progress, error) {
	return tx.s.collection.progress[progressKey{c, resource}], nil
}

func (tx *memTx) SaveSourceProgress(
	_ context.Context, _ domain.WorkspaceID, c domain.SourceConnectionID, resource string, p contract.Progress, _ time.Time,
) error {
	if tx.s.collection.progress == nil {
		tx.s.collection.progress = map[progressKey]contract.Progress{}
	}
	tx.s.collection.progress[progressKey{c, resource}] = p
	return nil
}

func (tx *memTx) Evidence(_ context.Context, ws domain.WorkspaceID, id domain.EvidenceID) (application.Evidence, error) {
	e, ok := tx.s.collection.evidence[id]
	if !ok || e.Workspace != ws {
		return application.Evidence{}, errx.Classify(errors.New("the evidence does not exist"), application.ErrNotFound)
	}
	return e, nil
}

func (tx *memTx) EvidenceOf(
	_ context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, externalID string,
) (application.Evidence, bool, error) {
	for id := range tx.s.collection.evidence {
		if e := tx.s.collection.evidence[id]; e.Workspace == ws && e.Connection == c && e.ExternalID == externalID {
			return e, true, nil
		}
	}
	return application.Evidence{}, false, nil
}

func (tx *memTx) SaveEvidence(ctx context.Context, e application.Evidence) error {
	if err := application.CheckEvidence(e); err != nil {
		return err
	}
	other, found, err := tx.EvidenceOf(ctx, e.Workspace, e.Connection, e.ExternalID)
	if err != nil {
		return err
	}
	if found && other.ID != e.ID {
		return application.ErrDuplicate
	}
	if tx.s.collection.evidence == nil {
		tx.s.collection.evidence = map[domain.EvidenceID]application.Evidence{}
	}
	tx.s.collection.evidence[e.ID] = e
	return nil
}

func (tx *memTx) RecordEvidenceRevision(_ context.Context, ws domain.WorkspaceID, id domain.EvidenceID,
	r application.EvidenceRevision,
) error {
	key := evidenceRevisionKey{ws, id, r.Revision}
	if _, found := tx.s.collection.revisions[key]; found {
		return application.ErrDuplicate
	}
	if tx.s.collection.revisions == nil {
		tx.s.collection.revisions = map[evidenceRevisionKey]application.EvidenceRevision{}
	}
	tx.s.collection.revisions[key] = r
	return nil
}

func (tx *memTx) EvidenceRevisions(_ context.Context, ws domain.WorkspaceID, id domain.EvidenceID, before domain.Revision,
	limit int,
) ([]application.EvidenceRevision, error) {
	var out []application.EvidenceRevision
	for k := range tx.s.collection.revisions {
		if k.workspace == ws && k.id == id && (before == 0 || k.revision < before) {
			out = append(out, tx.s.collection.revisions[k])
		}
	}
	slices.SortFunc(out, func(a, b application.EvidenceRevision) int { return cmp.Compare(b.Revision, a.Revision) })
	return out[:min(limit, len(out))], nil
}

func (tx *memTx) EvidenceRevision(_ context.Context, ws domain.WorkspaceID, ref domain.EvidenceRef) (application.EvidenceRevision, error) {
	r, found := tx.s.collection.revisions[evidenceRevisionKey{ws, ref.Evidence, ref.Revision}]
	if !found {
		return r, application.ErrNotFound
	}
	return r, nil
}

func (tx *memTx) EvidenceVersionSeen(
	_ context.Context, _ domain.WorkspaceID, c domain.SourceConnectionID, externalID, version string,
) (bool, error) {
	return tx.s.collection.versions[versionKey{c, externalID, version}], nil
}

func (tx *memTx) RecordEvidenceVersion(
	_ context.Context, _ domain.WorkspaceID, c domain.SourceConnectionID, externalID, version string, _ time.Time,
) error {
	if tx.s.collection.versions == nil {
		tx.s.collection.versions = map[versionKey]bool{}
	}
	tx.s.collection.versions[versionKey{c, externalID, version}] = true
	return nil
}

func (tx *memTx) UnlistedEvidence(
	_ context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, generation int64, limit int,
) ([]application.Evidence, error) {
	var out []application.Evidence
	for id := range tx.s.collection.evidence {
		e := tx.s.collection.evidence[id]
		if e.Workspace == ws && e.Connection == c && e.Resource == resource && e.State == application.EvidencePresent &&
			e.Generation != generation {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b application.Evidence) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	return out[:min(len(out), limit)], nil
}

func (tx *memTx) ExpiredEvidence(
	_ context.Context, ws domain.WorkspaceID, before time.Time, limit int,
) ([]application.Evidence, error) {
	pending := map[domain.EvidenceID]bool{}
	for id := range tx.s.collection.proposals {
		if p := tx.s.collection.proposals[id]; p.State() == domain.ProposalPending {
			pending[p.Evidence()] = true
		}
	}
	var out []application.Evidence
	for id := range tx.s.collection.evidence {
		e := tx.s.collection.evidence[id]
		if e.Workspace == ws && e.ContentRemovedAt.IsZero() && e.ChangedAt.Before(before) && !pending[e.ID] {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b application.Evidence) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	return out[:min(len(out), limit)], nil
}

func (tx *memTx) InsertSourceOrigin(_ context.Context, o domain.SourceOrigin) error {
	if _, taken := tx.s.origins[o.ID()]; taken {
		return application.ErrDuplicate
	}
	tx.s.origins[o.ID()] = o
	return nil
}

func (tx *memTx) Proposal(_ context.Context, ws domain.WorkspaceID, id domain.ProposalID) (domain.CaptureProposal, error) {
	p, ok := tx.s.collection.proposals[id]
	if !ok || p.WorkspaceID() != ws {
		return domain.CaptureProposal{}, errx.Classify(errors.New("the proposal does not exist"), application.ErrNotFound)
	}
	return p, nil
}

func (tx *memTx) ProposalByKey(_ context.Context, ws domain.WorkspaceID, key string) (domain.CaptureProposal, bool, error) {
	for id := range tx.s.collection.proposals {
		if p := tx.s.collection.proposals[id]; p.WorkspaceID() == ws && p.Record().DedupeKey == key {
			return p, true, nil
		}
	}
	return domain.CaptureProposal{}, false, nil
}

func (tx *memTx) Proposals(
	_ context.Context, ws domain.WorkspaceID, filter application.ProposalFilter, limit int,
) ([]domain.CaptureProposal, error) {
	var out []domain.CaptureProposal
	for id := range tx.s.collection.proposals {
		p := tx.s.collection.proposals[id]
		r := p.Record()
		if r.WorkspaceID != ws || (!filter.Task.IsZero() && tx.canonical(p.Task()) != filter.Task) ||
			(len(filter.States) > 0 && !slices.Contains(filter.States, r.State)) {
			continue
		}
		if !filter.BeforeAt.IsZero() && newer(r, filter.BeforeAt, filter.BeforeID) >= 0 {
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b domain.CaptureProposal) int {
		return -newer(a.Record(), b.Record().CreatedAt, b.ID())
	})
	return out[:min(len(out), limit)], nil
}

// newer compares the proposal with the position (at, id) in the order of
// the lists: by creation time, then by ID.
func newer(r domain.CaptureProposalRecord, at time.Time, id domain.ProposalID) int {
	return cmp.Or(r.CreatedAt.Compare(at), cmp.Compare(r.ID.String(), id.String()))
}

func (tx *memTx) InsertProposal(ctx context.Context, p domain.CaptureProposal) error {
	if _, taken := tx.s.collection.proposals[p.ID()]; taken {
		return application.ErrDuplicate
	}
	_, taken, err := tx.ProposalByKey(ctx, p.WorkspaceID(), p.Record().DedupeKey)
	if err != nil {
		return err
	}
	if taken {
		return application.ErrDuplicate
	}
	if tx.s.collection.proposals == nil {
		tx.s.collection.proposals = map[domain.ProposalID]domain.CaptureProposal{}
	}
	tx.s.collection.proposals[p.ID()] = p
	return nil
}

func (tx *memTx) UpdateProposal(_ context.Context, p domain.CaptureProposal, expected domain.Revision) error {
	cur, ok := tx.s.collection.proposals[p.ID()]
	if !ok || cur.Revision() != expected {
		return application.ErrRevisionConflict
	}
	tx.s.collection.proposals[p.ID()] = p
	return nil
}

// forgetTask clears the task of the proposal that became it, as the purge
// of the task does in the store.
func (tx *memTx) forgetTask(id domain.TaskID) {
	for pid := range tx.s.collection.proposals {
		r := tx.s.collection.proposals[pid].Record()
		if r.Task != id {
			continue
		}
		r.Task = domain.TaskID{}
		if kept, err := domain.RestoreCaptureProposal(r); err == nil {
			tx.s.collection.proposals[pid] = kept
		}
	}
}

func (tx *memTx) SourceSchedule(
	_ context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string,
) (application.SourceSchedule, bool, error) {
	sc, ok := tx.s.collection.schedules[progressKey{c, resource}]
	if !ok || sc.Workspace != ws {
		return application.SourceSchedule{}, false, nil
	}
	return sc, true, nil
}

func (tx *memTx) SourceSchedules(_ context.Context, ws domain.WorkspaceID) ([]application.SourceSchedule, error) {
	var out []application.SourceSchedule
	for k := range tx.s.collection.schedules {
		if sc := tx.s.collection.schedules[k]; sc.Workspace == ws {
			out = append(out, sc)
		}
	}
	slices.SortFunc(out, func(a, b application.SourceSchedule) int {
		return cmp.Or(cmp.Compare(a.Connection.String(), b.Connection.String()), cmp.Compare(a.Resource, b.Resource))
	})
	return out, nil
}

func (tx *memTx) DueSourceSchedules(
	ctx context.Context, ws domain.WorkspaceID, now time.Time, limit int,
) ([]application.SourceSchedule, error) {
	all, err := tx.SourceSchedules(ctx, ws)
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(all, func(sc application.SourceSchedule) bool {
		return !sc.Enabled || sc.NextAt.IsZero() || sc.NextAt.After(now)
	})
	slices.SortStableFunc(out, func(a, b application.SourceSchedule) int { return a.NextAt.Compare(b.NextAt) })
	return out[:min(limit, len(out))], nil
}

func (tx *memTx) SourceTaskPriority(
	context.Context, domain.WorkspaceID, domain.SourceConnectionID, string, time.Time, time.Duration,
) (application.CadenceReason, error) {
	return tx.s.priority, nil
}

func (tx *memTx) SourceRun(_ context.Context, ws domain.WorkspaceID, id domain.SourceRunID) (application.SourceRun, error) {
	r, ok := tx.s.collection.runs[id]
	if !ok || r.Workspace != ws {
		return application.SourceRun{}, errx.Classify(errors.New("the source run does not exist"), application.ErrNotFound)
	}
	return r, nil
}

func (tx *memTx) SourceRuns(
	_ context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, limit int,
) ([]application.SourceRun, error) {
	out := tx.scopeRuns(ws, c, resource)
	return out[:min(limit, len(out))], nil
}

// scopeRuns returns the runs of a scope, the latest started first.
func (tx *memTx) scopeRuns(ws domain.WorkspaceID, c domain.SourceConnectionID, resource string) []application.SourceRun {
	var out []application.SourceRun
	for id := range tx.s.collection.runs {
		if r := tx.s.collection.runs[id]; r.Workspace == ws && r.Connection == c && r.Resource == resource {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b application.SourceRun) int {
		return cmp.Or(b.StartedAt.Compare(a.StartedAt), cmp.Compare(b.ID.String(), a.ID.String()))
	})
	return out
}

func (tx *memTx) SaveSourceSchedule(ctx context.Context, sc application.SourceSchedule) error {
	if err := sc.Check(); err != nil {
		return err
	}
	conn, err := tx.SourceConnection(ctx, sc.Workspace, sc.Connection)
	if err != nil {
		return err
	}
	if !conn.Selects(sc.Resource) {
		return errors.New("the connection does not select the resource")
	}
	if tx.s.collection.schedules == nil {
		tx.s.collection.schedules = map[progressKey]application.SourceSchedule{}
	}
	tx.s.collection.schedules[progressKey{sc.Connection, sc.Resource}] = sc
	return nil
}

func (tx *memTx) SaveSourceRun(ctx context.Context, r application.SourceRun) error {
	if err := r.Check(); err != nil {
		return err
	}
	if _, ok, err := tx.SourceSchedule(ctx, r.Workspace, r.Connection, r.Resource); err != nil || !ok {
		return errors.Join(err, errors.New("the run's scope has no schedule"))
	}
	if tx.s.collection.runs == nil {
		tx.s.collection.runs = map[domain.SourceRunID]application.SourceRun{}
	}
	tx.s.collection.runs[r.ID] = r
	return nil
}

func (tx *memTx) TrimSourceRuns(_ context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, keep int) error {
	runs := tx.scopeRuns(ws, c, resource)
	for i := range runs {
		if i >= keep && runs[i].State != application.RunStateRunning {
			delete(tx.s.collection.runs, runs[i].ID)
		}
	}
	return nil
}

func (*memTx) ReviewMetrics(context.Context, domain.WorkspaceID, domain.PrincipalID) (application.ReviewMetrics, error) {
	return application.ReviewMetrics{}, errors.New("metrics need the SQLite aggregates")
}

func (tx *memTx) AttentionProposals(
	ctx context.Context, ws domain.WorkspaceID, f application.ProposalFilter, limit int,
) ([]application.ReviewEntry, error) {
	rows, err := tx.Proposals(ctx, ws, f, limit)
	if err != nil {
		return nil, err
	}
	var out []application.ReviewEntry
	for i := range rows {
		out = append(out, application.ReviewEntry{ID: rows[i].ID(), Count: 1})
	}
	return out, nil
}
