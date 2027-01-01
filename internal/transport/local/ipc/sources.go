package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// Source scheduler methods use the read scope for listing schedules and
// runs, write for requesting a refresh, and admin for setting a schedule.
// A refresh uses the schedule's queue, leases, and backoff.
const (
	MethodSourcesList        = "sources.list"
	MethodSourcesRuns        = "sources.runs"
	MethodSourcesMetrics     = "sources.metrics"
	MethodSourcesSetSchedule = "sources.set_schedule"
	MethodSourcesRefresh     = "sources.refresh"
)

// SourceMethods returns the methods of the source scheduler in a fixed
// order.
func SourceMethods() []string {
	return []string{
		MethodSourcesList, MethodSourcesRuns, MethodSourcesSetSchedule, MethodSourcesRefresh, MethodSourcesAdd, MethodSourcesSetToken,
		MethodSourcesMetrics, MethodSourcesMCP,
	}
}

// MaxSourceRuns is the most runs of a collection scope the core keeps and
// sources.runs returns.
const MaxSourceRuns = application.KeptSourceRuns

// ScheduleKind says how a schedule names its slots.
type ScheduleKind string

// Enum lists the schedule kinds for the schema.
func (ScheduleKind) Enum() []string {
	return names([]schedule.Kind{schedule.KindInterval, schedule.KindCron})
}

// AcquisitionCapability is how a schedule's runs read their scope.
type AcquisitionCapability string

// Enum lists the capabilities for the schema.
func (AcquisitionCapability) Enum() []string {
	return names([]domain.AcquisitionCapability{
		domain.CapabilityDelta, domain.CapabilityConditionalRead, domain.CapabilitySearch, domain.CapabilityFullScan,
		domain.CapabilityModelAssisted,
	})
}

// RefreshReason says why a schedule is next eligible when it is.
type RefreshReason string

// Enum lists the reasons for the schema.
func (RefreshReason) Enum() []string {
	return names([]application.RefreshReason{
		application.RefreshScheduled, application.RefreshRequested, application.RefreshContinuing,
		application.RefreshBackoff, application.RefreshRunning, application.RefreshPaused, application.RefreshNoSlot,
	})
}

// CadenceReason explains how the adaptive interval was selected.
type CadenceReason string

// Enum lists the adaptive cadence reasons for the schema.
func (CadenceReason) Enum() []string { return names(application.CadenceReasons()) }

// RunTrigger says why a run started.
type RunTrigger string

// Enum lists the triggers for the schema.
func (RunTrigger) Enum() []string {
	return names([]application.RunTrigger{
		application.RunScheduled, application.RunCatchUp, application.RunRequested, application.RunRetry, application.RunContinue,
	})
}

// RunState is the state of a run.
type RunState string

// Enum lists the run states for the schema.
func (RunState) Enum() []string {
	return names([]application.RunState{
		application.RunStateRunning, application.RunStateSucceeded, application.RunStateFailed, application.RunStateFenced,
	})
}

// Coverage is what a finished run shows of its declared scope
// (docs/refresh-and-reconciliation.md §7). A selective search or a
// model-assisted scan is never complete_for_scope.
type Coverage string

// Enum lists the coverages for the schema.
func (Coverage) Enum() []string {
	return names([]application.Coverage{
		application.CoverageComplete, application.CoveragePartial, application.CoverageBlocked, application.CoverageUnknown,
	})
}

// Schedule is when a collection scope is read: every EverySeconds seconds,
// or at the slots of a five-field cron expression in an explicit IANA
// zone. An interval schedule may name a zone for display.
type Schedule struct {
	Kind               ScheduleKind `json:"kind"`
	EverySeconds       int64        `json:"every_seconds,omitzero" jsonschema:"minimum=1"`
	Cron               string       `json:"cron,omitzero" jsonschema:"maxLength=200"`
	Zone               string       `json:"zone,omitzero" jsonschema:"maxLength=100"`
	AdaptiveMinSeconds int64        `json:"adaptive_min_seconds,omitzero" jsonschema:"minimum=60,maximum=604800"`
	AdaptiveMaxSeconds int64        `json:"adaptive_max_seconds,omitzero" jsonschema:"minimum=60,maximum=604800"`
}

