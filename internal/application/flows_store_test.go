package application_test

import (
	"context"
	"slices"
	"strconv"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

func flowStoreKey(ws domain.WorkspaceID, id string) string { return ws.String() + "/" + id }

func flowVersionKey(ws domain.WorkspaceID, id string, version int64) string {
	return flowStoreKey(ws, id) + "/" + strconv.FormatInt(version, 10)
}

func (tx *memTx) FlowHead(_ context.Context, ws domain.WorkspaceID, id string) (application.FlowHead, error) {
	head, found := tx.s.flowHeads[flowStoreKey(ws, id)]
	if !found {
		return application.FlowHead{}, application.ErrNotFound
	}
	return head, nil
}

func (tx *memTx) FlowVersion(_ context.Context, ws domain.WorkspaceID, id string, version int64) (application.FlowVersion, error) {
	v, found := tx.s.flowVersions[flowVersionKey(ws, id, version)]
	if !found {
		return application.FlowVersion{}, application.ErrNotFound
	}
	return v, nil
}

func (tx *memTx) InsertFlowVersion(_ context.Context, v application.FlowVersion) error {
	key := flowVersionKey(v.Workspace, v.ID, v.Version)
	if _, exists := tx.s.flowVersions[key]; exists {
		return application.ErrDuplicate
	}
	tx.s.flowVersions[key] = v
	return nil
}

func (tx *memTx) SetFlowShadow(_ context.Context, v application.FlowVersion, proof flows.Proof) error {
	key := flowVersionKey(v.Workspace, v.ID, v.Version)
	stored, exists := tx.s.flowVersions[key]
	if !exists {
		return application.ErrNotFound
	}
	stored.Shadow = proof
	tx.s.flowVersions[key] = stored
	return nil
}

func (tx *memTx) WriteFlowHead(_ context.Context, head application.FlowHead, rev domain.Revision) error {
	key := flowStoreKey(head.Workspace, head.ID)
	if tx.s.flowHeads[key].Revision != rev {
		return application.ErrRevisionConflict
	}
	tx.s.flowHeads[key] = head
	return nil
}

type flowBinding struct {
	ID      string
	Version int64
}

func (tx *memTx) ActiveFlowForScope(ctx context.Context, scope application.FlowScope) (application.FlowVersion, bool, error) {
	bound, found := tx.s.flowBindings[scope]
	if !found {
		return application.FlowVersion{}, false, nil
	}
	v, err := tx.FlowVersion(ctx, scope.Workspace, bound.ID, bound.Version)
	return v, err == nil, err
}

func (tx *memTx) BindActiveFlow(_ context.Context, scope application.FlowScope, id string, version int64) error {
	if other, found := tx.s.flowBindings[scope]; found && other.ID != id {
		return domain.Invalid("resource", domain.ReasonDuplicate, "the source scope already has a selected flow")
	}
	for existing, binding := range tx.s.flowBindings {
		if existing.Workspace == scope.Workspace && binding.ID == id {
			delete(tx.s.flowBindings, existing)
		}
	}
	tx.s.flowBindings[scope] = flowBinding{ID: id, Version: version}
	return nil
}

func (tx *memTx) RecordFlowEvaluation(_ context.Context, run application.FlowEvaluation) error {
	tx.s.flowRuns = append(tx.s.flowRuns, run)
	return nil
}

// FlowEvaluations returns the last evaluations first.
func (tx *memTx) FlowEvaluations(
	_ context.Context, ws domain.WorkspaceID, id string, limit int,
) ([]application.FlowEvaluation, error) {
	var out []application.FlowEvaluation
	for i := len(tx.s.flowRuns) - 1; i >= 0 && len(out) < limit; i-- {
		if run := tx.s.flowRuns[i]; run.Scope.Workspace == ws && run.FlowID == id {
			out = append(out, run)
		}
	}
	return out, nil
}

func (tx *memTx) FlowReviewGroup(
	_ context.Context, ws domain.WorkspaceID, evidence domain.EvidenceID, revision domain.Revision,
) (string, error) {
	for i := range slices.Backward(tx.s.flowRuns) {
		run := &tx.s.flowRuns[i]
		if run.Scope.Workspace == ws && run.Evidence == evidence && run.Revision == revision && run.Outcome == application.FlowGrouped {
			return run.Proof.Group, nil
		}
	}
	return "", nil
}
