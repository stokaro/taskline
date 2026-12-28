package ipc

import "time"

// MethodAnalyzeNotes explicitly selects notes for bounded extractive analysis.
const MethodAnalyzeNotes = "analysis.excerpt"

// AnalysisParams selects existing notes and an endpoint registered for a key.
type AnalysisParams struct {
	WorkspaceID string   `json:"workspace_id" jsonschema:"format=uuid"`
	TaskIDs     []string `json:"task_ids" jsonschema:"maxItems=12,uniqueItems=true"`
	Model       string   `json:"model" jsonschema:"minLength=1,maxLength=200"`
	Endpoint    string   `json:"endpoint" jsonschema:"format=uri"`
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
	State          AnalysisState `json:"state"`
	TaskID         string        `json:"task_id,omitzero" jsonschema:"format=uuid"`
	Excerpt        string        `json:"excerpt,omitzero" jsonschema:"maxLength=320"`
	Confidence     string        `json:"confidence,omitzero"`
	RunID          string        `json:"run_id,omitzero" jsonschema:"format=uuid"`
	Attempts       int           `json:"attempts"`
	ChargedTokens  int64         `json:"charged_tokens"`
	DeferredReason string        `json:"deferred_reason,omitzero"`
	NextRetryAt    time.Time     `json:"next_retry_at,omitzero"`
}
