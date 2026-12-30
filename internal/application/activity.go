package application

import (
	"context"

	"github.com/stokaro/taskline/internal/domain"
)

// AttemptBreakdown groups retained attempts for one inference purpose.
// Only settled attempts contribute charges. Open attempts still hold tokens.
type AttemptBreakdown struct {
	Measured           int64 `json:"measured" jsonschema:"minimum=0"`
	MeasuredTokens     int64 `json:"measured_tokens" jsonschema:"minimum=0"`
	Estimated          int64 `json:"estimated" jsonschema:"minimum=0"`
	EstimatedTokens    int64 `json:"estimated_tokens" jsonschema:"minimum=0"`
	Unavailable        int64 `json:"unavailable" jsonschema:"minimum=0"`
	UnavailableCharged int64 `json:"unavailable_charged" jsonschema:"minimum=0"`
	Open               int64 `json:"open" jsonschema:"minimum=0"`
	ReservedTokens     int64 `json:"reserved_tokens" jsonschema:"minimum=0"`
}

// ReviewMetrics counts retained records. Charged tokens are debits against
// the pool, including conservative estimates when usage was unavailable.
type ReviewMetrics struct {
	LastAnalysisAt      string           `json:"last_analysis_at,omitzero" jsonschema:"format=date-time"`
	TaskEdits           int64            `json:"task_edits,omitzero" jsonschema:"minimum=0"`
	Merges              int64            `json:"merges,omitzero" jsonschema:"minimum=0"`
	Splits              int64            `json:"splits,omitzero" jsonschema:"minimum=0"`
	Snoozes             int64            `json:"snoozes,omitzero" jsonschema:"minimum=0"`
	PreferenceChanges   int64            `json:"preference_changes,omitzero" jsonschema:"minimum=0"`
	MaterialChanges     int64            `json:"material_changes,omitzero" jsonschema:"minimum=0"`
	AcceptedDigests     int64            `json:"accepted_digests,omitzero" jsonschema:"minimum=0"`
	ReanalysisRuns      int64            `json:"reanalysis_runs,omitzero" jsonschema:"minimum=0"`
	Pending             int64            `json:"pending" jsonschema:"minimum=0"`
	Accepted            int64            `json:"accepted" jsonschema:"minimum=0"`
	Dismissed           int64            `json:"dismissed" jsonschema:"minimum=0"`
	Associations        int64            `json:"associations" jsonschema:"minimum=0"`
	Separations         int64            `json:"separations" jsonschema:"minimum=0"`
	ChangesSeen         int64            `json:"changes_seen" jsonschema:"minimum=0"`
	Deferred            int64            `json:"deferred" jsonschema:"minimum=0"`
	Suppressed          int64            `json:"suppressed" jsonschema:"minimum=0"`
	ReminderOccurrences int64            `json:"reminder_occurrences" jsonschema:"minimum=0"`
	ReviewCommands      int64            `json:"review_commands" jsonschema:"minimum=0"`
	AcquisitionAttempts int64            `json:"acquisition_attempts" jsonschema:"minimum=0"`
	AcquisitionCharged  int64            `json:"acquisition_charged" jsonschema:"minimum=0"`
	AnalysisAttempts    int64            `json:"analysis_attempts" jsonschema:"minimum=0"`
	AnalysisCharged     int64            `json:"analysis_charged" jsonschema:"minimum=0"`
	UnmeasuredAttempts  int64            `json:"unmeasured_attempts" jsonschema:"minimum=0"`
	OpenReservations    int64            `json:"open_reservations" jsonschema:"minimum=0"`
	AcquisitionUsage    AttemptBreakdown `json:"acquisition_usage,omitzero"`
	AnalysisUsage       AttemptBreakdown `json:"analysis_usage,omitzero"`
}

// SourceMetrics reads aggregate review and processing costs in one snapshot.
// It exposes no source text, model output, key identity or contact details.
func (s *Service) SourceMetrics(ctx context.Context, actor Actor, ws domain.WorkspaceID) (ReviewMetrics, error) {
	var out ReviewMetrics
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, ws, actor, domain.ScopeAdmin); err != nil {
			return err
		}
		var err error
		out, err = tx.ReviewMetrics(ctx, ws, actor.Principal)
		return err
	})
	if err != nil {
		return ReviewMetrics{}, err
	}
	return out, nil
}
