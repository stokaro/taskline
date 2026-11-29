package application_test

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/stokaro/taskline/internal/domain"
)

// The provenance of memTx follows the port as the SQLite store does:
// edges in the order they were written, overrides by field, and the
// evidence origins of a task each once, by ID.

type overrideKey struct {
	task  domain.TaskID
	field string
}

func (tx *memTx) ProvenanceEdges(_ context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.ProvenanceEdge, error) {
	var out []domain.ProvenanceEdge
	for i := range tx.s.edges {
		if r := tx.s.edges[i].Record(); r.WorkspaceID == ws && r.TaskID == task {
			out = append(out, tx.s.edges[i])
		}
	}
	slices.SortStableFunc(out, func(a, b domain.ProvenanceEdge) int {
		return cmp.Compare(a.Record().OutputRevision, b.Record().OutputRevision)
	})
	return out, nil
}

func (tx *memTx) FieldOverrides(_ context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.FieldOverride, error) {
	var out []domain.FieldOverride
	for k := range tx.s.overrides {
		if o := tx.s.overrides[k]; k.task == task && o.Record().WorkspaceID == ws {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b domain.FieldOverride) int { return cmp.Compare(a.Field(), b.Field()) })
	return out, nil
}

func (tx *memTx) EvidenceOrigins(_ context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.SourceOrigin, error) {
	var out []domain.SourceOrigin
	for i := range tx.s.edges {
		r := tx.s.edges[i].Record()
		if r.WorkspaceID != ws || r.TaskID != task || r.SourceOrigin.IsZero() {
			continue
		}
		o, ok := tx.s.origins[r.SourceOrigin]
		if !ok {
			return nil, errors.New("the edge " + r.ID.String() + " names a source origin the store lacks")
		}
		if !slices.ContainsFunc(out, func(x domain.SourceOrigin) bool { return x.ID() == o.ID() }) {
			out = append(out, o)
		}
	}
	for id := range tx.s.links {
		r := tx.s.links[id].Record()
		if r.WorkspaceID != ws || r.TaskID != task || r.SourceOrigin.IsZero() {
			continue
		}
		if o := tx.s.origins[r.SourceOrigin]; !slices.ContainsFunc(out, func(x domain.SourceOrigin) bool { return x.ID() == o.ID() }) {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b domain.SourceOrigin) int { return cmp.Compare(a.ID().String(), b.ID().String()) })
	return out, nil
}

func (tx *memTx) InsertProvenanceEdge(_ context.Context, e domain.ProvenanceEdge) error {
	r := e.Record()
	if t, ok := tx.s.tasks[r.TaskID]; !ok || t.WorkspaceID() != r.WorkspaceID {
		return errors.New("the edge names a task the workspace lacks")
	}
	tx.s.edges = append(tx.s.edges, e)
	return nil
}

func (tx *memTx) SaveFieldOverride(_ context.Context, o domain.FieldOverride) error {
	r := o.Record()
	if t, ok := tx.s.tasks[r.TaskID]; !ok || t.WorkspaceID() != r.WorkspaceID {
		return errors.New("the override names a task the workspace lacks")
	}
	tx.s.overrides[overrideKey{r.TaskID, r.Field}] = o
	return nil
}

func (tx *memTx) DeleteFieldOverride(_ context.Context, ws domain.WorkspaceID, task domain.TaskID, field string) error {
	if o, ok := tx.s.overrides[overrideKey{task, field}]; ok && o.Record().WorkspaceID == ws {
		delete(tx.s.overrides, overrideKey{task, field})
	}
	return nil
}

// addEvidence stores a source origin and a copied edge of the task that
// names it, as acquisition will.
func (m *memStore) addEvidence(o domain.SourceOrigin, e domain.ProvenanceEdge) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.origins[o.ID()] = o
	m.state.edges = append(m.state.edges, e)
}

// provenance returns the edges and the overrides the store holds.
func (m *memStore) provenance() ([]domain.ProvenanceEdge, map[overrideKey]domain.FieldOverride) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.state.edges), maps.Clone(m.state.overrides)
}
