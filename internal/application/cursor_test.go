package application_test

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const cursorTaskID = "0c7d3b4e-1f2a-4b5c-8d6e-7f8091a2b3c4"

// workingKey is the list key of the working list in creation order
// without a status filter or a group: the first four bytes, in hex, of
// the SHA-256 of "working", "created", "false", "" and "false" joined by
// NUL bytes. It is pinned, so a change of the key is a deliberate change
// of the cursor format.
const workingKey = "218ce9f3"

// inboxManualKey is the list key of Inbox in manual order, made the same
// way from "working", "manual", "true", "" and "false".
const inboxManualKey = "7b5e299c"

func encode(raw string) string { return base64.RawURLEncoding.EncodeToString([]byte(raw)) }

func taskAt(c *qt.C, at time.Time) domain.Task {
	c.Helper()
	id, err := domain.ParseTaskID(cursorTaskID)
	c.Assert(err, qt.IsNil)
	ws, err := domain.ParseWorkspaceID("1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d")
	c.Assert(err, qt.IsNil)
	by, err := domain.ParsePrincipalID("2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e")
	c.Assert(err, qt.IsNil)
	task, err := domain.CreateTask(domain.NewTask{ID: id, WorkspaceID: ws, Title: "x", At: at, By: by})
	c.Assert(err, qt.IsNil)
	return task
}

func TestCursorRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	at := time.Date(2026, 11, 26, 8, 0, 0, 123456000, time.UTC)
	cur := application.ListTasks{}.CursorAfter(taskAt(c, at))
	c.Assert(cur.IsZero(), qt.IsFalse)
	c.Assert(cur.At(), qt.Equals, at)
	c.Assert(cur.TaskID().String(), qt.Equals, cursorTaskID)
	c.Assert(cur.Manual(), qt.IsFalse)
	c.Assert(cur.String(), qt.Equals, encode("3:c:"+"1795680000123456"+":"+cursorTaskID+":"+workingKey))

	back, err := application.ParseCursor(cur.String())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, cur)

	var zero application.Cursor
	c.Assert(zero.IsZero(), qt.IsTrue)
	c.Assert(zero.String(), qt.Equals, "")
}

// TestManualCursorRoundTrip pins a position in manual order: the sort key
// in place of the creation time.
func TestManualCursorRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	task := taskAt(c, time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC))
	cur := application.ListTasks{Inbox: true, Order: application.OrderManual}.CursorAfter(task)
	c.Assert(cur.Manual(), qt.IsTrue)
	c.Assert(cur.Key(), qt.Equals, task.SortKey())
	c.Assert(cur.At().IsZero(), qt.IsTrue)
	c.Assert(cur.String(), qt.Equals, encode("3:m:"+string(task.SortKey())+":"+cursorTaskID+":"+inboxManualKey))

	back, err := application.ParseCursor(cur.String())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, cur)
}

func TestCursorBeforeTheEpoch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	cur := application.ListTasks{}.CursorAfter(taskAt(c, time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC)))
	back, err := application.ParseCursor(cur.String())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, cur)
}

func TestParseCursorRejects(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in string }{
		{"empty", ""},
		{"not base64", "!!!"},
		// 52 bytes, so the padded form ends in two pad characters.
		{"padded base64", base64.URLEncoding.EncodeToString([]byte("3:c:15:" + cursorTaskID + ":" + workingKey))},
		{"standard alphabet", base64.StdEncoding.EncodeToString([]byte("3:c:5:" + cursorTaskID + ":" + workingKey + "??>"))},
		{"version 1", encode("1:5:" + cursorTaskID)},
		{"version 1 with a list", encode("1:5:" + cursorTaskID + ":" + workingKey)},
		{"version 2", encode("2:5:" + cursorTaskID + ":" + workingKey)},
		{"version 2 with an order", encode("2:c:5:" + cursorTaskID + ":" + workingKey)},
		{"unknown version", encode("4:c:5:" + cursorTaskID + ":" + workingKey)},
		{"no separator", encode("3")},
		{"one separator", encode("3:c")},
		{"no ID", encode("3:c:5")},
		{"no list", encode("3:c:5:" + cursorTaskID)},
		{"no order", encode("3:5:" + cursorTaskID + ":" + workingKey)},
		{"unknown order", encode("3:x:5:" + cursorTaskID + ":" + workingKey)},
		{"uppercase order", encode("3:C:5:" + cursorTaskID + ":" + workingKey)},
		{"bad number", encode("3:c:five:" + cursorTaskID + ":" + workingKey)},
		{"leading plus", encode("3:c:+5:" + cursorTaskID + ":" + workingKey)},
		{"leading zero", encode("3:c:05:" + cursorTaskID + ":" + workingKey)},
		{"overflow", encode("3:c:99999999999999999999:" + cursorTaskID + ":" + workingKey)},
		{"empty key", encode("3:m::" + cursorTaskID + ":" + workingKey)},
		{"key ends in zero", encode("3:m:V0:" + cursorTaskID + ":" + workingKey)},
		{"key with a dash", encode("3:m:V-V:" + cursorTaskID + ":" + workingKey)},
		{"long key", encode("3:m:" + strings.Repeat("V", 129) + ":" + cursorTaskID + ":" + workingKey)},
		{"time in manual order", encode("3:m:5:" + cursorTaskID + ":" + workingKey + "x")},
		{"bad ID", encode("3:c:5:not-a-uuid:" + workingKey)},
		{"uppercase ID", encode("3:c:5:0C7D3B4E-1F2A-4B5C-8D6E-7F8091A2B3C4:" + workingKey)},
		{"short list", encode("3:c:5:" + cursorTaskID + ":" + workingKey[1:])},
		{"long list", encode("3:c:5:" + cursorTaskID + ":" + workingKey + "0")},
		{"uppercase list", encode("3:c:5:" + cursorTaskID + ":218CE9F3")},
		{"list not hex", encode("3:c:5:" + cursorTaskID + ":218ce9fg")},
		{"trailing data", encode("3:c:5:" + cursorTaskID + ":" + workingKey + ":x")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			cur, err := application.ParseCursor(tc.in)
			c.Assert(err, qt.ErrorIs, application.ErrInvalidCursor)
			c.Assert(err, qt.ErrorMatches, "the cursor is not one this server issued; start the list again")
			c.Assert(cur.IsZero(), qt.IsTrue)
		})
	}
}

