package mcp

import (
	"context"
	"encoding/json/jsontext"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Tool names for task review conditions.
const (
	ToolReviewsList    = "reviews_list"
	ToolReviewsSet     = "reviews_set"
	ToolReviewsResolve = "reviews_resolve"
)

func reviewTools() []tool {
	return []tool{
		{reviewsListTool(), []string{ipc.MethodReviewsList}, runReviewsList},
		{reviewsSetTool(), []string{ipc.MethodReviewsSet}, runReviewsSet},
		{reviewsResolveTool(), []string{ipc.MethodReviewsResolve}, runReviewsResolve},
	}
}

func reviewPredicateSchema() schema {
	return closed(schema{
		memberKind: enum(ipc.ReviewPredicateKind("").Enum()), memberConnection: uuidString(), memberResource: text(500),
		"thread": text(500), "external_id": text(500), "expected_actor": text(320),
	}, memberKind, memberConnection, memberResource)
}

const memberReviewStartedAt = "started_at"

func reviewConditionSchema() schema {
	ref := object(schema{memberEvidence: uuidString(), memberRevision: integer(1)}, memberEvidence, memberRevision)
	return object(schema{
		"id": uuidString(), memberTask: uuidString(), memberRevision: integer(1), memberState: enum(ipc.ReviewState("").Enum()),
		memberReviewAt: timestamp(), memberZone: text(128), memberReviewStartedAt: timestamp(), memberUpdatedAt: timestamp(),
		"predicate": reviewPredicateSchema(), "reminder_id": uuidString(), "resolved_by": uuidString(), memberEvidenceObject: ref,
	}, "id", memberTask, memberRevision, memberState, memberReviewAt, memberZone, memberReviewStartedAt, memberUpdatedAt)
}

func reviewsListTool() *mcpsdk.Tool {
	row := object(schema{
		"condition": reviewConditionSchema(), "current_state": enum(ipc.ReviewState("").Enum()), "alert_enabled": typed("boolean"),
		"source_check": object(schema{
			memberStatus: enum(ipc.ReviewSourceStatus("").Enum()), memberReviewStartedAt: timestamp(), "ended_at": timestamp(),
		}, memberStatus),
	}, "condition", "current_state", "alert_enabled")
	return &mcpsdk.Tool{
		Name: ToolReviewsList, Title: "List follow-up reviews",
		Description: "Shows the caller's review times, separate from task deadlines, and whether each review is due or its alert enabled.",
		InputSchema: inputOf(reviewQueue, schema{
			memberTask: uuidString(), memberAfter: uuidString(), memberLimit: integerArg(1).with("maximum", ipc.MaxReviewPage),
		}),
		OutputSchema: object(schema{
			"reviews": array(row).with("maxItems", ipc.MaxReviewPage), memberMore: typed("boolean"),
		}, "reviews", "more"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func reviewsSetTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolReviewsSet, Title: "Set the next review of a task",
		Description: "Schedules a separate follow-up for the caller. Use the existing review revision to reschedule it. An alert is optional.",
		InputSchema: inputOf(reviewQueue, schema{
			memberTask: uuidString(), memberRevisionX: integerArg(1), memberReviewAt: timestamp(),
			memberZone: text(128), "alert": typed("boolean"), "predicate": reviewPredicateSchema(), memberKey: idempotencyArg(),
		}, memberTask, memberReviewAt),
		OutputSchema: mutationOf(schema{reviewQueue: reviewConditionSchema()}),
		Annotations:  &mcpsdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

func reviewsResolveTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolReviewsResolve, Title: "Resolve a pending task review",
		Description: "Closes the reviewed revision and cancels its alert. The task stays in its current status.",
		InputSchema: inputOf(reviewQueue, schema{
			memberTask: uuidString(), memberRevisionX: integerArg(1),
			memberState: enum([]string{"satisfied", "canceled"}), memberKey: idempotencyArg(),
		}, memberTask, "expected_revision", memberState),
		OutputSchema: mutationOf(schema{reviewQueue: reviewConditionSchema()}),
		Annotations:  &mcpsdk.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

func runReviewsList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.ListReviewsParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	p.WorkspaceID, p.TaskID, p.AfterID = b.workspaceOr(p.WorkspaceID), uuidArg(p.TaskID), uuidArg(p.AfterID)
	var out ipc.ListReviewsResult
	err := b.call(ctx, ipc.MethodReviewsList, p, &out)
	return out, err
}

func runReviewsSet(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.SetReviewParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	key, err := b.keyOr(p.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p.WorkspaceID, p.IdempotencyKey, p.TaskID = b.workspaceOr(p.WorkspaceID), key, uuidArg(p.TaskID)
	if p.Predicate != nil {
		p.Predicate.ConnectionID = uuidArg(p.Predicate.ConnectionID)
	}
	return b.mutate(ctx, ipc.MethodReviewsSet, key, p)
}

func runReviewsResolve(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.ResolveReviewParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	key, err := b.keyOr(p.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p.WorkspaceID, p.IdempotencyKey, p.TaskID = b.workspaceOr(p.WorkspaceID), key, uuidArg(p.TaskID)
	return b.mutate(ctx, ipc.MethodReviewsResolve, key, p)
}
