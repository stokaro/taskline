package core

import (
	"context"
	"encoding/json/v2"
	"errors"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const flowDraftOutput = 2400

const flowDraftSystem = `Suggest a reviewable Taskline rule for the selected notes. Return a JSON object with a definition
string. The string contains a schema 1 JSON definition with id, version (1), start, permissions, and steps.
Names use lowercase ASCII letters, digits, underscores, or hyphens. The acyclic graph has at most 32 steps.
Every step has id and op. A trim step takes field (title or excerpt) and next. An equals or contains step
takes field (title, excerpt, status, provider, or kind), value, next, and else. Terminal actions use
ignore, propose, refresh, or group. Group takes a value naming the review group. Permissions must list
the proposed effects other than ignore. Proposals need review, and refresh can request only the existing
schedule for the same source. Use no other operands, permissions, instructions, or executable code.
Return an empty definition if the notes do not describe a rule in this language.`

const flowDraftSchema = `{
  "type": "object",
  "properties": {"definition": {"type": "string"}},
  "required": ["definition"],
  "additionalProperties": false
}`

// SuggestFlow returns a validated draft without storing or activating it.
func (a noteAnalyzer) SuggestFlow(
	ctx context.Context, actor application.Actor, query application.RouteTasks,
) (out ipc.FlowSuggestion, err error) {
	route, err := a.svc.RouteTasks(ctx, actor, query)
	if err != nil {
		return out, err
	}
	if a.dispatcher == nil || len(route.Decision.Grants()) == 0 {
		return ipc.FlowSuggestion{Failure: ipc.AnalysisUnavailable}, nil
	}
	req := dispatchRequest{
		Workspace: query.Workspace, Route: route, Model: query.Model, MaxOutputTokens: flowDraftOutput, mode: flowDraftMode,
	}
	call, err := req.modelRequest()
	if err != nil {
		return out, err
	}
	cost := reservation(call)
	if cost > analysisCallLimit {
		return out, domain.Invalid("task_ids", domain.ReasonTooMany, "the selected notes exceed the draft budget")
	}
	return a.draftFlow(ctx, req, cost)
}

func (a noteAnalyzer) draftFlow(ctx context.Context, req dispatchRequest, cost int64) (out ipc.FlowSuggestion, err error) {
	run, err := a.svc.StartInferenceRun(ctx, req.Workspace, application.NewRun{
		Purpose: domain.PurposeAnalysis, Duration: analysisDuration, MaxAttempts: analysisAttempts,
		MaxTokens: analysisAttempts * cost,
	})
	if err != nil {
		return out, err
	}
	defer func() {
		final, endErr := a.svc.EndInferenceRun(context.WithoutCancel(ctx), req.Workspace, run.ID())
		if endErr != nil {
			err = errors.Join(err, endErr)
			return
		}
		out.RunID, out.Attempts, out.ChargedTokens = run.ID().String(), final.Record().Attempts, final.Record().Spent
	}()
	req.Run = run.ID()
	callCtx, cancel := context.WithTimeout(ctx, analysisDuration)
	defer cancel()
	response, err := a.dispatcher.dispatch(callCtx, req)
	if err != nil {
		return ipc.FlowSuggestion{Failure: analysisFailure(err)}, nil
	}
	out = checkedFlowDraft(response.Response)
	if verifyErr := a.svc.VerifyAnalysisResult(ctx, req.Workspace, req.Route.Notes, response.Binding); verifyErr != nil {
		return ipc.FlowSuggestion{Failure: analysisFailure(verifyErr)}, nil
	}
	return out, nil
}

func checkedFlowDraft(resp inference.Response) ipc.FlowSuggestion {
	var answer struct {
		Definition *string `json:"definition"`
	}
	if resp.StopReason != inference.StopEnd ||
		json.Unmarshal(resp.Output, &answer, json.RejectUnknownMembers(true)) != nil || answer.Definition == nil {
		return ipc.FlowSuggestion{Failure: ipc.AnalysisIncomplete}
	}
	if *answer.Definition == "" {
		return ipc.FlowSuggestion{Failure: ipc.AnalysisNoAction}
	}
	rule, err := flows.Decode([]byte(*answer.Definition))
	if err != nil {
		return ipc.FlowSuggestion{Failure: ipc.AnalysisIncomplete}
	}
	return ipc.FlowSuggestion{Definition: rule.DefinitionJSON()}
}
