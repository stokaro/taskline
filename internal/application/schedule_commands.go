package application

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"
	"uuid"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// Command types of the client commands of the source scheduler.
const (
	CommandSetSourceSchedule = "sources.set_schedule"
	CommandRefreshSource     = "sources.refresh"
)

// KindSourceSchedule identifies a collection schedule in results, receipts,
// audit records and the change feed.
const KindSourceSchedule = "source_schedule"

// SourceScheduleID derives a UUID from the connection and resource. The
// change feed requires UUIDs and does not need the original resource name.
// It has the form of a random UUID, version 4, the only one the feed's
// records take.
func SourceScheduleID(id domain.SourceConnectionID, resource string) string {
	digest := sha256.Sum256([]byte("source_schedule/" + id.String() + "/" + resource))
	u := uuid.UUID(digest[:16])
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return u.String()
}

// SourceScheduleEntity is the schedule of a collection scope as a command
// left it, with its state then.
type SourceScheduleEntity struct {
	Schedule SourceSchedule
}

func (e SourceScheduleEntity) encode() ([]byte, error) { return encodeSourceSchedule(e.Schedule) }

func (e SourceScheduleEntity) ref() Affected {
	s := e.Schedule
	return Affected{Kind: KindSourceSchedule, ID: SourceScheduleID(s.Connection, s.Resource), Revision: s.Revision}
}

