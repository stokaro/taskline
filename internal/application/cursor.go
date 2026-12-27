package application

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// ErrInvalidCursor classifies a cursor string this build did not produce.
var ErrInvalidCursor = errx.NewSentinel("invalid cursor")

// cursorVersion 3 carries the order of its list and, in manual order, a
// sort key. Version 2 cursors bound a list without its group or order,
// and version 1 cursors no list at all; both are refused like any other
// string this build did not produce, and a client starts its list again.
const cursorVersion = "3"

// listKeyLen is the length of the list key in hex digits. Four bytes tell
// the lists apart that the visibilities, status sets, groups and orders
// make.
const listKeyLen = 8

// Positions of the two orders in a cursor string.
const (
	positionCreated = "c"
	positionManual  = "m"
)

// Cursor is a position in one list of tasks: creation time, then task ID,
// or in manual order the sort key, then task ID. The zero Cursor is the
// start of a list. Keyset positions stay valid while tasks are added,
// unlike offsets. A cursor remembers the list that issued it, its
// visibility, status filter, group or Inbox and order, and
// [Service.ListTasks] refuses it for any other list: a position in the
// archived list means nothing in the working list.
type Cursor struct {
	manual bool
	at     time.Time
	key    domain.SortKey
	id     domain.TaskID
	list   string
}

// CursorAfter returns the position just after t in the list q asks for.
func (q ListTasks) CursorAfter(t domain.Task) Cursor {
	c := Cursor{manual: q.Order == OrderManual, id: t.ID(), list: listKey(q)}
	if c.manual {
		c.key = t.SortKey()
	} else {
		c.at = t.Record().CreatedAt
	}
	return c
}

// listKey is a short hash of a list: its visibility, the working list when
// it is empty, its statuses in sorted order, so the order a caller lists
// them in does not matter, Inbox or its group with or without subgroups,
// and its order, creation when it is empty.
func listKey(q ListTasks) string {
	v, order := q.Visibility, q.Order
	if v == "" {
		v = domain.VisibilityWorking
	}
	if order == "" {
		order = OrderCreated
	}
	parts := []string{string(v), string(order), strconv.FormatBool(q.Inbox), q.Group.String(), strconv.FormatBool(q.Subgroups)}
	if q.SnoozedOnly {
		parts = append(parts, "snoozed-only")
	}
	for _, s := range slices.Sorted(slices.Values(q.Statuses)) {
		parts = append(parts, string(s))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:listKeyLen/2])
}

// IsZero reports whether c is the start of a list.
func (c Cursor) IsZero() bool { return c.id.IsZero() }

// Manual reports whether c is a position in manual order.
func (c Cursor) Manual() bool { return c.manual }

// At returns the creation time of the task the position follows, in a
// list in creation order.
func (c Cursor) At() time.Time { return c.at }

// Key returns the sort key of the task the position follows, in a list in
// manual order.
func (c Cursor) Key() domain.SortKey { return c.key }

// TaskID returns the ID of the task the position follows.
func (c Cursor) TaskID() domain.TaskID { return c.id }

// String returns the opaque form of c for a client; the zero Cursor is
// the empty string.
func (c Cursor) String() string {
	if c.IsZero() {
		return ""
	}
	position := positionCreated + ":" + strconv.FormatInt(c.at.UnixMicro(), 10)
	if c.manual {
		position = positionManual + ":" + string(c.key)
	}
	raw := cursorVersion + ":" + position + ":" + c.id.String() + ":" + c.list
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// ParseCursor reads a cursor string that [Cursor.String] produced. Any
// other string, a cursor of an earlier version included, is refused with
// [ErrInvalidCursor].
func ParseCursor(s string) (Cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, invalidCursor()
	}
	fields := strings.Split(string(raw), ":")
	if len(fields) != 5 || fields[0] != cursorVersion {
		return Cursor{}, invalidCursor()
	}
	var c Cursor
	if fields[1] == positionManual {
		if c.key, err = domain.ParseSortKey(fields[2]); err != nil {
			return Cursor{}, invalidCursor()
		}
		c.manual = true
	} else {
		var n int64
		if n, err = strconv.ParseInt(fields[2], 10, 64); err != nil {
			return Cursor{}, invalidCursor()
		}
		c.at = time.UnixMicro(n).UTC()
	}
	if c.id, err = domain.ParseTaskID(fields[3]); err != nil {
		return Cursor{}, invalidCursor()
	}
	c.list = fields[4]
	if len(c.list) != listKeyLen || strings.Trim(c.list, "0123456789abcdef") != "" {
		return Cursor{}, invalidCursor()
	}
	// A string that does not read back to itself, such as a created
	// position spelled with a sign, was not produced here.
	if c.String() != s {
		return Cursor{}, invalidCursor()
	}
	return c, nil
}

func invalidCursor() error {
	return errx.Classify(errors.New("the cursor is not one this server issued; start the list again"), ErrInvalidCursor)
}

// checkCursor refuses a cursor that another list issued.
func checkCursor(after Cursor, q ListTasks) error {
	if after.IsZero() || after.list == listKey(q) {
		return nil
	}
	return domain.Invalid("cursor", domain.ReasonInvalidValue,
		"the cursor belongs to a list with another scope, filter, group or order; start the list again")
}