// SourceSchedule is the schedule of a collection scope, a selected
// resource of a source connection, with its state.
type SourceSchedule struct {
	ConnectionID string `json:"connection_id" jsonschema:"format=uuid"`
	Resource     string `json:"resource" jsonschema:"minLength=1,maxLength=500"`
	// Revision is the policy revision: every sources.set_schedule raises
	// it; a refresh and the runs do not.
	Revision      int64                 `json:"revision" jsonschema:"minimum=1"`
	Schedule      Schedule              `json:"schedule"`
	Capability    AcquisitionCapability `json:"capability"`
	JitterSeconds int64                 `json:"jitter_seconds,omitzero" jsonschema:"minimum=0,maximum=3600"`
	Enabled       bool                  `json:"enabled"`
	// NextAt is when the schedule is next eligible, with jitter and
	// backoff, absent when it is never due; Reason says why then.
	NextAt time.Time     `json:"next_at,omitzero"`
	Reason RefreshReason `json:"reason"`
	// RefreshPending is true when a refresh was asked for that the next
	// run serves: overlapping requests coalesce into it.
	RefreshPending bool `json:"refresh_pending,omitzero"`
	// PendingSlot names the occurrence that has not completed, which a
	// retry or a continuation takes again, and Attempts counts its runs.
	PendingSlot string `json:"pending_slot,omitzero" jsonschema:"maxLength=100"`
	Attempts    int    `json:"attempts,omitzero" jsonschema:"minimum=0"`
	// Failures counts the failed runs in a row.
	Failures int `json:"failures,omitzero" jsonschema:"minimum=0"`
	// RunID is the active run and LeaseUntil the end of its lease.
	RunID      string    `json:"run_id,omitzero" jsonschema:"format=uuid"`
	LeaseUntil time.Time `json:"lease_until,omitzero"`
	// LastSlot is the last slot of the schedule a run took.
	LastSlot                string          `json:"last_slot,omitzero" jsonschema:"maxLength=100"`
	LastAttemptAt           time.Time       `json:"last_attempt_at,omitzero"`
	LastCompleteAt          time.Time       `json:"last_complete_at,omitzero"`
	CreatedAt               time.Time       `json:"created_at"`
	UpdatedAt               time.Time       `json:"updated_at"`
	Progress                *SourceProgress `json:"progress,omitzero"`
	AdaptiveIntervalSeconds int64           `json:"adaptive_interval_seconds,omitzero" jsonschema:"minimum=60,maximum=604800"`
	AdaptiveReason          CadenceReason   `json:"adaptive_reason,omitzero"`
}

// SourceScheduleOf renders a schedule.
func SourceScheduleOf(s application.SourceSchedule) SourceSchedule {
	return SourceSchedule{
		ConnectionID: s.Connection.String(), Resource: s.Resource, Revision: int64(s.Revision),
		Schedule: Schedule{
			Kind: ScheduleKind(s.Schedule.Kind), EverySeconds: int64(s.Schedule.Every / time.Second), Cron: s.Schedule.Cron,
			Zone: s.Schedule.Zone, AdaptiveMinSeconds: int64(s.Cadence.Minimum / time.Second),
			AdaptiveMaxSeconds: int64(s.Cadence.Maximum / time.Second),
		},
		Capability: AcquisitionCapability(s.Capability), JitterSeconds: int64(s.Jitter / time.Second), Enabled: s.Enabled,
		NextAt: s.NextAt, Reason: RefreshReason(s.Reason), RefreshPending: s.Dirty, PendingSlot: s.Pending.Slot,
		Attempts: s.Attempts, Failures: s.Failures, RunID: s.Run.String(), LeaseUntil: s.LeaseUntil, LastSlot: s.Last.Local,
		LastAttemptAt: s.LastAttemptAt, LastCompleteAt: s.LastCompleteAt, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
		AdaptiveIntervalSeconds: int64(s.Cadence.Interval / time.Second),
		AdaptiveReason:          CadenceReason(s.Cadence.Reason),
	}
}

