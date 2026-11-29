package domain_test

import (
	"strings"
	"testing"
	"uuid"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

const (
	v4 = "6f1c1f3e-5b7a-4c2d-9e8f-0a1b2c3d4e5f"
	v7 = "01936b2e-8f7a-7c2d-9e8f-0a1b2c3d4e5f"
	v1 = "6f1c1f3e-5b7a-1c2d-9e8f-0a1b2c3d4e5f"
)

func TestParseEntityIDs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"canonical v4", v4, true},
		{"uppercase", strings.ToUpper(v4), false},
		{"mixed case", "6F1c1f3e-5b7a-4c2d-9e8f-0a1b2c3d4e5f", false},
		{"braces", "{" + v4 + "}", false},
		{"urn prefix", "urn:uuid:" + v4, false},
		{"no hyphens", strings.ReplaceAll(v4, "-", ""), false},
		{"surrounding space", " " + v4, false},
		{"nil UUID", uuid.Nil().String(), false},
		{"version 7", v7, false},
		{"version 1", v1, false},
		{"NCS variant", "6f1c1f3e-5b7a-4c2d-1e8f-0a1b2c3d4e5f", false},
		{"Microsoft variant", "6f1c1f3e-5b7a-4c2d-ce8f-0a1b2c3d4e5f", false},
		{"empty", "", false},
		{"truncated", v4[:35], false},
	}
	parsers := map[string]func(string) (string, error){
		"task": func(s string) (string, error) {
			id, err := domain.ParseTaskID(s)
			return id.String(), err
		},
		"workspace": func(s string) (string, error) {
			id, err := domain.ParseWorkspaceID(s)
			return id.String(), err
		},
		"principal": func(s string) (string, error) {
			id, err := domain.ParsePrincipalID(s)
			return id.String(), err
		},
		"audit": func(s string) (string, error) {
			id, err := domain.ParseAuditID(s)
			return id.String(), err
		},
		"organization": func(s string) (string, error) {
			id, err := domain.ParseOrganizationID(s)
			return id.String(), err
		},
		"group": func(s string) (string, error) {
			id, err := domain.ParseGroupID(s)
			return id.String(), err
		},
	}
	for kind, parse := range parsers {
		for _, tc := range tests {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)

				got, err := parse(tc.in)
				if !tc.ok {
					c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
					c.Assert(got, qt.Equals, "")
					return
				}
				c.Assert(err, qt.IsNil)
				c.Assert(got, qt.Equals, tc.in)
			})
		}
	}
}

func TestParseIdempotencyKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"version 4", v4, true},
		{"version 7", v7, true},
		{"version 1", v1, true},
		{"uppercase", strings.ToUpper(v7), false},
		{"nil UUID", uuid.Nil().String(), false},
		{"NCS variant", "6f1c1f3e-5b7a-4c2d-1e8f-0a1b2c3d4e5f", false},
		{"empty", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			k, err := domain.ParseIdempotencyKey(tc.in)
			if !tc.ok {
				c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
				c.Assert(k.IsZero(), qt.IsTrue)
				return
			}
			c.Assert(err, qt.IsNil)
			c.Assert(k.String(), qt.Equals, tc.in)
			c.Assert(k.IsZero(), qt.IsFalse)
		})
	}
}

func TestIDFromChecksTheVersion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	u4 := uuid.MustParse(v4)
	id, err := domain.TaskIDFrom(u4)
	c.Assert(err, qt.IsNil)
	c.Assert(id.UUID(), qt.Equals, u4)
	ws, err := domain.WorkspaceIDFrom(u4)
	c.Assert(err, qt.IsNil)
	c.Assert(ws.String(), qt.Equals, v4)
	p, err := domain.PrincipalIDFrom(u4)
	c.Assert(err, qt.IsNil)
	c.Assert(p.IsZero(), qt.IsFalse)

	_, err = domain.TaskIDFrom(uuid.MustParse(v7))
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	_, err = domain.WorkspaceIDFrom(uuid.Nil())
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	_, err = domain.PrincipalIDFrom(uuid.MustParse(v1))
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)

	audit, err := domain.AuditIDFrom(u4)
	c.Assert(err, qt.IsNil)
	c.Assert(audit.String(), qt.Equals, v4)
	_, err = domain.AuditIDFrom(uuid.MustParse(v7))
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	effect, err := domain.EffectIDFrom(u4)
	c.Assert(err, qt.IsNil)
	c.Assert(effect.String(), qt.Equals, v4)
	_, err = domain.EffectIDFrom(uuid.Nil())
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	org, err := domain.OrganizationIDFrom(u4)
	c.Assert(err, qt.IsNil)
	c.Assert(org.String(), qt.Equals, v4)
	_, err = domain.OrganizationIDFrom(uuid.MustParse(v7))
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	group, err := domain.GroupIDFrom(u4)
	c.Assert(err, qt.IsNil)
	c.Assert(group.String(), qt.Equals, v4)
	_, err = domain.GroupIDFrom(uuid.Nil())
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)

	_, err = domain.IdempotencyKeyFrom(uuid.Nil())
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	k, err := domain.IdempotencyKeyFrom(uuid.MustParse(v7))
	c.Assert(err, qt.IsNil)
	c.Assert(k.String(), qt.Equals, v7)
}

func TestZeroIDs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var id domain.TaskID
	c.Assert(id.IsZero(), qt.IsTrue)
	c.Assert(id.String(), qt.Equals, "")
	c.Assert(id.UUID(), qt.Equals, uuid.Nil())
	var k domain.IdempotencyKey
	c.Assert(k.IsZero(), qt.IsTrue)
	c.Assert(k.String(), qt.Equals, "")
}

func TestIDRoundTrip(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		var u uuid.UUID
		copy(u[:], rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, "bytes"))
		u[6] = u[6]&0x0f | 0x40
		u[8] = u[8]&0x3f | 0x80
		if u == uuid.Nil() {
			t.Skip("nil UUID")
		}
		id, err := domain.TaskIDFrom(u)
		if err != nil {
			t.Fatalf("TaskIDFrom(%s): %v", u, err)
		}
		parsed, err := domain.ParseTaskID(id.String())
		if err != nil {
			t.Fatalf("ParseTaskID(%q): %v", id.String(), err)
		}
		if parsed != id {
			t.Fatalf("round trip changed %s to %s", id, parsed)
		}
	})
}

func FuzzParseTaskID(f *testing.F) {
	for _, s := range []string{v4, v7, strings.ToUpper(v4), "{" + v4 + "}", "", uuid.Nil().String()} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		id, err := domain.ParseTaskID(s)
		if err != nil {
			if !id.IsZero() {
				t.Fatalf("a failed parse of %q returned %s", s, id)
			}
			return
		}
		if id.String() != s {
			t.Fatalf("ParseTaskID(%q) accepted a non-canonical spelling of %s", s, id)
		}
		if u := id.UUID(); u[6]>>4 != 4 || u[8]&0xc0 != 0x80 {
			t.Fatalf("ParseTaskID(%q) accepted a UUID that is not version 4", s)
		}
	})
}
