package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/flows"
)

// Flow version administration is available to the local owner.
const (
	MethodFlowsDefine   = "flows.define"
	MethodFlowsShadow   = "flows.shadow"
	MethodFlowsActivate = "flows.activate"
	MethodFlowsGet      = "flows.get"
	MethodFlowsRuns     = "flows.runs"
	MethodFlowsSuggest  = "flows.suggest"
)

// FlowSuggestion is a checked draft definition or a typed failure. The
// owner can edit the suggested definition before storing a draft.
type FlowSuggestion struct {
	Definition     string        `json:"definition,omitzero" jsonschema:"maxLength=1048576"`
	Failure        AnalysisState `json:"failure,omitzero"`
	RunID          string        `json:"run_id,omitzero" jsonschema:"format=uuid"`
	Attempts       int           `json:"attempts"`
	ChargedTokens  int64         `json:"charged_tokens"`
	DeferredReason string        `json:"deferred_reason,omitzero"`
	NextRetryAt    time.Time     `json:"next_retry_at,omitzero"`
}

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

// FlowRunsParams asks for recent decisions of a flow, newest first.
type FlowRunsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	FlowID      string `json:"flow_id" jsonschema:"minLength=1,maxLength=64"`
	Limit       int    `json:"limit,omitzero" jsonschema:"minimum=1,maximum=50"`
}

// FlowOutcome is the recorded outcome of evaluating a flow.
type FlowOutcome string

// Enum lists the evaluation outcomes for the schema.
func (FlowOutcome) Enum() []string { return names(application.FlowOutcomes()) }

// FlowRun reports the effect and evidence revision without storing source text.
type FlowRun struct {
	ConnectionID string      `json:"connection_id" jsonschema:"format=uuid"`
	Resource     string      `json:"resource" jsonschema:"maxLength=500"`
	Version      int64       `json:"version" jsonschema:"minimum=1"`
	EvidenceID   string      `json:"evidence_id" jsonschema:"format=uuid"`
	Revision     int64       `json:"revision" jsonschema:"minimum=1"`
	Proof        flows.Proof `json:"proof"`
	Outcome      FlowOutcome `json:"outcome"`
	ObservedAt   time.Time   `json:"observed_at"`
}

// FlowRunsResult is a bounded list of recent evaluations.
type FlowRunsResult struct {
	Runs []FlowRun `json:"runs" jsonschema:"maxItems=50"`
}

// FlowRunsOf renders the flow's recent evaluations on the wire.
func FlowRunsOf(in []application.FlowEvaluation) FlowRunsResult {
	out := FlowRunsResult{Runs: make([]FlowRun, len(in))}
	for i := range in {
		r := &in[i]
		out.Runs[i] = FlowRun{
			ConnectionID: r.Scope.Connection.String(), Resource: r.Scope.Resource, Version: r.Version,
			EvidenceID: r.Evidence.String(), Revision: int64(r.Revision), Proof: r.Proof,
			Outcome: FlowOutcome(r.Outcome), ObservedAt: r.ObservedAt,
		}
	}
	return out
}
