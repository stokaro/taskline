package ipc_test

import (
	"encoding/json/v2"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestPatchMembersRoundTrip encodes each state of a patch member and
// decodes it again: absent stays absent, null stays null and a value,
// the zero value included, stays that value.
func TestPatchMembersRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	type doc struct {
		A ipc.Patch[string] `json:"a,omitzero"`
	}
	for _, tc := range []struct {
		in   doc
		wire string
	}{
		{doc{}, `{}`},
		{doc{A: ipc.Null[string]()}, `{"a":null}`},
		{doc{A: ipc.Set("")}, `{"a":""}`},
		{doc{A: ipc.Set("x")}, `{"a":"x"}`},
	} {
		b, err := json.Marshal(tc.in)
		c.Assert(err, qt.IsNil)
		c.Assert(string(b), qt.Equals, tc.wire)
		var back doc
		c.Assert(json.Unmarshal(b, &back), qt.IsNil)
		c.Assert(back, qt.Equals, tc.in)
		v, ok := back.A.Value()
		set, wantV := tc.in.A.Value()
		c.Assert([]any{v, ok, back.A.IsNull(), back.A.IsZero()}, qt.DeepEquals,
			[]any{set, wantV, tc.in.A.IsNull(), tc.in.A.IsZero()})
	}
}

// TestPatchMembersRefuseOtherTypes: a member is null or a value of its
// type, and anything else fails to decode.
func TestPatchMembersRefuseOtherTypes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	type doc struct {
		A ipc.Patch[string] `json:"a,omitzero"`
	}
	for _, wire := range []string{`{"a":7}`, `{"a":["x"]}`, `{"a":nul}`, `{"a":true}`} {
		var d doc
		c.Assert(json.Unmarshal([]byte(wire), &d), qt.IsNotNil, qt.Commentf("%s", wire))
	}
}
