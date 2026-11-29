// Package logredact wraps a [slog.Handler] so that secrets do not reach the
// log as text. Code should not log secrets in the first place; this is the
// second line, for a secret that ends up inside an error message or a
// value. It finds what redact finds in the text of a value, so a secret
// that a value holds only in another encoding, such as base64, passes.
package logredact

import (
	"context"
	"encoding"
	"fmt"
	"log/slog"
	"reflect"
)

// Handler returns a handler that passes the message and every attribute
// through redact before h sees them. A string is redacted as it is. Any
// other value that is not a number, a time, a duration or a boolean is
// first rendered as text the way the slog handlers render it: with
// MarshalText, as the text of a byte slice, or else with %+v, which uses
// Error and String. The handler h then receives the redacted text as a
// string, so a JSON handler prints that text instead of encoding the
// value itself.
func Handler(h slog.Handler, redact func(string) string) slog.Handler {
	return &handler{next: h, redact: redact}
}

type handler struct {
	next   slog.Handler
	redact func(string) string
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, h.redact(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.attr(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = h.attr(a)
	}
	return &handler{next: h.next.WithAttrs(clean), redact: h.redact}
}

func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{next: h.next.WithGroup(name), redact: h.redact}
}

func (h *handler) attr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, h.redact(v.String()))
	case slog.KindGroup:
		group := v.Group()
		clean := make([]slog.Attr, len(group))
		for i, g := range group {
			clean[i] = h.attr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(clean...)}
	case slog.KindAny:
		return slog.String(a.Key, h.redact(text(v.Any())))
	case slog.KindBool, slog.KindDuration, slog.KindFloat64, slog.KindInt64, slog.KindTime, slog.KindUint64,
		slog.KindLogValuer:
		// Numbers, times and booleans print no text that could hold a
		// secret, and Resolve leaves no LogValuer.
	}
	return slog.Attr{Key: a.Key, Value: v}
}

// text renders a value of kind Any as slog.TextHandler does.
func text(v any) string {
	if tm, ok := v.(encoding.TextMarshaler); ok {
		b, err := tm.MarshalText()
		if err != nil {
			return "!ERROR:" + err.Error()
		}
		return string(b)
	}
	if t := reflect.TypeOf(v); t != nil && t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return string(reflect.ValueOf(v).Bytes())
	}
	return fmt.Sprintf("%+v", v)
}
