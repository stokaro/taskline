package application_test

import (
	"context"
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