func FuzzParseCursor(f *testing.F) {
	f.Add(encode("3:c:1795680000123456:" + cursorTaskID + ":" + workingKey))
	f.Add(encode("3:c:-5:" + cursorTaskID + ":" + workingKey))
	f.Add(encode("3:m:a0V:" + cursorTaskID + ":" + inboxManualKey))
	f.Add(encode("2:1795680000123456:" + cursorTaskID + ":" + workingKey))
	f.Add(encode("1:1795680000123456:" + cursorTaskID))
	f.Add("")
	f.Add("AAAA")
	f.Fuzz(func(t *testing.T, s string) {
		cur, err := application.ParseCursor(s)
		if err != nil {
			if !cur.IsZero() {
				t.Fatalf("a failed parse of %q returned a position", s)
			}
			return
		}
		if cur.String() != s {
			t.Fatalf("ParseCursor(%q) accepted a spelling String does not produce: %q", s, cur.String())
		}
		if cur.At().Location() != time.UTC {
			t.Fatalf("ParseCursor(%q) returned a non-UTC time", s)
		}
	})
}

// TestCursorsAreBoundToTheirList issues a cursor at one task for every
// list: each visibility with each set of statuses. Every list has a cursor
// of its own, and the order of the statuses and an empty visibility, which
// means the working list, do not change it.
func TestCursorsAreBoundToTheirList(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	task := taskAt(c, time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC))
	statuses := domain.Statuses()
	seen := map[string]string{}
	for _, v := range []domain.Visibility{domain.VisibilityWorking, domain.VisibilityArchived, domain.VisibilityDeleted} {
		for set := range 1 << len(statuses) {
			var picked []domain.Status
			for i, s := range statuses {
				if set&(1<<i) != 0 {
					picked = append(picked, s)
				}
			}
			name := fmt.Sprint(v, picked)
			cur := application.ListTasks{Visibility: v, Statuses: picked}.CursorAfter(task).String()
			if prior, ok := seen[cur]; ok {
				c.Fatalf("%s and %s share the cursor %s", prior, name, cur)
			}
			seen[cur] = name
			back, err := application.ParseCursor(cur)
			c.Assert(err, qt.IsNil, qt.Commentf("%s", name))
			c.Assert(back.String(), qt.Equals, cur)

			reversed := slices.Clone(picked)
			slices.Reverse(reversed)
			c.Assert(application.ListTasks{Visibility: v, Statuses: reversed}.CursorAfter(task).String(), qt.Equals, cur,
				qt.Commentf("%s in another order", name))
		}
	}
	c.Assert(seen, qt.HasLen, 3<<len(statuses))
	c.Assert(application.ListTasks{}.CursorAfter(task), qt.Equals,
		application.ListTasks{Visibility: domain.VisibilityWorking}.CursorAfter(task))
	c.Assert(application.ListTasks{}.CursorAfter(task), qt.Equals,
		application.ListTasks{Order: application.OrderCreated}.CursorAfter(task), qt.Commentf("creation order is the default"))
}

// TestCursorsAreBoundToTheirPlace issues a cursor at one task for each
// place and order a list can have: every one is its own list.
func TestCursorsAreBoundToTheirPlace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	task := taskAt(c, time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC))
	group, err := domain.ParseGroupID("3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f")
	c.Assert(err, qt.IsNil)
	other, err := domain.ParseGroupID("4d5e6f7a-8b9c-4d0e-9f1a-2b3c4d5e6f7a")
	c.Assert(err, qt.IsNil)
	lists := map[string]application.ListTasks{
		"workspace":           {},
		"inbox":               {Inbox: true},
		"inbox manual":        {Inbox: true, Order: application.OrderManual},
		"group":               {Group: group},
		"group manual":        {Group: group, Order: application.OrderManual},
		"group and subgroups": {Group: group, Subgroups: true},
		"other group":         {Group: other},
		"other group manual":  {Group: other, Order: application.OrderManual},
	}
	seen := map[string]string{}
	for name, q := range lists {
		cur := q.CursorAfter(task).String()
		if prior, ok := seen[cur]; ok {
			c.Fatalf("%s and %s share the cursor %s", prior, name, cur)
		}
		seen[cur] = name
	}
}
