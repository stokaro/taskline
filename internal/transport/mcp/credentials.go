package mcp

import (
	"context"
	"encoding/json/jsontext"
	"maps"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Tools for managing the state and budget of existing inference keys.
const (
	ToolCredentialsList      = "credentials_list"
	ToolCredentialsPause     = "credentials_pause"
	ToolCredentialsResume    = "credentials_resume"
	ToolCredentialsDisable   = "credentials_disable"
	ToolCredentialsEnable    = "credentials_enable"
	ToolCredentialsRetry     = "credentials_retry"
	ToolCredentialsDelete    = "credentials_delete"
	ToolCredentialsSetBudget = "credentials_set_budget"
)

func credentialInstructions() string {
	return "Use credentials_list to inspect redacted inference key status. Pass its observed revision " +
		"when pausing, resuming, disabling, enabling, retrying, deleting, or setting a budget. " +
		"Use the same idempotency key to retry a change. Leave key values in Taskline Settings or the local CLI."
}

func credentialTools() []tool {
	return []tool{
		{credentialListTool(), []string{ipc.MethodCredentialsList}, runCredentialList},
		credentialChange(ToolCredentialsPause, "Pause an inference key", ipc.MethodCredentialsPause,
			"Pauses future attempts until the specified UTC or offset timestamp.",
			schema{memberUntil: timestamp()}, memberUntil),
		credentialChange(ToolCredentialsResume, "Resume an inference key", ipc.MethodCredentialsResume,
			"Ends the manual pause. Set retry to allow one early recovery probe.", schema{"retry": typed("boolean")}),
		credentialChange(ToolCredentialsDisable, "Disable an inference key", ipc.MethodCredentialsDisable,
			"Stops future attempts until the key is enabled again.", nil),
		credentialChange(ToolCredentialsEnable, "Enable an inference key", ipc.MethodCredentialsEnable,
			"Enables the key. Set retry to allow one early recovery probe.", schema{"retry": typed("boolean")}),
		credentialChange(ToolCredentialsRetry, "Retry an inference key", ipc.MethodCredentialsRetry,
			"Allows one early recovery probe on a key that is enabled.", nil),
		credentialChange(ToolCredentialsDelete, "Delete an inference key", ipc.MethodCredentialsDelete,
			"Retires the credential and removes its secret. Delete only when the user asks for it.", nil),
		credentialChange(ToolCredentialsSetBudget, "Set an inference key budget", ipc.MethodCredentialsSetBudget,
			"Sets the duration, token limit and concurrency limit of a key's budget window.", schema{
				"window_seconds": integerArg(60).with("maximum", 2_678_400),
				"window_tokens":  integerArg(0),
				"max_in_flight":  integerArg(0),
			}, "window_seconds", "window_tokens", "max_in_flight"),
	}
}

func credentialListTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolCredentialsList, Title: "List inference key status",
		Description:  "Lists the state, health, scope and token budget of existing inference keys with their current revisions.",
		InputSchema:  inputOf("credential", schema{}),
		OutputSchema: object(schema{"credentials": array(credentialStatusSchema())}, "credentials"),
		Annotations:  &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func credentialStatusSchema() schema {
	return object(schema{
		"id": uuidString(), memberRevision: integer(1), memberName: str(),
		memberProvider: enum(ipc.CredentialProvider("").Enum()), "scope": enum(ipc.CredentialScope("").Enum()),
		memberOrganization: uuidString(), "model_count": integer(0), "endpoint_count": integer(0),
		"priority": integer(0), memberState: str(), "paused_until": timestamp(),
		"health": object(schema{
			memberState: str(), "usable": typed("boolean"), "probe": typed("boolean"), "excluded": str(),
			memberUntil: timestamp(), "last_success_at": timestamp(), "last_failure": str(), "next_retry_at": timestamp(),
			"failure_count": integer(0),
		}, memberState, "usable"),
		"budget": object(schema{
			"window_seconds": integer(60), "window_tokens": integer(0), "max_in_flight": integer(0),
			"started_at": timestamp(), "spent": integer(0), "reserved": integer(0), "in_flight": integer(0),
		}, "window_seconds", "window_tokens", "max_in_flight", "started_at", "spent", "reserved", "in_flight"),
	}, "id", memberRevision, memberName, memberProvider, "scope", "model_count", "endpoint_count", "priority", memberState, "health", "budget")
}

func credentialChange(name, title, method, description string, members schema, required ...string) tool {
	args := schema{"id": nonEmpty(uuidString()), memberKey: idempotencyArg(), memberRevisionX: integerArg(1)}
	maps.Copy(args, members)
	props := mutationProps()
	delete(props, "task")
	delete(props, "stale_state")
	props["outcome"] = described(enum(ipc.Outcome("").Enum()), "The result of the credential change.")
	props["affected_truncated"] = typed("boolean")
	def := &mcpsdk.Tool{
		Name: name, Title: title,
		Description:  description + " Pass the revision from credentials_list. Retry with the same idempotency key.",
		InputSchema:  inputOf("credential", args, append([]string{"id", memberRevisionX}, required...)...),
		OutputSchema: object(props, "outcome", "command", "commit_seq", "affected", memberKey),
		Annotations:  changeAnnotations(),
	}
	return tool{def, []string{method}, func(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
		return runCredentialChange(ctx, b, args, method)
	}}
}

func runCredentialList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var in workspaceInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	var out ipc.ListCredentialsResult
	err := b.call(ctx, ipc.MethodCredentialsList, ipc.ListCredentialsParams{WorkspaceID: b.workspaceOr(in.WorkspaceID)}, &out)
	return out, err
}

