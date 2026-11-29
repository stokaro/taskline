package application

import (
	"context"
	"log/slog"
)

// requestKey is the context key of the request ID.
type requestKey struct{}

// WithRequestID returns ctx carrying the ID of the transport request that
// ctx serves. The audit record of a command and the log lines the command
// layer writes for the request carry the ID, so a reader can match them
// with the transport's log. The transport makes the ID unique across
// restarts of the core.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, id)
}

// RequestID returns the request ID that ctx carries, or "".
func RequestID(ctx context.Context) string {
	if id, ok := ctx.Value(requestKey{}).(string); ok {
		return id
	}
	return ""
}

// RequestAttrs returns attrs after the request ID of ctx, when it has one,
// for a log line written for the request. The transport's log lines name
// the request the same way, request_id first.
func RequestAttrs(ctx context.Context, attrs ...slog.Attr) []slog.Attr {
	if id := RequestID(ctx); id != "" {
		return append([]slog.Attr{slog.String("request_id", id)}, attrs...)
	}
	return attrs
}
