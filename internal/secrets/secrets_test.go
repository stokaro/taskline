package secrets_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/secrets"
)

const plain = "sk-test-0123456789"

func TestRefValid(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, ok := range []secrets.Ref{"credential/0193e5c4-7a1b", "a", "A.b_c-d/e", secrets.Ref(strings.Repeat("x", secrets.MaxRefLength))} {
		c.Check(ok.Valid(), qt.IsTrue, qt.Commentf("%q", ok))
	}
	for _, bad := range []secrets.Ref{"", "a b", "a:b", "ключ", "a\nb", secrets.Ref(strings.Repeat("x", secrets.MaxRefLength+1))} {
		c.Check(bad.Valid(), qt.IsFalse, qt.Commentf("%q", bad))
	}
}

// TestValueNeverShowsItsBytes formats, logs and encodes a value the ways
// a careless caller would, and finds the secret in none of them.
func TestValueNeverShowsItsBytes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	v := secrets.NewValue([]byte(plain))
	wrapped := struct {
		Key secrets.Value `json:"key"`
	}{v}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		for _, arg := range []any{v, &v, wrapped} {
			got := fmt.Sprintf(verb, arg)
			c.Check(strings.Contains(got, plain) || strings.Contains(got, fmt.Sprintf("%x", plain)), qt.IsFalse,
				qt.Commentf("%s of %T printed %q", verb, arg, got))
		}
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	log.Info("key", slog.Any("value", v), slog.Any("struct", wrapped))
	c.Check(buf.String(), qt.Not(qt.Contains), plain)
	c.Check(buf.String(), qt.Contains, "[redacted]")

	_, err := json.Marshal(wrapped)
	c.Check(err, qt.ErrorIs, secrets.ErrNotEncodable)
	_, err = v.MarshalText()
	c.Check(err, qt.ErrorIs, secrets.ErrNotEncodable)
	c.Check(fmt.Errorf("resolve: %v", v).Error(), qt.Not(qt.Contains), plain)
}

func TestValueRevealCopies(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := []byte(plain)
	v := secrets.NewValue(in)
	in[0] = 'X'
	got := v.Reveal()
	c.Assert(string(got), qt.Equals, plain, qt.Commentf("NewValue copies"))
	got[0] = 'Y'
	c.Assert(string(v.Reveal()), qt.Equals, plain, qt.Commentf("Reveal copies"))
	c.Assert(v.IsZero(), qt.IsFalse)
	c.Assert(secrets.Value{}.IsZero(), qt.IsTrue)
}

func TestMemory(t *testing.T) {
	t.Parallel()
	checkStore(qt.New(t), &secrets.Memory{})
}

