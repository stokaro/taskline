package mcp

import (
	"encoding/json/v2"
	"errors"
	"slices"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// toolError is the error of a failed tool call, as the agent reads it: the
// machine code of the core, a message for a person, and what the agent
// needs to recover. It travels as the JSON text of an error result, so
// the agent sees it and can correct the call.
type toolError struct {
	Code    ipc.Code `json:"code"`
	Message string   `json:"message"`
	// Retryable says that the same call, with the same idempotency key,
	// may succeed later.
	Retryable bool             `json:"retryable,omitzero"`
	Fields    []ipc.FieldError `json:"fields,omitzero"`
	// Current is the stored task of a revision_conflict over a task, and
	// CurrentChannel the stored channel of one over a channel.
	Current         *ipc.Task     `json:"current,omitzero"`
	CurrentChannel  *ipc.Channel  `json:"current_channel,omitzero"`
	CurrentProposal *ipc.Proposal `json:"current_proposal,omitzero"`
	// RequestID matches the core's log entry.
	RequestID string `json:"request_id,omitzero"`
	// IdempotencyKey is the key of a failed change, the agent's or the
	// one the bridge made, to retry it with.
	IdempotencyKey string `json:"idempotency_key,omitzero"`
	// Until is the end of a failed snooze as the bridge sent it, to retry
	// it with under the same key.
	Until string `json:"until,omitzero"`
	// cause is what the bridge logs and the agent does not see.
	cause error
}

// Error returns the message with its cause, for the bridge's log.
func (e *toolError) Error() string {
	if e.cause == nil {
		return e.Message
	}
	return e.Message + ": " + e.cause.Error()
}

func (e *toolError) Unwrap() error { return e.cause }

// logged reports whether the bridge logs the error: its message leaves
// out details that the owner needs to repair it.
func (e *toolError) logged() bool {
	return slices.Contains([]ipc.Code{
		ipc.CodeTemporarilyUnavailable, ipc.CodeInternal, ipc.CodeUnauthenticated, ipc.CodeIncompatibleVersion,
	}, e.Code)
}

func (e *toolError) result() (*mcpsdk.CallToolResult, error) {
	b, err := json.Marshal(struct {
		Error *toolError `json:"error"`
	}{e}, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: string(b)}}, IsError: true}, nil
}

// invalid is a validation error the bridge finds before it calls the
// core. Its field reason is invalid_value, as the core reports a value it
// cannot use.
func invalid(field, message string) *toolError {
	e := &toolError{Code: ipc.CodeValidationFailed, Message: message}
	if field != "" {
		e.Fields = []ipc.FieldError{{Field: field, Reason: "invalid_value", Message: message}}
	}
	return e
}

// toolErrorOf maps an error of a call by the MCP client named client to
// the agent's view of it. Errors of the core keep their code. A failure
// to reach the core is temporarily unavailable, and its message leaves
// the details, such as paths, to the bridge's log.
func toolErrorOf(err error, client string) *toolError {
	e := describe(err, client)
	if ke, ok := errors.AsType[*keyedError](err); ok {
		e.IdempotencyKey, e.Until = ke.key, ke.until
	}
	return &e
}

func describe(err error, client string) toolError {
	if te, ok := errors.AsType[*toolError](err); ok {
		return *te
	}
	ce, answered := errors.AsType[*local.CallError](err)
	switch {
	case errors.Is(err, ErrUnauthenticated), answered && ce.Code() == ipc.CodeUnauthenticated:
		return toolError{Code: ipc.CodeUnauthenticated, Message: "the MCP client " + client +
			" is revoked or not registered, or its token file is missing or stale; the owner can register it with " +
			"`taskline mcp register " + client + "` or issue a new token with `taskline mcp rotate " + client + "`"}
	case errors.Is(err, local.ErrClientsUnsupported):
		return toolError{
			Code:    ipc.CodeIncompatibleVersion,
			Message: "the running Taskline core does not support MCP clients; restart it",
		}
	case errors.Is(err, local.ErrRequestTooLarge):
		return toolError{
			Code:    ipc.CodeValidationFailed,
			Message: "the request is larger than the Taskline core accepts; shorten the text arguments",
		}
	case !answered:
		return toolError{
			Code: ipc.CodeTemporarilyUnavailable, Retryable: true,
			Message: "the Taskline core could not be reached or did not answer; retry later, " +
				"with the same idempotency_key for a change",
		}
	}
	e := toolError{Code: ce.Code(), Message: ce.Err.Message}
	if d := ce.Err.Data; d != nil {
		e.Retryable, e.Fields, e.RequestID = d.Retryable, d.Fields, d.RequestID
		if d.Current != nil {
			current := *d.Current
			forAgent(&current)
			e.Current = &current
		}
		e.CurrentChannel = d.CurrentChannel
		e.CurrentProposal = d.CurrentProposal
	}
	if e.Code == "" {
		e.Code = ipc.CodeInternal
	}
	return e
}
