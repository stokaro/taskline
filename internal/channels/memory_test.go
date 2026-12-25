package channels_test

import (
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
)

func TestMemorySecrets(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	m := channels.NewMemorySecrets()

	_, err := m.Get(t.Context(), "channel/a")
	c.Assert(errors.Is(err, channels.ErrSecretNotFound), qt.IsTrue)
	value := []byte("value")
	c.Assert(m.Put(t.Context(), "channel/a", value), qt.IsNil)
	value[0] = 'X'
	got, err := m.Get(t.Context(), "channel/a")
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, "value", qt.Commentf("the store keeps a copy"))
	got[0] = 'Y'
	again, err := m.Get(t.Context(), "channel/a")
	c.Assert(err, qt.IsNil)
	c.Assert(string(again), qt.Equals, "value", qt.Commentf("and returns one"))
	c.Assert(m.Refs(), qt.DeepEquals, []string{"channel/a"})

	longest := string(make([]byte, channels.MaxSecretRef))
	c.Assert(m.Put(t.Context(), longest, make([]byte, channels.MaxSecretValue)), qt.IsNil)
	c.Assert(m.Delete(t.Context(), longest), qt.IsNil)
	c.Assert(m.Put(t.Context(), "", value), qt.IsNotNil)
	c.Assert(m.Put(t.Context(), string(make([]byte, channels.MaxSecretRef+1)), value), qt.IsNotNil)
	c.Assert(m.Put(t.Context(), "channel/b", make([]byte, channels.MaxSecretValue+1)), qt.IsNotNil)
	c.Assert(m.Delete(t.Context(), "channel/a"), qt.IsNil)
	c.Assert(m.Delete(t.Context(), "channel/a"), qt.IsNil, qt.Commentf("deleting nothing is no error"))
	c.Assert(m.Refs(), qt.HasLen, 0)

	m.Unavailable = true
	for _, err := range []error{m.Put(t.Context(), "channel/a", value), m.Delete(t.Context(), "channel/a")} {
		c.Assert(errors.Is(err, channels.ErrSecretUnavailable), qt.IsTrue)
	}
	_, err = m.Get(t.Context(), "channel/a")
	c.Assert(errors.Is(err, channels.ErrSecretUnavailable), qt.IsTrue)
}