// checkStore runs the contract of [secrets.Store] against s, which must be
// empty.
func checkStore(c *qt.C, s secrets.Store) {
	c.Helper()
	ctx := c.Context()
	const ref secrets.Ref = "credential/one"

	_, err := s.Get(ctx, ref)
	c.Assert(err, qt.ErrorIs, secrets.ErrNotFound)
	c.Assert(s.Delete(ctx, ref), qt.IsNil, qt.Commentf("deleting an absent value is no error"))

	c.Assert(s.Put(ctx, ref, secrets.NewValue([]byte(plain))), qt.IsNil)
	got, err := s.Get(ctx, ref)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got.Reveal()), qt.Equals, plain)

	c.Assert(s.Put(ctx, ref, secrets.NewValue([]byte("replaced"))), qt.IsNil)
	got, err = s.Get(ctx, ref)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got.Reveal()), qt.Equals, "replaced", qt.Commentf("Put replaces"))

	const other secrets.Ref = "credential/two"
	_, err = s.Get(ctx, other)
	c.Assert(err, qt.ErrorIs, secrets.ErrNotFound, qt.Commentf("references do not share values"))

	c.Assert(s.Put(ctx, other, secrets.NewValue([]byte("two"))), qt.IsNil)
	c.Assert(s.Put(ctx, "connector/x", secrets.NewValue([]byte("three"))), qt.IsNil)
	refs, err := s.List(ctx, "credential/")
	c.Assert(err, qt.IsNil)
	c.Assert(refs, qt.DeepEquals, []secrets.Ref{ref, other}, qt.Commentf("List keeps to the prefix, sorted"))
	refs, err = s.List(ctx, "")
	c.Assert(err, qt.IsNil)
	c.Assert(refs, qt.DeepEquals, []secrets.Ref{"connector/x", ref, other})
	c.Assert(s.Delete(ctx, other), qt.IsNil)
	c.Assert(s.Delete(ctx, "connector/x"), qt.IsNil)

	c.Assert(s.Delete(ctx, ref), qt.IsNil)
	_, err = s.Get(ctx, ref)
	c.Assert(err, qt.ErrorIs, secrets.ErrNotFound)
	refs, err = s.List(ctx, "credential/")
	c.Assert(err, qt.IsNil)
	c.Assert(refs, qt.HasLen, 0)

	for _, bad := range []secrets.Ref{"", "a b"} {
		c.Check(s.Put(ctx, bad, secrets.NewValue([]byte("x"))), qt.ErrorIs, secrets.ErrInvalidRef)
		_, err = s.Get(ctx, bad)
		c.Check(err, qt.ErrorIs, secrets.ErrInvalidRef)
		c.Check(s.Delete(ctx, bad), qt.ErrorIs, secrets.ErrInvalidRef)
	}
	c.Check(s.Put(ctx, ref, secrets.Value{}), qt.IsNotNil, qt.Commentf("an empty value"))
	c.Check(s.Put(ctx, ref, secrets.NewValue(make([]byte, secrets.MaxValueLength+1))), qt.IsNotNil)
	c.Check(s.Put(ctx, ref, secrets.NewValue(make([]byte, secrets.MaxValueLength))), qt.IsNil)
	c.Check(s.Delete(ctx, ref), qt.IsNil)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	c.Check(s.Put(canceled, ref, secrets.NewValue([]byte("x"))), qt.ErrorIs, context.Canceled)
	_, err = s.Get(canceled, ref)
	c.Check(err, qt.ErrorIs, context.Canceled)
	c.Check(s.Delete(canceled, ref), qt.ErrorIs, context.Canceled)
	_, err = s.List(canceled, "")
	c.Check(err, qt.ErrorIs, context.Canceled)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			r := secrets.Ref(fmt.Sprintf("credential/c%d", i))
			c.Check(s.Put(ctx, r, secrets.NewValue([]byte(r))), qt.IsNil)
			got, err := s.Get(ctx, r)
			c.Check(err, qt.IsNil)
			c.Check(string(got.Reveal()), qt.Equals, string(r))
			c.Check(s.Delete(ctx, r), qt.IsNil)
		})
	}
	wg.Wait()
}

// TestValueInAnUnexportedFieldDoesNotPrint checks a value held in an
// unexported field of another struct, where fmt and slog print by
// reflection and never call the value's own methods.
func TestValueInAnUnexportedFieldDoesNotPrint(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	holder := struct {
		name  string
		value secrets.Value
	}{"key", secrets.NewValue([]byte(plain))}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		c.Check(strings.Contains(fmt.Sprintf(verb, holder), plain), qt.IsFalse, qt.Commentf("verb %s", verb))
		c.Check(strings.Contains(fmt.Sprintf(verb, &holder), plain), qt.IsFalse, qt.Commentf("verb %s through a pointer", verb))
	}
	var buf bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&buf, nil), slog.NewJSONHandler(&buf, nil)} {
		slog.New(h).Info("holder", slog.Any("h", holder), slog.Any("p", &holder))
	}
	c.Assert(strings.Contains(buf.String(), plain), qt.IsFalse, qt.Commentf("%s", buf.String()))
	c.Assert(string(holder.value.Reveal()), qt.Equals, plain)
}
