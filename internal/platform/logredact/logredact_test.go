package logredact_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/logredact"
)

const secret = "s3cr3t"

func redact(s string) string { return strings.ReplaceAll(s, secret, "[redacted]") }

type valuer struct{}

func (valuer) LogValue() slog.Value { return slog.StringValue("token " + secret) }

type stringer struct{}

func (stringer) String() string { return "stringer " + secret }

func newLogger(buf *bytes.Buffer) *slog.Logger {
	h := slog.NewTextHandler(buf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})
	return slog.New(logredact.Handler(h, redact))
}

func TestHandlerRedactsTextValues(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var buf bytes.Buffer
	log := newLogger(&buf).With(slog.String("bound", secret)).WithGroup("g")

	log.Info("message "+secret,
		slog.String("s", "x"+secret),
		slog.Any("err", errors.New("failed with "+secret)),
		slog.Any("valuer", valuer{}),
		slog.Any("stringer", stringer{}),
		slog.Group("inner", slog.String("deep", secret)),
		slog.Int("n", 42),
		slog.Duration("d", time.Second),
		slog.Any("clean", []int{1, 2}),
	)
	out := buf.String()
	c.Assert(out, qt.Not(qt.Contains), secret)
	c.Assert(out, qt.Equals, `level=INFO msg="message [redacted]" bound=[redacted] g.s=x[redacted] `+
		`g.err="failed with [redacted]" g.valuer="token [redacted]" g.stringer="stringer [redacted]" `+
		`g.inner.deep=[redacted] g.n=42 g.d=1s g.clean="[1 2]"`+"\n")
}

// marshaler prints its secret only through MarshalText, which the slog
// handlers use before String.
type marshaler struct{ text string }

func (marshaler) String() string                 { return "nothing to see" }
func (m marshaler) MarshalText() ([]byte, error) { return []byte(m.text), nil }

type failingMarshaler struct{}

func (failingMarshaler) MarshalText() ([]byte, error) {
	return nil, errors.New("cannot marshal " + secret)
}

type bytesOf []byte

func TestHandlerRedactsTheTextTheHandlersPrint(t *testing.T) {
	t.Parallel()
	attrs := []slog.Attr{
		slog.Any("bytes", []byte("token="+secret)),
		slog.Any("named", bytesOf("token="+secret)),
		slog.Any("marshaler", marshaler{"token=" + secret}),
		slog.Any("failing", failingMarshaler{}),
		slog.Any("struct", struct{ Token string }{secret}),
		slog.Any("pointer", &struct{ Token string }{secret}),
		slog.Any("map", map[string]string{"token": secret}),
	}
	noTime := &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}
	for _, tc := range []struct {
		name string
		new  func(*bytes.Buffer) slog.Handler
		want string
	}{
		{
			"text", func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, noTime) },
			`level=INFO msg=m bytes="token=[redacted]" named="token=[redacted]" marshaler="token=[redacted]" ` +
				`failing="!ERROR:cannot marshal [redacted]" struct={Token:[redacted]} pointer=&{Token:[redacted]} ` +
				`map=map[token:[redacted]]`,
		},
		{
			"json", func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, noTime) },
			`{"level":"INFO","msg":"m","bytes":"token=[redacted]","named":"token=[redacted]",` +
				`"marshaler":"token=[redacted]","failing":"!ERROR:cannot marshal [redacted]",` +
				`"struct":"{Token:[redacted]}","pointer":"&{Token:[redacted]}","map":"map[token:[redacted]]"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			var buf bytes.Buffer
			slog.New(logredact.Handler(tc.new(&buf), redact)).LogAttrs(t.Context(), slog.LevelInfo, "m", attrs...)
			c.Assert(buf.String(), qt.Not(qt.Contains), secret)
			c.Assert(strings.TrimSpace(buf.String()), qt.Equals, tc.want)
		})
	}
}

func TestHandlerKeepsTheLevel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var buf bytes.Buffer
	h := logredact.Handler(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}), redact)

	c.Assert(h.Enabled(t.Context(), slog.LevelInfo), qt.IsFalse)
	c.Assert(h.Enabled(t.Context(), slog.LevelWarn), qt.IsTrue)
	slog.New(h).Info(secret)
	c.Assert(buf.String(), qt.Equals, "")
}
