package ipc

import "time"

// MethodAnalyzeNotes explicitly selects notes for bounded extractive analysis.
const MethodAnalyzeNotes = "analysis.excerpt"

// ReanalysisReason identifies an explicit owner request to bypass a cached decision.
type ReanalysisReason string

// Enum lists the supported explicit reasons.
func (ReanalysisReason) Enum() []string { return []string{"review", "model_changed"} }

// AnalysisParams selects existing notes and an endpoint registered for a key.
type AnalysisParams struct {
	MCP              string           `json:"mcp_connection_id,omitzero" jsonschema:"format=uuid"`
	Reanalysis       ReanalysisReason `json:"reanalysis,omitzero"`
	ContextRevision  int64            `json:"context_revision,omitzero" jsonschema:"minimum=1"`
	ProposalID       string           `json:"proposal_id,omitzero" jsonschema:"format=uuid"`
	ProposalRevision int64            `json:"proposal_revision,omitzero" jsonschema:"minimum=1"`
	EvidenceRevision int64            `json:"evidence_revision,omitzero" jsonschema:"minimum=1"`
	WorkspaceID      string           `json:"workspace_id" jsonschema:"format=uuid"`
	TaskIDs          []string         `json:"task_ids" jsonschema:"maxItems=12,uniqueItems=true"`
	Model            string           `json:"model" jsonschema:"minLength=1,maxLength=200"`
	Endpoint         string           `json:"endpoint" jsonschema:"format=uri"`
}

// AnalysisState describes the result of one request, without vendor data.
type AnalysisState string

// Analysis outcomes returned to the local caller.
const (
	AnalysisExcerpt     AnalysisState = "excerpt"
	AnalysisNoAction    AnalysisState = "no_action"
	AnalysisUnavailable AnalysisState = "unavailable"
	AnalysisIncomplete  AnalysisState = "incomplete"
	AnalysisStale       AnalysisState = "stale"
)

// Enum returns the analysis states in the protocol schema.
func (AnalysisState) Enum() []string {
	return names([]AnalysisState{AnalysisExcerpt, AnalysisNoAction, AnalysisUnavailable, AnalysisIncomplete, AnalysisStale})
}

// AnalysisResult carries a verified excerpt or an explicit reason no
// excerpt is available. Usage is the conservative total across attempts.
type AnalysisResult struct {
	MCP                string        `json:"mcp_connection_id,omitzero" jsonschema:"format=uuid"`
	CallID             string        `json:"call_id,omitzero"`
	SourceOrganization string        `json:"source_organization_id,omitzero" jsonschema:"format=uuid"`
	ProposalID         string        `json:"proposal_id,omitzero" jsonschema:"format=uuid"`
	EvidenceID         string        `json:"evidence_id,omitzero" jsonschema:"format=uuid"`
	EvidenceRevision   int64         `json:"evidence_revision,omitzero" jsonschema:"minimum=1"`
	State              AnalysisState `json:"state"`
	TaskID             string        `json:"task_id,omitzero" jsonschema:"format=uuid"`
	Excerpt            string        `json:"excerpt,omitzero" jsonschema:"maxLength=320"`
	Confidence         string        `json:"confidence,omitzero"`
	RunID              string        `json:"run_id,omitzero" jsonschema:"format=uuid"`
	Attempts           int           `json:"attempts"`
	ChargedTokens      int64         `json:"charged_tokens"`
	DeferredReason     string        `json:"deferred_reason,omitzero"`
	NextRetryAt        time.Time     `json:"next_retry_at,omitzero"`
}
