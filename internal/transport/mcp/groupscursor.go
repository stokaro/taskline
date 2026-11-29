package mcp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// groupsCursorVersion names the form of a groups_list cursor. A cursor of
// another form is refused like any string the bridge did not write; so is
// a g1 cursor, which named its group without the group's place.
const groupsCursorVersion = "g2"

// placeBytes is how many bytes of the place hash a cursor carries: 64
// bits, written as 16 hex digits.
const placeBytes = 8

// groupsCursor is a position in the groups_list pages of one workspace:
// the group the next page follows and the place it had then. The bridge
// writes it and reads it back; the core never sees it. Its wire form
// follows the core's task cursor: a version, URL-safe base64, and only
// the exact spelling the bridge writes is accepted.
type groupsCursor struct {
	workspace string
	after     string
	// place is [placeOf] the after group when the cursor was written.
	place string
}

// String returns the opaque wire form. Agents must not parse it; the
// form may change with its version.
func (c groupsCursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(groupsCursorVersion + ":" + c.workspace + ":" + c.after + ":" + c.place))
}

// parseGroupsCursor reads the wire form that [groupsCursor.String]
// writes.
func parseGroupsCursor(s string) (groupsCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return groupsCursor{}, cursorNotIssued()
	}
	fields := strings.Split(string(raw), ":")
	if len(fields) != 4 || fields[0] != groupsCursorVersion {
		return groupsCursor{}, cursorNotIssued()
	}
	if _, err = domain.ParseWorkspaceID(fields[1]); err != nil {
		return groupsCursor{}, cursorNotIssued()
	}
	if _, err = domain.ParseGroupID(fields[2]); err != nil {
		return groupsCursor{}, cursorNotIssued()
	}
	place, err := hex.DecodeString(fields[3])
	if err != nil || len(place) != placeBytes {
		return groupsCursor{}, cursorNotIssued()
	}
	// The place is written back in lower case, so the comparison below
	// refuses upper-case hex digits, which the bridge never writes.
	c := groupsCursor{workspace: fields[1], after: fields[2], place: hex.EncodeToString(place)}
	if c.String() != s {
		return groupsCursor{}, cursorNotIssued()
	}
	return c, nil
}

// placeOf returns a short hash of where groups[i] stands in the list of
// groups.list: its parent, its parent's sort key and its own sort key.
// With the group's ID, which the cursor holds, they fix its place in the
// sidebar order, so a group that moved, or whose root group moved, has
// another place. So has a group whose siblings were respread, which only
// costs the agent a new start.
func placeOf(groups []ipc.Group, i int) string {
	g := &groups[i]
	// A root group has no parent to find; the list holds a subgroup's
	// root group before it.
	var parentKey string
	p := slices.IndexFunc(groups[:i], func(p ipc.Group) bool { return p.ID == g.ParentID })
	if p >= 0 {
		parentKey = groups[p].SortKey
	}
	sum := sha256.Sum256([]byte(g.ParentID + "\x00" + parentKey + "\x00" + g.SortKey))
	return hex.EncodeToString(sum[:placeBytes])
}

func cursorNotIssued() error {
	return invalid("cursor", "the cursor is not one groups_list issued; start the list again")
}
