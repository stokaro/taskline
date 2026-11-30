package ipc

import (
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/flows"
)

// Flow version administration is available to the local owner.
const (
	MethodFlowsDefine   = "flows.define"
	MethodFlowsShadow   = "flows.shadow"
	MethodFlowsActivate = "flows.activate"
	MethodFlowsGet      = "flows.get"
)

// FlowChangeParams names an exact version at the displayed flow revision.
type FlowChangeParams struct {
	WorkspaceID      string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string `json:"idempotency_key" jsonschema:"format=uuid"`
	FlowID           string `json:"flow_id" jsonschema:"minLength=1,maxLength=64"`
	Version          int64  `json:"version" jsonschema:"minimum=1"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"minimum=0"`
}

// DefineFlowParams supplies a definition and the event to replay against it.
type DefineFlowParams struct {
	Change     FlowChangeParams `json:"change"`
	Definition string           `json:"definition" jsonschema:"maxLength=1048576"`
	Fixture    flows.Event      `json:"fixture"`
}

// ShadowFlowParams names the collected evidence to replay in shadow mode.
type ShadowFlowParams struct {
	Change     FlowChangeParams `json:"change"`
	EvidenceID string           `json:"evidence_id" jsonschema:"format=uuid"`
}

// GetFlowParams reads a flow selection and one version's proof.
type GetFlowParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	FlowID      string `json:"flow_id" jsonschema:"minLength=1,maxLength=64"`
	Version     int64  `json:"version,omitzero" jsonschema:"minimum=1"`
}

// FlowSelection reports the selected version and the requested replay proof.
type FlowSelection struct {
	FlowID   string       `json:"flow_id" jsonschema:"minLength=1,maxLength=64"`
	RecordID string       `json:"record_id" jsonschema:"format=uuid"`
	Revision int64        `json:"revision" jsonschema:"minimum=1"`
	Latest   int64        `json:"latest_version" jsonschema:"minimum=1"`
	Active   int64        `json:"active_version" jsonschema:"minimum=0"`
	Previous int64        `json:"previous_version" jsonschema:"minimum=0"`
	Proof    *flows.Proof `json:"proof,omitzero"`
}

// FlowSelectionOf renders the canonical selection on the wire.
func FlowSelectionOf(e application.FlowEntity) FlowSelection {
	return FlowSelection{
		FlowID: e.FlowID, RecordID: e.RecordID, Revision: int64(e.Revision),
		Latest: e.Latest, Active: e.Active, Previous: e.Previous, Proof: e.Proof,
	}
}
