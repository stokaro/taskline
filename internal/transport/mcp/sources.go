package mcp

import (
	"context"
	"encoding/json/jsontext"
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Tools for collection schedules and coverage.
const (
	ToolSourcesList        = "sources_list"
	ToolSourcesMetrics     = "sources_metrics"
	ToolSourcesRuns        = "sources_runs"
	ToolSourcesSetSchedule = "sources_set_schedule"
	ToolSourcesRefresh     = "sources_refresh"
)

const (
	memberGather         = "gather_task_id"
	memberProvider       = "provider"
	memberConnection     = "connection_id"
	memberResource       = "resource"
	memberSchedule       = "schedule"
	memberSourceSchedule = "source_schedule"
	memberCapability     = "capability"
	memberEnabled        = "enabled"
	memberJitter         = "jitter_seconds"
)

func sourceTools(methods []string) []tool {
	refresh, handler := sourceRefreshTool(), runSourceRefresh
	if slices.Contains(methods, ipc.MethodSourcesSetSchedule) {
		refresh, handler = sourceRecheckTool(), runSourceRecheck
	}
	return []tool{
		{collectItemsTool(), []string{ipc.MethodCollectItems}, runCollectItems},
		{tasksAssistTool(), []string{ipc.MethodTasksAssist}, runTasksAssist},
		{sourceMetricsTool(), []string{ipc.MethodSourcesMetrics}, runSourceMetrics},
		{sourcesListTool(), []string{ipc.MethodSourcesList}, runSourcesList},
		{sourceRunsTool(), []string{ipc.MethodSourcesRuns}, runSourceRuns},
		{sourceScheduleTool(), []string{ipc.MethodSourcesSetSchedule}, runSourceSchedule},
		{refresh, []string{ipc.MethodSourcesRefresh}, handler},
	}
}

func sourceScopeArgs() schema {
	return schema{
		memberConnection: described(nonEmpty(uuidString()), "The source connection UUID."),
		memberResource:   described(text(500).with("minLength", 1), "The configured resource of the connection."),
	}
}

func scheduleFields() schema {
	return schema{
		memberKind:             enum(ipc.ScheduleKind("").Enum()),
		"every_seconds":        integerArg(1),
		"cron":                 text(200),
		"zone":                 text(100),
		"adaptive_min_seconds": integerArg(60).with("maximum", 604800),
		"adaptive_max_seconds": integerArg(60).with("maximum", 604800),
	}
}

func sourceScheduleSchema() schema {
	props := sourceScopeArgs()
	props[memberRevision] = integer(1)
	props[memberSchedule] = object(scheduleFields(), memberKind)
	props[memberCapability] = enum(ipc.AcquisitionCapability("").Enum())
	props[memberEnabled] = typed("boolean")
	props[memberJitter] = integer(0)
	props["reason"] = enum(ipc.RefreshReason("").Enum())
	props["next_at"] = timestamp()
	props["refresh_pending"] = typed("boolean")
	props["pending_slot"] = str()
	props["attempts"] = integer(0)
	props["failures"] = integer(0)
	props["run_id"] = uuidString()
	props["lease_until"] = timestamp()
	props["last_slot"] = str()
	props["last_attempt_at"] = timestamp()
	props["last_complete_at"] = timestamp()
	props["adaptive_interval_seconds"] = integer(60).with("maximum", 604800)
	props["adaptive_reason"] = enum(ipc.CadenceReason("").Enum())
	props["progress"] = object(schema{
		"interpreted_at": timestamp(), "reconciled_at": timestamp(), "oldest_dirty": timestamp(),
		"pending_interpretation": integer(0), "pending_reconciliation": integer(0), "blocked": integer(0), "deferred": integer(0),
		"interpreted": integer(0), "reconciled": integer(0), "superseded": integer(0),
		"read_through": timestamp(), "attempted_from": timestamp(), "attempted_until": timestamp(),
		"in_flight": typed("boolean"), "pages": integer(0), "omitted": integer(0), "truncated": typed("boolean"),
	}, "attempted_until", "in_flight", "pages")
	props[memberCreatedAt] = timestamp()
	props[memberUpdatedAt] = timestamp()
	return object(props, memberConnection, memberResource, memberRevision, memberSchedule,
		memberCapability, memberEnabled, "reason", memberCreatedAt, memberUpdatedAt)
}

func sourceConnectionSchema() schema {
	return object(schema{
		"id": uuidString(), memberRevision: integer(1), "organization_id": uuidString(),
		memberProvider: str(), "account": str(), "resources": array(str()), "access_profile_id": uuidString(),
		memberCreatedAt: timestamp(),
	}, "id", memberRevision, memberProvider, "account", "resources", "access_profile_id", memberCreatedAt)
}

func sourceMetricFields() schema {
	keys := []string{
		"pending", "accepted", "dismissed", "associations",
		"separations", "changes_seen", "deferred", "suppressed",
		"reminder_occurrences", "review_commands", "acquisition_attempts", "acquisition_charged",
		"analysis_attempts", "analysis_charged", "unmeasured_attempts", "open_reservations",
	}
	props := schema{}
	for _, key := range keys {
		props[key] = integer(0)
	}
	props["last_analysis_at"] = timestamp()
	props["task_edits"] = integer(0)
	props["merges"] = integer(0)
	props["splits"] = integer(0)
	props["snoozes"] = integer(0)
	props["preference_changes"] = integer(0)
	props["material_changes"] = integer(0)
	props["accepted_digests"] = integer(0)
	props["reanalysis_runs"] = integer(0)
	for _, name := range []string{"acquisition_usage", "analysis_usage"} {
		fields := []string{
			"measured", "measured_tokens", "estimated", "estimated_tokens",
			"unavailable", "unavailable_charged", "open", "reserved_tokens",
		}
		counters := schema{}
		for _, field := range fields {
			counters[field] = integer(0)
		}
		props[name] = object(counters, fields...)
	}
	return object(props, keys...)
}

func sourceMetricsTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolSourcesMetrics, Title: "Review and model usage",
		Description:  "Read workspace review and model usage counters without reading tasks or source content. Requires admin.",
		InputSchema:  inputOf("review metrics", schema{}),
		OutputSchema: sourceMetricFields(),
		Annotations:  &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func sourcesListTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolSourcesList, Title: "List source schedules",
		Description: "Lists source scope, schedules, the next eligible refresh and stored collection watermarks.",
		InputSchema: inputOf("source", schema{
			memberGather: described(uuidString(), "Only enabled scopes eligible for this task."),
		}),
		OutputSchema: object(schema{
			"schedules": array(sourceScheduleSchema()), "connections": array(sourceConnectionSchema()),
		}, "schedules"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func sourceRunSchema() schema {
	props := sourceScopeArgs()
	props["id"] = uuidString()
	props["occurrence_revision"] = integer(1)
	props["occurrence_slot"] = str()
	props["trigger"] = enum(ipc.RunTrigger("").Enum())
	props["attempt"] = integer(1)
	props["missed"] = integer(0)
	props["missed_truncated"] = typed("boolean")
	props[memberState] = enum(ipc.RunState("").Enum())
	props["started_at"] = timestamp()
	props["lease_until"] = timestamp()
	props["finished_at"] = timestamp()
	props["coverage"] = enum(ipc.Coverage("").Enum())
	props["pages"] = integer(0)
	props["changes"] = integer(0)
	props["expirations"] = integer(0)
	props["in_flight"] = typed("boolean")
	props["failure"] = str()
	props["retry_at"] = timestamp()
	return object(props, "id", memberConnection, memberResource, "occurrence_revision", "occurrence_slot",
		"trigger", "attempt", memberState, "started_at", "lease_until", "pages", "changes", "expirations")
}

func sourceRunsTool() *mcpsdk.Tool {
	args := sourceScopeArgs()
	args[memberLimit] = integerArg(1).with("maximum", ipc.MaxSourceRuns).with("default", defaultLimit)
	return &mcpsdk.Tool{
		Name: ToolSourcesRuns, Title: "List recent source runs",
		Description:  "Lists the recent runs of a source resource, with their collection coverage and failure reasons.",
		InputSchema:  inputOf("source", args, memberConnection, memberResource),
		OutputSchema: object(schema{"runs": array(sourceRunSchema()).with("maxItems", ipc.MaxSourceRuns)}, "runs"),
		Annotations:  &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func sourceScheduleTool() *mcpsdk.Tool {
	args := sourceScopeArgs()
	args[memberKey] = idempotencyArg()
	args[memberRevisionX] = described(integerArg(0), "The last observed schedule revision, or zero to create it.")
	args[memberSchedule] = described(closed(scheduleFields(), memberKind),
		"An interval with every_seconds and optional adaptive bounds, or a five-field cron expression with an explicit IANA zone.")
	args[memberCapability] = enum(ipc.AcquisitionCapability("").Enum())
	args[memberEnabled] = typed("boolean")
	args[memberJitter] = integerArg(0).with("maximum", 3600)
	return &mcpsdk.Tool{
		Name: ToolSourcesSetSchedule, Title: "Set a source schedule",
		Description: "Sets the collection schedule of a configured source resource. Use the last observed revision. " +
			"This tool requires an admin session.",
		InputSchema: inputOf("source", args, memberConnection, memberResource, memberRevisionX,
			memberSchedule, memberCapability, memberEnabled),
		OutputSchema: mutationOf(schema{memberSourceSchedule: sourceScheduleSchema()}),
		Annotations:  collectionAnnotations(),
	}
}

func sourceRecheckTool() *mcpsdk.Tool {
	args := sourceScopeArgs()
	args[memberKey] = idempotencyArg()
	args["reevaluate"] = enum([]string{ipc.RecheckReview, "rule_changed"})
	return &mcpsdk.Tool{
		Name: ToolSourcesRefresh, Title: "Recheck saved evidence",
		Description:  "Apply current local rules to at most 32 retained records in one enabled scope without calling the source or a model.",
		InputSchema:  inputOf("source", args, memberConnection, memberResource, "reevaluate"),
		OutputSchema: mutationOf(schema{memberSourceSchedule: sourceScheduleSchema()}),
		Annotations:  changeAnnotations(),
	}
}

func sourceRefreshTool() *mcpsdk.Tool {
	args := sourceScopeArgs()
	args[memberGather] = described(uuidString(), "Recheck the saved task against the source policy.")
	args[memberKey] = idempotencyArg()
	return &mcpsdk.Tool{
		Name: ToolSourcesRefresh, Title: "Request a source refresh",
		Description: "Requests a refresh of one configured source resource. Overlapping requests coalesce. " +
			"The returned schedule reports the state of the request.",
		InputSchema:  inputOf("source", args, memberConnection, memberResource),
		OutputSchema: mutationOf(schema{memberSourceSchedule: sourceScheduleSchema()}),
		Annotations:  collectionAnnotations(),
	}
}

func collectionAnnotations() *mcpsdk.ToolAnnotations {
	hints := changeAnnotations()
	hints.OpenWorldHint = new(true)
	return hints
}

type sourceScopeInput struct {
	WorkspaceID  string `json:"workspace_id,omitzero"`
	ConnectionID string `json:"connection_id"`
	Resource     string `json:"resource"`
}

func runSourceMetrics(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in ipc.SourceMetricsParams
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	in.WorkspaceID = b.workspaceOr(in.WorkspaceID)
	var out ipc.SourceMetricsResult
	err := b.call(ctx, ipc.MethodSourcesMetrics, in, &out)
	return out, err
}

func runSourcesList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in ipc.ListSourcesParams
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	in.WorkspaceID = b.workspaceOr(in.WorkspaceID)
	var out ipc.ListSourcesResult
	err := b.call(ctx, ipc.MethodSourcesList, in, &out)
	return out, err
}

func runSourceRuns(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		sourceScopeInput
		Limit *wholeNumber `json:"limit,omitzero"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	limit, err := pageLimit(in.Limit, defaultLimit)
	if err != nil {
		return nil, err
	}
	var out ipc.SourceRunsResult
	err = b.call(ctx, ipc.MethodSourcesRuns, ipc.SourceRunsParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), ConnectionID: uuidArg(in.ConnectionID), Resource: in.Resource, Limit: limit,
	}, &out)
	return out, err
}

func runSourceSchedule(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		sourceScopeInput
		Key              string                    `json:"idempotency_key,omitzero"`
		ExpectedRevision *wholeNumber              `json:"expected_revision"`
		Schedule         ipc.Schedule              `json:"schedule"`
		Capability       ipc.AcquisitionCapability `json:"capability"`
		Jitter           wholeNumber               `json:"jitter_seconds,omitzero"`
		Enabled          bool                      `json:"enabled"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.ExpectedRevision == nil || *in.ExpectedRevision < 0 {
		return nil, invalid(memberRevisionX, "pass the last observed revision, or zero to create the schedule")
	}
	key, err := b.keyOr(in.Key)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodSourcesSetSchedule, key, ipc.SetSourceScheduleParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, ConnectionID: uuidArg(in.ConnectionID),
		Resource: in.Resource, ExpectedRevision: int64(*in.ExpectedRevision), Schedule: in.Schedule,
		Capability: in.Capability, JitterSeconds: int64(in.Jitter), Enabled: in.Enabled,
	})
}

func runSourceRefresh(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		sourceScopeInput
		Task string `json:"gather_task_id,omitzero"`

		Key string `json:"idempotency_key,omitzero"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	key, err := b.keyOr(in.Key)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodSourcesRefresh, key, ipc.RefreshSourceParams{
		GatherTaskID: uuidArg(in.Task),
		WorkspaceID:  b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, ConnectionID: uuidArg(in.ConnectionID), Resource: in.Resource,
	})
}

func runSourceRecheck(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		sourceScopeInput
		Reason string `json:"reevaluate"`
		Key    string `json:"idempotency_key,omitzero"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.Reason != ipc.RecheckReview && in.Reason != "rule_changed" {
		return nil, invalid("reevaluate", "choose review or rule_changed")
	}
	key, err := b.keyOr(in.Key)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodSourcesRefresh, key, ipc.RefreshSourceParams{
		Reevaluate: in.Reason, WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key,
		ConnectionID: uuidArg(in.ConnectionID), Resource: in.Resource,
	})
}
