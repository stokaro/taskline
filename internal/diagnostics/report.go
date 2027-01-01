// Package diagnostics projects the owner's existing operational views.
// Only bounded counters, timestamps, identifiers and enumerated states
// belong here. No names, resource keys, endpoint strings or error text.
package diagnostics

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const maxRows = 128

// Client is the authenticated, private owner socket.
type Client interface {
	Hello() ipc.HelloResult
	Call(ctx context.Context, method string, params, result any) error
}

// Report is the complete, reviewable support payload.
type Report struct {
	Format      int                       `json:"format"`
	AsOf        time.Time                 `json:"as_of"`
	API         ipc.Version               `json:"api"`
	Schema      int                       `json:"schema"`
	Metrics     application.ReviewMetrics `json:"metrics"`
	Sources     []source                  `json:"sources"`
	Credentials []credential              `json:"keys"`
	Agents      []host                    `json:"agents"`
	Omitted     int                       `json:"omitted"`
	History     History                   `json:"history"`
}

type source struct {
	ID           string              `json:"source_id"`
	Scope        int                 `json:"scope"`
	Reason       string              `json:"reason"`
	Adaptive     string              `json:"cadence,omitzero"`
	Next         time.Time           `json:"next_at,omitzero"`
	LastComplete time.Time           `json:"last_complete_at,omitzero"`
	Requested    bool                `json:"refresh_pending"`
	Failures     int                 `json:"failures"`
	Active       string              `json:"active_job_id,omitzero"`
	Lease        time.Time           `json:"lease_until,omitzero"`
	Progress     *ipc.SourceProgress `json:"progress,omitzero"`
	Latest       *scan               `json:"latest,omitzero"`
}

type scan struct {
	Job         string    `json:"job_id"`
	State       string    `json:"state"`
	Trigger     string    `json:"trigger"`
	Coverage    string    `json:"coverage,omitzero"`
	Failure     string    `json:"failure,omitzero"`
	Started     time.Time `json:"started_at"`
	Finished    time.Time `json:"finished_at,omitzero"`
	Retry       time.Time `json:"retry_at,omitzero"`
	Expirations int       `json:"cursor_expirations"`
	Changes     int       `json:"changes"`
	Pages       int       `json:"pages"`
}

type credential struct {
	ID     string               `json:"key_id"`
	Health ipc.CredentialHealth `json:"health"`
	Budget ipc.CredentialBudget `json:"budget"`
}

type host struct {
	ID            string    `json:"agent_id"`
	State         string    `json:"state"`
	Generation    int64     `json:"token_version"`
	Epoch         int64     `json:"connection_epoch"`
	LastConnected time.Time `json:"last_connected,omitzero"`
	LastSeen      time.Time `json:"last_seen,omitzero"`
}

var identifier = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func safeID(id string) string {
	if identifier.MatchString(id) {
		return id
	}
	return ""
}

func label(value string, allowed ...string) string {
	if value == "" || slices.Contains(allowed, value) {
		return value
	}
	return "unknown"
}

func failure(value string) string {
	return label(value, "transient", "rate_limited", "needs_user_action", "access_denied",
		"no_adapter", "source_moved", "refused", "cursor_expired",
		"unavailable", "malformed", "canceled", "credential", "quota", "rate_limit", "uncertain", "lease_expired", "interrupted")
}

func keyStatus(s ipc.CredentialStatus) credential {
	h := s.Health
	h.State = label(h.State, "healthy", "backoff", "probe_in_flight", "needs_attention")
	h.LastFailure = failure(h.LastFailure)
	h.Excluded = label(h.Excluded, "deleted", "disabled", "paused", "needs_attention", "backoff", "probe_in_flight", "unmanaged")
	return credential{ID: safeID(s.ID), Health: h, Budget: s.Budget}
}