// SourceProgress exposes collection progress without provider cursors.
// ReadThrough is where a completed scan stopped. That watermark never
// asserts exhaustive coverage. AttemptedFrom/Until may show newer work.
type SourceProgress struct {
	InterpretedAt         time.Time `json:"interpreted_at,omitzero"`
	ReconciledAt          time.Time `json:"reconciled_at,omitzero"`
	OldestDirty           time.Time `json:"oldest_dirty,omitzero"`
	PendingInterpretation int       `json:"pending_interpretation,omitzero" jsonschema:"minimum=0"`
	PendingReconciliation int       `json:"pending_reconciliation,omitzero" jsonschema:"minimum=0"`
	Blocked               int       `json:"blocked,omitzero" jsonschema:"minimum=0"`
	Deferred              int       `json:"deferred,omitzero" jsonschema:"minimum=0"`
	Interpreted           int       `json:"interpreted,omitzero" jsonschema:"minimum=0"`
	Reconciled            int       `json:"reconciled,omitzero" jsonschema:"minimum=0"`
	Superseded            int       `json:"superseded,omitzero" jsonschema:"minimum=0"`
	ReadThrough           time.Time `json:"read_through,omitzero"`
	AttemptedFrom         time.Time `json:"attempted_from,omitzero"`
	AttemptedUntil        time.Time `json:"attempted_until"`
	InFlight              bool      `json:"in_flight"`
	Pages                 int       `json:"pages" jsonschema:"minimum=0"`
	Omitted               int       `json:"omitted,omitzero" jsonschema:"minimum=0"`
	Truncated             bool      `json:"truncated,omitzero"`
}

// SourceScopeOf renders a schedule together with its stored checkpoint.
func SourceScopeOf(s application.SourceScope) SourceSchedule {
	view := SourceScheduleOf(s.Schedule)
	p := &s.Progress
	if p.Generation > 0 {
		q := s.Processing
		view.Progress = &SourceProgress{
			InterpretedAt: q.InterpretedAt, ReconciledAt: q.ReconciledAt, OldestDirty: q.OldestDirty,
			PendingInterpretation: q.PendingInterpretation, PendingReconciliation: q.PendingReconciliation, Blocked: q.Blocked,
			Deferred: q.Deferred, Interpreted: q.Interpreted, Reconciled: q.Reconciled, Superseded: q.Superseded,
			ReadThrough: p.Through, AttemptedFrom: p.Since, AttemptedUntil: p.Until,
			InFlight: p.Scanning, Pages: p.Pages, Omitted: p.Summary.Holes, Truncated: p.Summary.Truncated,
		}
	}
	return view
}

// SourceRun is one attempt of a scan of a collection scope.
type SourceRun struct {
	ID           string `json:"id" jsonschema:"format=uuid"`
	ConnectionID string `json:"connection_id" jsonschema:"format=uuid"`
	Resource     string `json:"resource" jsonschema:"minLength=1,maxLength=500"`
	// OccurrenceRevision and OccurrenceSlot are the durable identity of
	// the logical scan: the schedule revision and the intended slot, or
	// "requested:" and the instant of a refresh, with an initial generation
	// on new requests. Retries and continuations keep them.
	OccurrenceRevision int64      `json:"occurrence_revision" jsonschema:"minimum=1"`
	OccurrenceSlot     string     `json:"occurrence_slot" jsonschema:"minLength=1,maxLength=100"`
	Trigger            RunTrigger `json:"trigger"`
	Attempt            int        `json:"attempt" jsonschema:"minimum=1"`
	// Missed counts the earlier due slots a catch-up stands for, and
	// MissedTruncated reports more than were counted.
	Missed          int       `json:"missed,omitzero" jsonschema:"minimum=0"`
	MissedTruncated bool      `json:"missed_truncated,omitzero"`
	State           RunState  `json:"state"`
	StartedAt       time.Time `json:"started_at"`
	LeaseUntil      time.Time `json:"lease_until"`
	// The rest is set when the run finished or was fenced.
	FinishedAt  time.Time `json:"finished_at,omitzero"`
	Coverage    Coverage  `json:"coverage,omitzero"`
	Pages       int       `json:"pages" jsonschema:"minimum=0"`
	Changes     int       `json:"changes" jsonschema:"minimum=0"`
	Expirations int       `json:"expirations,omitzero" jsonschema:"minimum=0"`
	// InFlight reports a scan the run left for the next one to continue.
	InFlight bool `json:"in_flight,omitzero"`
	// Failure is the code of a failed run, and RetryAt when its
	// occurrence is tried again.
	Failure string    `json:"failure,omitzero" jsonschema:"maxLength=64"`
	RetryAt time.Time `json:"retry_at,omitzero"`
}