type credentialChangeInput struct {
	changeInput

	Until         *time.Time   `json:"until,omitzero"`
	Retry         *bool        `json:"retry,omitzero"`
	WindowSeconds *wholeNumber `json:"window_seconds,omitzero"`
	WindowTokens  *wholeNumber `json:"window_tokens,omitzero"`
	MaxInFlight   *wholeNumber `json:"max_in_flight,omitzero"`
}

func runCredentialChange(ctx context.Context, b *bridge, args jsontext.Value, method string) (any, error) {
	var in credentialChangeInput
	if err := decode(args, &in); err != nil {
		return nil, err
	}
	if in.ExpectedRevision < 1 {
		return nil, invalid(memberRevisionX, errRevisionRequired)
	}
	key, err := b.keyOr(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p := ipc.CredentialRevisionParams{
		WorkspaceID: b.workspaceOr(in.WorkspaceID), IdempotencyKey: key, ID: uuidArg(in.ID),
		ExpectedRevision: int64(in.ExpectedRevision),
	}
	params, err := in.params(method, p)
	if err != nil {
		return nil, err
	}
	return b.mutate(ctx, method, key, params)
}

func (in *credentialChangeInput) params(method string, p ipc.CredentialRevisionParams) (any, error) {
	if err := in.checkMembers(method); err != nil {
		return nil, err
	}
	switch method {
	case ipc.MethodCredentialsPause:
		if in.Until == nil || in.Until.IsZero() {
			return nil, invalid(memberUntil, "the pause end time is required")
		}
		return ipc.PauseCredentialParams{CredentialRevisionParams: p, Until: *in.Until}, nil
	case ipc.MethodCredentialsResume, ipc.MethodCredentialsEnable:
		return ipc.EnableCredentialParams{CredentialRevisionParams: p, Retry: in.Retry != nil && *in.Retry}, nil
	case ipc.MethodCredentialsSetBudget:
		if in.WindowSeconds == nil || in.WindowTokens == nil || in.MaxInFlight == nil {
			return nil, invalid("window_seconds", "window_seconds, window_tokens and max_in_flight are required")
		}
		return ipc.SetCredentialBudgetParams{
			CredentialRevisionParams: p, WindowSeconds: int64(*in.WindowSeconds),
			WindowTokens: int64(*in.WindowTokens), MaxInFlight: int(*in.MaxInFlight),
		}, nil
	default:
		return p, nil
	}
}

func (in *credentialChangeInput) checkMembers(method string) error {
	if in.Until != nil && method != ipc.MethodCredentialsPause {
		return invalid(memberUntil, "only credentials_pause takes an end time")
	}
	if in.Retry != nil && method != ipc.MethodCredentialsResume && method != ipc.MethodCredentialsEnable {
		return invalid("retry", "only credentials_resume and credentials_enable take retry")
	}
	if method != ipc.MethodCredentialsSetBudget && (in.WindowSeconds != nil || in.WindowTokens != nil || in.MaxInFlight != nil) {
		return invalid("window_seconds", "only credentials_set_budget takes budget limits")
	}
	return nil
}