// sourceScheduleDoc is the stored form of a schedule in a receipt result.
type sourceScheduleDoc struct {
	WorkspaceID     string    `json:"workspace_id"`
	ConnectionID    string    `json:"connection_id"`
	Resource        string    `json:"resource"`
	Revision        int64     `json:"revision"`
	Kind            string    `json:"kind"`
	EverySeconds    int64     `json:"every_seconds,omitzero"`
	Cron            string    `json:"cron,omitzero"`
	Zone            string    `json:"zone,omitzero"`
	Capability      string    `json:"capability"`
	JitterSeconds   int64     `json:"jitter_seconds,omitzero"`
	Enabled         bool      `json:"enabled"`
	LastSlot        string    `json:"last_slot,omitzero"`
	LastAt          time.Time `json:"last_at"`
	PendingRev      int64     `json:"pending_revision,omitzero"`
	PendingSlot     string    `json:"pending_slot,omitzero"`
	Attempts        int       `json:"attempts,omitzero"`
	Failures        int       `json:"failures,omitzero"`
	NextAt          time.Time `json:"next_at,omitzero"`
	Reason          string    `json:"reason"`
	Generation      int64     `json:"generation,omitzero"`
	Run             string    `json:"run_id,omitzero"`
	LeaseUntil      time.Time `json:"lease_until,omitzero"`
	Dirty           bool      `json:"dirty,omitzero"`
	LastAttemptAt   time.Time `json:"last_attempt_at,omitzero"`
	LastCompleteAt  time.Time `json:"last_complete_at,omitzero"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	AdaptiveMin     int64     `json:"adaptive_min_seconds,omitzero"`
	AdaptiveMax     int64     `json:"adaptive_max_seconds,omitzero"`
	AdaptiveEvery   int64     `json:"adaptive_interval_seconds,omitzero"`
	AdaptiveChanged bool      `json:"adaptive_changed,omitzero"`
	AdaptiveReason  string    `json:"adaptive_reason,omitzero"`
}

func encodeSourceSchedule(s SourceSchedule) ([]byte, error) {
	return encodeDoc(sourceScheduleDoc{
		WorkspaceID: s.Workspace.String(), ConnectionID: s.Connection.String(), Resource: s.Resource,
		Revision: int64(s.Revision), Kind: string(s.Schedule.Kind), EverySeconds: int64(s.Schedule.Every / time.Second),
		Cron: s.Schedule.Cron, Zone: s.Schedule.Zone, Capability: string(s.Capability),
		JitterSeconds: int64(s.Jitter / time.Second), Enabled: s.Enabled, LastSlot: s.Last.Local, LastAt: s.Last.At,
		PendingRev: int64(s.Pending.Revision), PendingSlot: s.Pending.Slot, Attempts: s.Attempts, Failures: s.Failures,
		NextAt: s.NextAt, Reason: string(s.Reason), Generation: s.Generation, Run: s.Run.String(), LeaseUntil: s.LeaseUntil,
		Dirty: s.Dirty, LastAttemptAt: s.LastAttemptAt, LastCompleteAt: s.LastCompleteAt, CreatedAt: s.CreatedAt,
		UpdatedAt:   s.UpdatedAt,
		AdaptiveMin: int64(s.Cadence.Minimum / time.Second), AdaptiveMax: int64(s.Cadence.Maximum / time.Second),
		AdaptiveEvery: int64(s.Cadence.Interval / time.Second), AdaptiveChanged: s.Cadence.Changed,
		AdaptiveReason: string(s.Cadence.Reason),
	})
}

// decodeSourceScheduleEntity restores the schedule stored in a receipt
// result. Any failure means the stored result is corrupt.
func decodeSourceScheduleEntity(b []byte) (Entity, error) {
	var doc sourceScheduleDoc
	if err := json.Unmarshal(b, &doc, json.RejectUnknownMembers(true)); err != nil {
		return nil, errCorruptResult(err)
	}
	s := SourceSchedule{
		Resource: doc.Resource, Revision: domain.Revision(doc.Revision),
		Schedule: schedule.Schedule{
			Kind: schedule.Kind(doc.Kind), Every: time.Duration(doc.EverySeconds) * time.Second, Cron: doc.Cron, Zone: doc.Zone,
		},
		Capability: domain.AcquisitionCapability(doc.Capability), Jitter: time.Duration(doc.JitterSeconds) * time.Second,
		Enabled: doc.Enabled, Last: schedule.Slot{Local: doc.LastSlot, At: doc.LastAt},
		Pending:  Occurrence{Revision: domain.Revision(doc.PendingRev), Slot: doc.PendingSlot},
		Attempts: doc.Attempts, Failures: doc.Failures, NextAt: doc.NextAt, Reason: RefreshReason(doc.Reason),
		Generation: doc.Generation, LeaseUntil: doc.LeaseUntil, Dirty: doc.Dirty, LastAttemptAt: doc.LastAttemptAt,
		LastCompleteAt: doc.LastCompleteAt, CreatedAt: doc.CreatedAt, UpdatedAt: doc.UpdatedAt,
		Cadence: AdaptiveCadence{
			AdaptiveBounds: AdaptiveBounds{
				Minimum: time.Duration(doc.AdaptiveMin) * time.Second, Maximum: time.Duration(doc.AdaptiveMax) * time.Second,
			},
			Interval: time.Duration(doc.AdaptiveEvery) * time.Second, Changed: doc.AdaptiveChanged, Reason: CadenceReason(doc.AdaptiveReason),
		},
	}
	var errs []error
	var err error
	s.Workspace, err = domain.ParseWorkspaceID(doc.WorkspaceID)
	errs = append(errs, err)
	s.Connection, err = domain.ParseSourceConnectionID(doc.ConnectionID)
	errs = append(errs, err)
	s.Run, err = optionalID(doc.Run, domain.ParseSourceRunID)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return nil, errCorruptResult(joined)
	}
	if cerr := s.Check(); cerr != nil {
		return nil, errCorruptResult(cerr)
	}
	return SourceScheduleEntity{Schedule: s}, nil
}

// touchSourceSchedule describes what a command did to a schedule that was
// before and is after; before is the zero SourceSchedule for one the
// command created.
func touchSourceSchedule(before, after SourceSchedule) AuditEntry {
	return AuditEntry{
		Kind: KindSourceSchedule, ID: SourceScheduleID(after.Connection, after.Resource), Before: before.Revision,
		After: after.Revision,
	}
}

// ScheduleSource asks a client to set the schedule of a collection scope:
// [SetSourceSchedule] with an idempotency key.
type ScheduleSource struct {
	SetSourceSchedule

	Key domain.IdempotencyKey
}

// ScheduleSource is [Service.SetSourceSchedule] for a client: it needs the
// admin scope, since a schedule decides how often the core reads a source
// and with which acquisition capability, and it stores a receipt, so a
// request repeated with the same idempotency key returns the schedule it
// set once. The result carries the schedule.
func (s *Service) ScheduleSource(ctx context.Context, actor Actor, cmd ScheduleSource) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	plan, err := s.checkSchedule(cmd.SetSourceSchedule)
	if err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandSetSourceSchedule, cmd.Workspace, struct {
		Connection    string `json:"connection_id"`
		Resource      string `json:"resource"`
		Expected      int64  `json:"expected_revision"`
		Kind          string `json:"kind"`
		EverySeconds  int64  `json:"every_seconds,omitzero"`
		Cron          string `json:"cron,omitzero"`
		Zone          string `json:"zone,omitzero"`
		Capability    string `json:"capability"`
		JitterSeconds int64  `json:"jitter_seconds,omitzero"`
		Enabled       bool   `json:"enabled"`
		AdaptiveMin   int64  `json:"adaptive_min_seconds,omitzero"`
		AdaptiveMax   int64  `json:"adaptive_max_seconds,omitzero"`
	}{
		cmd.Connection.String(), cmd.Resource, int64(cmd.ExpectedRevision), string(cmd.Schedule.Kind),
		int64(cmd.Schedule.Every.Seconds()), cmd.Schedule.Cron, cmd.Schedule.Zone, string(cmd.Capability),
		int64(cmd.Jitter.Seconds()), cmd.Enabled,
		int64(cmd.Adaptive.Minimum.Seconds()), int64(cmd.Adaptive.Maximum.Seconds()),
	})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandSetSourceSchedule, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: domain.ScopeAdmin,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			before, after, err := setSchedule(ctx, tx, actor.Principal, plan, cmd.SetSourceSchedule, now)
			if err != nil {
				return applied{}, err
			}
			return applied{entity: SourceScheduleEntity{Schedule: after}, touched: []AuditEntry{touchSourceSchedule(before, after)}}, nil
		},
	})
}

// RefreshSource asks a client to refresh a collection scope outside its
// schedule.
type RefreshSource struct {
	Reevaluate string
	GatherTask domain.TaskID
	Workspace  domain.WorkspaceID
	Key        domain.IdempotencyKey
	Connection domain.SourceConnectionID
	Resource   string
}

// RefreshSource is [Service.RequestSourceRefresh] for a client: it needs
// the write scope, since a refresh reads what the schedule would read,
// only sooner, and changes no setting. A refresh that finds one already
// asked for, which the next run serves, changes nothing and returns
// [OutcomeUnchanged]: overlapping requests coalesce into one run. A
// refresh that applies keeps the schedule's revision, so its change
// record names the schedule as a derived invalidation. The result carries
// the schedule.
func (s *Service) RefreshSource(ctx context.Context, actor Actor, cmd RefreshSource) (MutationResult, error) {
	if err := requireKey(cmd.Workspace, cmd.Key); err != nil {
		return MutationResult{}, err
	}
	if cmd.Connection.IsZero() {
		return MutationResult{}, domain.Invalid("connection_id", domain.ReasonRequired, "the source connection ID is missing")
	}
	scope, err := refreshScope(cmd)
	if err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandRefreshSource, cmd.Workspace, struct {
		Connection string `json:"connection_id"`
		Resource   string `json:"resource"`
		GatherTask string `json:"gather_task_id,omitzero"`
		Reevaluate string `json:"reevaluate,omitzero"`
	}{cmd.Connection.String(), cmd.Resource, cmd.GatherTask.String(), cmd.Reevaluate})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandRefreshSource, workspace: cmd.Workspace, key: cmd.Key, hash: hash, scope: scope,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			held, err := scheduleOf(ctx, tx, actor.Principal, cmd.Workspace, cmd.Connection, cmd.Resource)
			if err != nil {
				return applied{}, err
			}
			if cmd.Reevaluate != "" {
				return s.recheckSource(ctx, tx, held, cmd.Reevaluate, now)
			}
			if refused := checkGatherRefresh(ctx, tx, cmd, &held); refused != nil {
				return applied{}, refused
			}
			next, err := refreshed(held, now)
			if err != nil {
				return applied{}, err
			}
			a := applied{touched: []AuditEntry{touchSourceSchedule(held, held)}}
			if next.Dirty != held.Dirty || !next.NextAt.Equal(held.NextAt) || next.Reason != held.Reason {
				if serr := tx.SaveSourceSchedule(ctx, next); serr != nil {
					return applied{}, serr
				}
				held = next
				a.derived = []Affected{SourceScheduleEntity{Schedule: next}.ref()}
			}
			a.entity = SourceScheduleEntity{Schedule: held}
			return a, nil
		},
	})
}

// SourceOverview is the selected scope and collection position the owner
// can review. The scheduler and checkpoints come from one read snapshot.
type SourceOverview struct {
	Connections []domain.SourceConnection
	Scopes      []SourceScope
}

// SourceScope describes one schedule and its committed collection position.
type SourceScope struct {
	Processing ProcessingProgress
	Schedule   SourceSchedule
	Progress   contract.Progress
}

// ListSourceOverview returns the connections and their scheduled resources,
// with the attempted window and committed watermark of each scope.
func (s *Service) ListSourceOverview(ctx context.Context, actor Actor, ws domain.WorkspaceID) (SourceOverview, error) {
	if ws.IsZero() {
		return SourceOverview{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	var out SourceOverview
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, denied := authorize(ctx, tx, ws, actor, domain.ScopeRead); denied != nil {
			return denied
		}
		scopes, err := tx.SourceSchedules(ctx, ws)
		if err != nil {
			return err
		}
		connections, err := tx.SourceConnections(ctx, ws)
		if err != nil {
			return err
		}
		out = SourceOverview{Connections: connections, Scopes: make([]SourceScope, 0, len(scopes))}
		for i := range scopes {
			scope := &scopes[i]
			progress, progressErr := tx.SourceProgress(ctx, ws, scope.Connection, scope.Resource)
			if progressErr != nil {
				return progressErr
			}
			stage, stageErr := tx.SourceProcessing(ctx, FlowScope{Workspace: ws, Connection: scope.Connection, Resource: scope.Resource})
			if stageErr != nil {
				return stageErr
			}
			out.Scopes = append(out.Scopes, SourceScope{Schedule: *scope, Progress: progress, Processing: stage})
		}
		return nil
	})
	if err != nil {
		return SourceOverview{}, err
	}
	return out, nil
}

// ListSourceRuns asks for the latest runs of a collection scope.
type ListSourceRuns struct {
	Workspace  domain.WorkspaceID
	Connection domain.SourceConnectionID
	Resource   string
	// Limit is from 1 to [KeptSourceRuns]; zero asks for
	// [DefaultPageSize].
	Limit int
}

// ListSourceRuns returns up to the limit of runs of a collection scope,
// the latest first, for a client with the read scope.
func (s *Service) ListSourceRuns(ctx context.Context, actor Actor, q ListSourceRuns) ([]SourceRun, error) {
	limit := q.Limit
	if limit == 0 {
		limit = min(DefaultPageSize, KeptSourceRuns)
	}
	if q.Workspace.IsZero() {
		return nil, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if q.Connection.IsZero() {
		return nil, domain.Invalid("connection_id", domain.ReasonRequired, "the source connection ID is missing")
	}
	if limit < 1 || limit > KeptSourceRuns {
		return nil, errLimit()
	}
	var out []SourceRun
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, denied := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); denied != nil {
			return denied
		}
		if _, err := sourceOf(ctx, tx, actor.Principal, q.Workspace, q.Connection, q.Resource); err != nil {
			return err
		}
		var err error
		out, err = tx.SourceRuns(ctx, q.Workspace, q.Connection, q.Resource, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// errLimit refuses a limit of runs out of bounds.
func errLimit() error {
	return domain.Invalid("limit", domain.ReasonInvalidValue, "the limit must be from 1 to "+strconv.Itoa(KeptSourceRuns))
}

// recheckSource queues bounded local evaluation without changing the
// collection cursor, cadence, source budget or outstanding refresh.
func (s *Service) recheckSource(ctx context.Context, tx Tx, held SourceSchedule, reason string, now time.Time) (applied, error) {
	if !held.Enabled {
		return applied{}, domain.Invalid("reevaluate", domain.ReasonInvalidTransition, "resume this source first")
	}
	scope := FlowScope{Workspace: held.Workspace, Connection: held.Connection, Resource: held.Resource}
	targets, err := tx.RecheckTargets(ctx, scope, RecheckBatch)
	if err != nil {
		return applied{}, err
	}
	entity := SourceScheduleEntity{Schedule: held}
	result := applied{entity: entity, touched: []AuditEntry{touchSourceSchedule(held, held)}}
	for _, target := range targets {
		if queueErr := s.recheckEvidence(ctx, tx, held.Workspace, target, reason, now); queueErr != nil {
			return applied{}, queueErr
		}
	}
	if len(targets) > 0 {
		result.derived = []Affected{entity.ref()}
	}
	return result, nil
}

func (s *Service) recheckEvidence(ctx context.Context, tx Tx, ws domain.WorkspaceID, ref domain.EvidenceRef, reason string, now time.Time,
) error {
	id, err := newID(s.ids, domain.EffectID{}, domain.EffectIDFrom, "an effect")
	if err != nil {
		return err
	}
	payload, err := json.Marshal(struct {
		Evidence string          `json:"evidence_id"`
		Revision domain.Revision `json:"revision"`
		Reason   string          `json:"reason"`
	}{ref.Evidence.String(), ref.Revision, reason})
	if err != nil {
		return err
	}
	_, err = tx.EnqueueEffect(ctx, Effect{
		ID: id, Workspace: ws, Kind: EffectEvidenceChanged,
		DedupeKey: "recheck:" + id.String(), Payload: payload, CreatedAt: now,
	})
	return err
}

func refreshScope(cmd RefreshSource) (domain.Scopes, error) {
	if cmd.Reevaluate == "" {
		return domain.ScopeWrite, nil
	}
	if (cmd.Reevaluate != "review" && cmd.Reevaluate != "rule_changed") || !cmd.GatherTask.IsZero() {
		return 0, domain.Invalid("reevaluate", domain.ReasonInvalidValue, "choose review or rule_changed without a gather task")
	}
	return domain.ScopeAdmin, nil
}