// SourceRunOf renders a run.
func SourceRunOf(r application.SourceRun) SourceRun {
	return SourceRun{
		ID: r.ID.String(), ConnectionID: r.Connection.String(), Resource: r.Resource,
		OccurrenceRevision: int64(r.Occurrence.Revision), OccurrenceSlot: r.Occurrence.Slot, Trigger: RunTrigger(r.Trigger),
		Attempt: r.Attempt, Missed: r.Missed, MissedTruncated: r.MissedTruncated, State: RunState(r.State),
		StartedAt: r.StartedAt, LeaseUntil: r.LeaseUntil, FinishedAt: r.FinishedAt, Coverage: Coverage(r.Coverage),
		Pages: r.Pages, Changes: r.Changes, Expirations: r.Expirations, InFlight: r.InFlight, Failure: r.Failure,
		RetryAt: r.RetryAt,
	}
}

// SourceMetricsParams requests counters only. Admin clients have no
// read scope for schedules or task details.
type SourceMetricsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
}

// SourceMetricsResult contains the aggregate counts visible to admins.
type SourceMetricsResult = application.ReviewMetrics

// ListSourcesParams asks for the schedules of a workspace.
type ListSourcesParams struct {
	IncludeMetrics bool   `json:"include_metrics,omitzero"`
	GatherTaskID   string `json:"gather_task_id,omitzero" jsonschema:"format=uuid"`
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
}

// ListSourcesResult lists the schedules of the workspace by connection and
// resource, at most one per selected resource of each source connection.
type ListSourcesResult struct {
	Metrics     *application.ReviewMetrics `json:"metrics,omitzero"`
	Schedules   []SourceSchedule           `json:"schedules"`
	Connections []SourceConnection         `json:"connections,omitzero"`
}

// SourceRunsParams asks for the latest runs of a collection scope. Limit
// is from 1 to 50; absent means 50.
type SourceRunsParams struct {
	WorkspaceID  string `json:"workspace_id" jsonschema:"format=uuid"`
	ConnectionID string `json:"connection_id" jsonschema:"format=uuid"`
	Resource     string `json:"resource" jsonschema:"minLength=1,maxLength=500"`
	Limit        int    `json:"limit,omitzero" jsonschema:"minimum=1,maximum=50"`
}

// SourceRunsResult lists runs of a scope, the latest first.
type SourceRunsResult struct {
	Runs []SourceRun `json:"runs" jsonschema:"maxItems=50"`
}

// SetSourceScheduleParams creates or replaces the schedule of a
// collection scope. ExpectedRevision is the revision the caller saw, or 0
// for a scope that has no schedule yet.
type SetSourceScheduleParams struct {
	WorkspaceID      string                `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string                `json:"idempotency_key" jsonschema:"format=uuid"`
	ConnectionID     string                `json:"connection_id" jsonschema:"format=uuid"`
	Resource         string                `json:"resource" jsonschema:"minLength=1,maxLength=500"`
	ExpectedRevision int64                 `json:"expected_revision" jsonschema:"minimum=0"`
	Schedule         Schedule              `json:"schedule"`
	Capability       AcquisitionCapability `json:"capability"`
	JitterSeconds    int64                 `json:"jitter_seconds,omitzero" jsonschema:"minimum=0,maximum=3600"`
	Enabled          bool                  `json:"enabled"`
}

// RecheckReview requests a bounded local review of retained evidence.
const RecheckReview = "review"

// RefreshSourceParams asks for a refresh of a collection scope outside its
// schedule.
type RefreshSourceParams struct {
	Reevaluate     string `json:"reevaluate,omitzero"`
	GatherTaskID   string `json:"gather_task_id,omitzero" jsonschema:"format=uuid"`
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ConnectionID   string `json:"connection_id" jsonschema:"format=uuid"`
	Resource       string `json:"resource" jsonschema:"minLength=1,maxLength=500"`
}
