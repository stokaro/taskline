package local_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// frames reads every frame from r, which reads n bytes. Each frame uses
// at least its newline, so more than n frames means the reader does not
// advance; the loop stops there instead of running forever.
func frames(r *local.FrameReader, n int) ([]string, error) {
	var out []string
	for len(out) <= n {
		f, err := r.Next()
		if err != nil {
			return out, err
		}
		out = append(out, string(f))
	}
	return out, errors.New("more frames than input bytes")
}

func TestFrameReader(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		in    string
		limit int
		want  []string
		err   error
	}{
		{"empty stream", "", 16, nil, io.EOF},
		{"frames", "a\nbc\n\n", 16, []string{"a", "bc", ""}, io.EOF},
		{"carriage return is data", "a\r\n", 16, []string{"a\r"}, io.EOF},
		{"truncated", "a\nbc", 16, []string{"a"}, local.ErrTruncated},
		{"at the limit", "abcdefg\n", 8, []string{"abcdefg"}, io.EOF},
		{"over the limit", "abcdefgh\n", 8, nil, local.ErrFrameTooLarge},
		{"over the limit later", "a\nabcdefgh\n", 8, []string{"a"}, local.ErrFrameTooLarge},
		{"no newline at the limit", "abcdefgh", 8, nil, local.ErrFrameTooLarge},
		{"larger than the first buffer", strings.Repeat("x", 9000) + "\n", 10000, []string{strings.Repeat("x", 9000)}, io.EOF},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := frames(local.NewFrameReader(strings.NewReader(tc.in), tc.limit), len(tc.in))
			c.Assert(got, qt.DeepEquals, tc.want)
			c.Assert(err, qt.ErrorIs, tc.err)
		})
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestFrameReaderPassesReadErrors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	boom := errors.New("boom")
	_, err := local.NewFrameReader(failingReader{boom}, 16).Next()
	c.Assert(err, qt.Equals, boom)
}

func TestAppendFrame(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	out, err := local.AppendFrame([]byte("x\n"), []byte(`{"a":1}`), 8)
	c.Assert(err, qt.IsNil)
	c.Assert(string(out), qt.Equals, "x\n{\"a\":1}\n")

	_, err = local.AppendFrame(nil, []byte(`{"a":12}`), 8)
	c.Assert(err, qt.ErrorIs, local.ErrFrameTooLarge, qt.Commentf("the newline counts toward the limit"))

	for _, msg := range []string{"{\n}", "\n{}"} {
		_, err = local.AppendFrame(nil, []byte(msg), 8)
		c.Assert(err, qt.ErrorMatches, "an encoded message contains a newline", qt.Commentf("%q", msg))
	}
}

// FuzzFrameReader checks that the frames read from any input are exactly
// the newline-terminated prefix of the input, each within the limit.
func FuzzFrameReader(f *testing.F) {
	for _, seed := range []string{"", "\n", "a\nb", "{}\n{}\n", strings.Repeat("y", 40) + "\n", "\r\n\r"} {
		f.Add([]byte(seed), uint8(16))
	}
	f.Fuzz(func(t *testing.T, in []byte, limit uint8) {
		lim := int(limit%64) + 1
		got, err := frames(local.NewFrameReader(bytes.NewReader(in), lim), len(in))
		var rebuilt []byte
		for _, fr := range got {
			if len(fr) >= lim || strings.Contains(fr, "\n") {
				t.Fatalf("frame %q breaks the limit %d", fr, lim)
			}
			rebuilt = append(append(rebuilt, fr...), '\n')
		}
		if !bytes.HasPrefix(in, rebuilt) {
			t.Fatalf("frames %q are not a prefix of %q", got, in)
		}
		rest := in[len(rebuilt):]
		switch {
		case errors.Is(err, io.EOF):
			if len(rest) != 0 {
				t.Fatalf("EOF with %q unread", rest)
			}
		case errors.Is(err, local.ErrTruncated):
			if len(rest) == 0 || bytes.IndexByte(rest, '\n') >= 0 || len(rest) >= lim {
				t.Fatalf("truncated with rest %q", rest)
			}
		case errors.Is(err, local.ErrFrameTooLarge):
			if i := bytes.IndexByte(rest, '\n'); i >= 0 && i+1 <= lim {
				t.Fatalf("a frame of %d bytes was refused under the limit %d", i+1, lim)
			}
		default:
			t.Fatalf("unexpected error %v", err)
		}
	})
}

func TestParseRequest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	req, err := local.ParseRequest([]byte(` {"jsonrpc":"2.0","id":"aé","method":"tasks.list","params":{"x":1},"timeout_ms":10000} `))
	c.Assert(err, qt.IsNil)
	c.Assert(string(req.ID), qt.Equals, `"aé"`, qt.Commentf("the id is echoed byte for byte"))
	c.Assert(req.Method, qt.Equals, "tasks.list")
	c.Assert(string(req.Params), qt.Equals, `{"x":1}`)
	c.Assert(req.TimeoutMS, qt.Equals, int64(10000))

	req, err = local.ParseRequest([]byte(`{"jsonrpc":"2.0","id":7,"method":"hello"}`))
	c.Assert(err, qt.IsNil)
	c.Assert(req.Params, qt.HasLen, 0)

	for _, frame := range []string{
		`{"jsonrpc":"2.0","id":1,"id":2,"method":"hello"}`,
		`{"jsonrpc":"2.0","id":true,"method":"hello"}`,
		`"hello"`,
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"\xff\"}",
	} {
		_, err := local.ParseRequest([]byte(frame))
		var re *local.RequestError
		c.Assert(errors.As(err, &re), qt.IsTrue, qt.Commentf("%s", frame))
		c.Assert(re.Fatal, qt.IsTrue, qt.Commentf("%s", frame))
		c.Assert(string(re.ID), qt.Equals, "null")
		c.Assert(re.Error(), qt.Equals, re.Message)
	}
}

// FuzzParseRequest checks that every accepted request is well formed and
// survives a round trip, and that every refusal can be answered: its id is
// JSON null exactly when the session must end.
func FuzzParseRequest(f *testing.F) {
	for _, seed := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"hello","params":{}}`,
		`{"jsonrpc":"2.0","id":"x","method":"tasks.list","timeout_ms":5}`,
		`{"jsonrpc":"2.0","id":-0.5e3,"method":"m","params":[]}`,
		`[1]`, `{}`, `{"id":null}`, `not json`, ``,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, frame []byte) {
		req, err := local.ParseRequest(frame)
		if err != nil {
			var re *local.RequestError
			if !errors.As(err, &re) {
				t.Fatalf("error %v is not a RequestError", err)
			}
			if !re.ID.IsValid() {
				t.Fatalf("id %q cannot be echoed", re.ID)
			}
			if re.Fatal != (string(re.ID) == "null") {
				t.Fatalf("fatal %v with id %s", re.Fatal, re.ID)
			}
			return
		}
		if req.JSONRPC != "2.0" || req.Method == "" || req.TimeoutMS < 0 || req.TimeoutMS > ipc.MaxTimeout.Milliseconds() {
			t.Fatalf("accepted an invalid request %+v", req)
		}
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("re-encode: %v", err)
		}
		again, err := local.ParseRequest(b)
		if err != nil {
			t.Fatalf("re-parse %s: %v", b, err)
		}
		if string(again.ID) != string(req.ID) || again.Method != req.Method || again.TimeoutMS != req.TimeoutMS {
			t.Fatalf("round trip changed %+v into %+v", req, again)
		}
	})
}
