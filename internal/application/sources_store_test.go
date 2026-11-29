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
	progress  map[progressKey]contract.Progress
	evidence  map[domain.EvidenceID]application.Evidence
	versions  map[versionKey]bool
	proposals map[domain.ProposalID]domain.CaptureProposal
}

type progressKey struct {
	conn     domain.SourceConnectionID
	resource string
}

type versionKey struct {
	conn                domain.SourceConnectionID
	externalID, version string
}

func (c memCollection) clone() memCollection {
	return memCollection{
		progress: maps.Clone(c.progress), evidence: maps.Clone(c.evidence), versions: maps.Clone(c.versions),
		proposals: maps.Clone(c.proposals),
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
	for id := range c.proposals {
		out = append(out, fmt.Sprintf("proposal %+v", c.proposals[id].Record()))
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
		if r.WorkspaceID != ws || (len(filter.States) > 0 && !slices.Contains(filter.States, r.State)) {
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
