package mcp

import (
	"context"
	"encoding/json/jsontext"
	"maps"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Tools for reading and deciding capture proposals.
const (
	ToolProposalsList      = "proposals_list"
	ToolProposalsAccept    = "proposals_accept"
	ToolProposalsAttach    = "proposals_attach"
	ToolProposalsDismiss   = "proposals_dismiss"
	ToolProposalsAssociate = "proposals_associate"
	ToolProposalsSeparate  = "proposals_separate"
)

func proposalTools() []tool {
	return []tool{
		{proposalsListTool(), []string{ipc.MethodProposalsList}, runProposalsList},
		{proposalAcceptTool(), []string{ipc.MethodProposalsAccept}, runProposalAccept},
		{proposalAttachTool(), []string{ipc.MethodProposalsAttach}, runProposalAttach},
		{proposalDismissTool(), []string{ipc.MethodProposalsDismiss}, runProposalDismiss},
		{proposalAssociateTool(), []string{ipc.MethodProposalsAssociate}, runProposalAssociate},
		{proposalSeparateTool(), []string{ipc.MethodProposalsSeparate}, runProposalSeparate},
	}
}

func proposalSchema() schema {
	return object(schema{
		"id": uuidString(), memberRevision: integer(1), memberKind: enum(ipc.ProposalKind("").Enum()),
		memberState:         enum(ipc.ProposalState("").Enum()),
		"superseded_reason": enum(ipc.SupersededReason("").Enum()),
		memberTask:          uuidString(),
		memberEvidence:      uuidString(),
		memberCreatedAt:     timestamp(),
		memberUpdatedAt:     timestamp(),
		"decided_at":        timestamp(),
	}, "id", memberRevision, memberKind, memberState, memberEvidence, memberCreatedAt, memberUpdatedAt)
}

func proposalEvidenceSchema() schema {
	return object(schema{
		memberRevision:      integer(1),
		memberState:         enum(ipc.EvidenceState("").Enum()),
		memberKind:          str(),
		memberTitle:         text(200),
		memberExcerpt:       text(ipc.ProposalExcerptLength),
		"excerpt_truncated": typed("boolean"),
		"url":               str(),
		"due_date":          str().with("format", "date"),
		"due_at":            timestamp(),
		memberUpdatedAt:     timestamp(),
		"changed_at":        timestamp(),
	}, memberRevision, memberState, memberTitle, "changed_at")
}

func proposalsListTool() *mcpsdk.Tool {
	taskMatch := object(schema{
		"id": uuidString(), memberRevision: integer(1), memberTitle: text(200), memberStatus: enum(ipc.Status("").Enum()),
	}, "id", memberRevision, memberTitle, memberStatus)
	item := object(schema{
		"proposal":           proposalSchema(),
		memberEvidenceObject: proposalEvidenceSchema(),
		sourceSubject: object(schema{
			memberConnection: uuidString(), memberResource: str(), memberProvider: str(), "account": str(),
			"organization_id": uuidString(),
		}, memberConnection, memberResource, "provider"),
		"matching_task": taskMatch,
		"review_group":  text(64), "related_count": integer(1),
		"candidate": object(schema{"id": uuidString(), memberTask: uuidString(), taskSubject: taskMatch}, "id"),
	}, "proposal", "evidence", sourceSubject)
	return &mcpsdk.Tool{
		Name: ToolProposalsList, Title: "List capture proposals",
		Description: "Lists collected evidence that was proposed as a task. Review the evidence and keep the proposal ID " +
			"and revision before deciding it. A reviewed association can name a canonical task for attachment. " +
			"Pending proposals are shown by default.",
		InputSchema: inputOf("proposal", schema{
			"related_to": described(uuidString(), "Page all pending evidence in the attention group of this proposal."),
			"attention":  described(enum([]string{reviewQueue, "held"}), "Priority queue or muted pending proposals."),
			"states":     array(enum(ipc.ProposalState("").Enum())).with("maxItems", 4).with("uniqueItems", true),
			"after_id":   described(uuidString(), "The last proposal ID from the previous page."),
			memberLimit:  integerArg(1).with("maximum", ipc.MaxProposalPage).with("default", defaultLimit),
		}),
		OutputSchema: object(schema{
			"proposals": array(item).with("maxItems", ipc.MaxProposalPage), memberMore: typed("boolean"),
		}, "proposals", "more"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func proposalAcceptTool() *mcpsdk.Tool {
	return proposalDecisionTool(ToolProposalsAccept, "Accept a capture proposal",
		"Creates a task from the reviewed evidence. The task takes the source connection's organization.",
		schema{memberGroup: described(nonEmpty(uuidString()), "The destination group UUID. Leave it out for Inbox.")})
}

const memberTaskRevisionX = "expected_task_revision"

func proposalAttachTool() *mcpsdk.Tool {
	return proposalDecisionTool(ToolProposalsAttach, "Attach reviewed evidence to a task",
		"Associates the proposal with an existing task. The task retains its fields and records the attached evidence's origin.",
		schema{
			memberTask:          described(nonEmpty(uuidString()), "The UUID of the existing task."),
			memberTaskRevisionX: described(integerArg(1), "The displayed revision of the existing task."),
		}, memberTask, memberTaskRevisionX)
}

func proposalDismissTool() *mcpsdk.Tool {
	return proposalDecisionTool(ToolProposalsDismiss, "Dismiss a capture proposal",
		"Dismisses a reviewed proposal without creating a task. The decision survives future source refreshes.", nil)
}

func proposalAssociateTool() *mcpsdk.Tool {
	return proposalDecisionTool(ToolProposalsAssociate, "Associate pending proposals",
		"Records two reviewed proposals as the same possible obligation. The first accepted or attached proposal establishes the task.",
		schema{
			"anchor_id":       described(nonEmpty(uuidString()), "The anchor proposal's ID."),
			"anchor_revision": described(integerArg(1), "The reviewed anchor proposal revision."),
		}, "anchor_id", "anchor_revision")
}

func proposalSeparateTool() *mcpsdk.Tool {
	return proposalDecisionTool(ToolProposalsSeparate, "Separate a pending proposal",
		"Returns the proposal to independent review and records the identity correction.", nil)
}

func proposalDecisionTool(name, title, description string, extra schema, required ...string) *mcpsdk.Tool {
	args := schema{
		"id":            described(nonEmpty(uuidString()), "The proposal ID from proposals_list."),
		memberKey:       idempotencyArg(),
		memberRevisionX: described(integerArg(1), "The revision of the proposal you reviewed."),
	}
	maps.Copy(args, extra)
	return &mcpsdk.Tool{
		Name: name, Title: title, Description: description,
		InputSchema:  inputOf("proposal", args, append([]string{"id", memberRevisionX}, required...)...),
		OutputSchema: mutationOf(schema{"proposal": proposalSchema()}),
		Annotations:  changeAnnotations(),
	}
}

func runProposalsList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		WorkspaceID string              `json:"workspace_id,omitzero"`
		RelatedTo   string              `json:"related_to,omitzero"`
		Attention   string              `json:"attention,omitzero"`
		States      []ipc.ProposalState `json:"states,omitzero"`
		After       string              `json:"after_id,omitzero"`
		Limit       *wholeNumber        `json:"limit,omitzero"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	limit, err := pageLimit(in.Limit, defaultLimit)
	if err != nil {
		return nil, err
	}
	var out ipc.ListProposalsResult
	err = b.call(ctx, ipc.MethodProposalsList, ipc.ListProposalsParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), States: in.States, AfterID: uuidArg(in.After), Limit: limit,
		Attention: in.Attention, RelatedTo: uuidArg(in.RelatedTo),
	}, &out)
	return out, err
}

func runProposalAccept(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		changeInput
		GroupID string `json:"group_id,omitzero"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.proposalDecision(in.changeInput)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodProposalsAccept, p.IdempotencyKey, ipc.AcceptProposalParams{
		WorkspaceID: p.WorkspaceID, IdempotencyKey: p.IdempotencyKey, ID: p.ID,
		ExpectedRevision: p.ExpectedRevision, GroupID: uuidArg(in.GroupID),
	})
}

func runProposalAttach(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		changeInput
		TaskID  string      `json:"task_id"`
		TaskRev wholeNumber `json:"expected_task_revision"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.TaskRev < 1 {
		return nil, invalid(memberTaskRevisionX, errRevisionRequired)
	}
	p, err := b.proposalDecision(in.changeInput)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodProposalsAttach, p.IdempotencyKey, ipc.AttachProposalParams{
		DismissProposalParams: p, TaskID: uuidArg(in.TaskID), ExpectedTaskRevision: int64(in.TaskRev),
	})
}

func runProposalDismiss(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	return runProposalChange(ctx, b, args, ipc.MethodProposalsDismiss)
}

func runProposalSeparate(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	return runProposalChange(ctx, b, args, ipc.MethodProposalsSeparate)
}

func runProposalChange(ctx context.Context, b *bridge, args jsontext.Value, method string) (any, error) {
	var in changeInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	p, err := b.proposalDecision(in)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, method, p.IdempotencyKey, p)
}

func runProposalAssociate(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in struct {
		changeInput
		AnchorID       string      `json:"anchor_id"`
		AnchorRevision wholeNumber `json:"anchor_revision"`
	}
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.AnchorRevision < 1 {
		return nil, invalid("anchor_revision", errRevisionRequired)
	}
	p, err := b.proposalDecision(in.changeInput)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, ipc.MethodProposalsAssociate, p.IdempotencyKey, ipc.AssociateProposalParams{
		DismissProposalParams: p, AnchorID: uuidArg(in.AnchorID), AnchorRevision: int64(in.AnchorRevision),
	})
}

func (b *bridge) proposalDecision(in changeInput) (ipc.DismissProposalParams, error) {
	if in.ExpectedRevision < 1 {
		return ipc.DismissProposalParams{}, invalid(memberRevisionX, errRevisionRequired)
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return ipc.DismissProposalParams{}, err
	}
	return ipc.DismissProposalParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, ID: uuidArg(in.ID), ExpectedRevision: int64(in.ExpectedRevision),
	}, nil
}