func shape(s *ipc.SourceSchedule, i int, runs []ipc.SourceRun) source {
	row := source{
		ID: safeID(s.ConnectionID), Scope: i, Reason: label(string(s.Reason), s.Reason.Enum()...),
		Adaptive: label(string(s.AdaptiveReason), s.AdaptiveReason.Enum()...), Next: s.NextAt, LastComplete: s.LastCompleteAt,
		Requested: s.RefreshPending, Failures: s.Failures, Active: safeID(s.RunID), Lease: s.LeaseUntil, Progress: s.Progress,
	}
	if len(runs) > 0 {
		r := runs[0]
		row.Latest = &scan{
			Job: safeID(r.ID), State: label(string(r.State), r.State.Enum()...), Trigger: label(string(r.Trigger), r.Trigger.Enum()...),
			Coverage: label(string(r.Coverage), r.Coverage.Enum()...), Failure: failure(r.Failure), Started: r.StartedAt,
			Finished: r.FinishedAt, Retry: r.RetryAt, Expirations: r.Expirations, Changes: r.Changes, Pages: r.Pages,
		}
	}
	return row
}

// Collect does not issue a refresh, a credential probe or a budget change.
// The overview is one read. Latest runs and key windows may advance between calls.
func Collect(ctx context.Context, cl Client, now time.Time) (Report, error) {
	hello := cl.Hello()
	if len(hello.Workspaces) != 1 {
		return Report{}, errors.New("expected a single server workspace")
	}
	ws := hello.Workspaces[0].ID
	out := Report{Format: 1, AsOf: now.UTC(), API: hello.API, Schema: hello.Store.SchemaVersion}
	var list ipc.ListSourcesResult
	params := ipc.ListSourcesParams{WorkspaceID: ws, IncludeMetrics: true}
	if err := cl.Call(ctx, ipc.MethodSourcesList, params, &list); err != nil {
		return Report{}, err
	}
	if list.Metrics == nil {
		return Report{}, errors.New("missing review metrics")
	}
	out.Metrics = *list.Metrics
	out.Metrics.LastAnalysisAt = ""
	if at, err := time.Parse(time.RFC3339Nano, list.Metrics.LastAnalysisAt); err == nil {
		out.Metrics.LastAnalysisAt = at.UTC().Format(time.RFC3339Nano)
	}
	for i := range limit(list.Schedules, &out.Omitted) {
		s := &list.Schedules[i]
		q := ipc.SourceRunsParams{WorkspaceID: ws, ConnectionID: s.ConnectionID, Resource: s.Resource, Limit: 1}
		var runs ipc.SourceRunsResult
		if err := cl.Call(ctx, ipc.MethodSourcesRuns, q, &runs); err != nil {
			return Report{}, err
		}
		out.Sources = append(out.Sources, shape(s, i+1, runs.Runs))
	}
	if err := out.identities(ctx, cl, ws); err != nil {
		return Report{}, err
	}
	return out, nil
}

func limit[T any](items []T, omitted *int) []T {
	n := min(len(items), maxRows)
	*omitted += len(items) - n
	return items[:n]
}

func (r *Report) identities(ctx context.Context, cl Client, ws string) error {
	var keys ipc.ListCredentialsResult
	if err := cl.Call(ctx, ipc.MethodCredentialsList, ipc.ListCredentialsParams{WorkspaceID: ws}, &keys); err != nil {
		return err
	}
	for i := range limit(keys.Credentials, &r.Omitted) {
		r.Credentials = append(r.Credentials, keyStatus(keys.Credentials[i]))
	}
	var hosts ipc.AgentResult
	q := ipc.AgentParams{WorkspaceID: ws, Action: "list"}
	if err := cl.Call(ctx, ipc.MethodAgentsManage, q, &hosts); err != nil {
		return err
	}
	for i := range limit(hosts.Agents, &r.Omitted) {
		a := &hosts.Agents[i]
		r.Agents = append(r.Agents, host{
			ID: safeID(a.ID), State: label(a.State, "connected", "disconnected", "awaiting_connection", "disabled", "deleted"),
			Generation: a.Generation, Epoch: a.Epoch, LastConnected: a.LastConnected, LastSeen: a.LastSeen,
		})
	}
	return nil
}
