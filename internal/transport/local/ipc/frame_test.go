package ipc_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// frameOf returns the size of the frame that answers a request with
// result: the response with the longest request ID a client may send and
// its newline.
func frameOf(c *qt.C, result any) int {
	c.Helper()
	b, err := json.Marshal(result, json.Deterministic(true))
	c.Assert(err, qt.IsNil)
	f, err := json.Marshal(ipc.Response{JSONRPC: "2.0", ID: jsontext.Value(`"` + strings.Repeat("9", 64) + `"`), Result: b},
		json.Deterministic(true))
	c.Assert(err, qt.IsNil)
	return len(f) + 1
}

// TestFullListsFitOneFrame fills groups.list and organizations.list to the
// workspace's limits, every member at its largest: the longest IDs and
// revisions, the latest times, and names of 200 characters that each take
// the most bytes on the wire. A full list answers in one frame with room
// to spare, so the lists need no pages on the socket: the largest, 500
// groups named with 4-byte emoji, takes 767,612 bytes, 73% of
// [ipc.MaxFrameSize]. A member added to a group or an organization moves
// that number, and this test says when it leaves less than a quarter of
// the frame free.
func TestFullListsFitOneFrame(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const id = "ffffffff-ffff-4fff-bfff-ffffffffffff"
	ts := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	largest := 0
	for _, char := range []string{"\U0001F600", `"`, `\`, "<", "\u4e2d"} {
		name := strings.Repeat(char, domain.MaxNameLength)
		normalized, err := domain.NormalizeName(name)
		c.Assert(err, qt.IsNil)
		c.Assert(normalized, qt.Equals, name)
		var groups ipc.ListGroupsResult
		for range domain.MaxGroups {
			groups.Groups = append(groups.Groups, ipc.Group{
				ID: id, WorkspaceID: id, Revision: 1<<63 - 1, ParentID: id, Name: name, SortKey: strings.Repeat("z", 128),
				OrganizationID: id, EffectiveOrganizationID: id, CreatedAt: ts, CreatedBy: id, UpdatedAt: ts, UpdatedBy: id,
				ArchivedAt: ts, DeletedAt: ts,
			})
		}
		var orgs ipc.ListOrganizationsResult
		for range domain.MaxOrganizations {
			orgs.Organizations = append(orgs.Organizations, ipc.Organization{
				ID: id, WorkspaceID: id, Revision: 1<<63 - 1, Name: name, CreatedAt: ts, CreatedBy: id, UpdatedAt: ts, UpdatedBy: id,
			})
		}
		largest = max(largest, frameOf(c, groups), frameOf(c, orgs))
	}
	c.Assert(largest <= 3*ipc.MaxFrameSize/4, qt.IsTrue, qt.Commentf("largest frame %d bytes of %d", largest, ipc.MaxFrameSize))
}

// TestAMaximalMutationResultFitsInAFrame fills a mutation result to its
// limits: application.MaxAffected entries with the longest ID and
// revision, of kind group, the longest kind a command touches in bulk (a
// command touches one organization at most), and either the largest task,
// every text at its limit in 4-byte characters, or, for a replay whose
// result was pruned, a refetch list of the same length. The cap on
// affected keeps the largest result, the pruned replay at 765,255 bytes,
// under three quarters of [ipc.MaxFrameSize]; it is what lets
// groups.delete answer in one frame for a group of any size, and this
// test fixes it.
func TestAMaximalMutationResultFitsInAFrame(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const id = "ffffffff-ffff-4fff-bfff-ffffffffffff"
	ts := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	wide := func(n int) string { return strings.Repeat("\U0001F600", n) }
	task := ipc.Task{
		ID: id, WorkspaceID: id, Revision: 1<<63 - 1, Title: wide(domain.MaxTitleLength), Excerpt: wide(domain.MaxExcerptLength),
		Status: "in_progress", Urgency: "urgent", Pinned: true,
		Deadline:  ipc.Deadline{Kind: "datetime", At: ts, TimeZone: strings.Repeat("Z", domain.MaxZoneName)},
		OverdueAt: ts, CreatedAt: ts, CreatedBy: id, UpdatedAt: ts, UpdatedBy: id, CompletedAt: ts, CanceledAt: ts,
		ArchivedAt: ts, DeletedAt: ts, ActivationSeq: 1<<63 - 1, GroupID: id, SortKey: strings.Repeat("z", domain.MaxSortKeyLength),
		OrganizationAssignment: "explicit", OrganizationID: id, EffectiveOrganizationID: id,
		Details: wide(domain.MaxDetailsLength), ResumeNote: wide(domain.MaxResumeNoteLength), ResumeUpdatedAt: ts,
	}
	full := ipc.MutationResult{
		Outcome: "already_applied", Replayed: true, Command: ipc.MethodGroupsDelete, CommitSeq: 1<<63 - 1, Task: &task,
		AffectedTruncated: true,
	}
	for range application.MaxAffected {
		full.Affected = append(full.Affected, ipc.Affected{Kind: "group", ID: id, Revision: 1<<63 - 1})
	}
	pruned := full
	pruned.Task = nil
	for range application.MaxAffected {
		pruned.Refetch = append(pruned.Refetch, ipc.Ref{Kind: "group", ID: id})
	}
	largest := max(frameOf(c, full), frameOf(c, pruned))
	c.Logf("the largest mutation result takes %d bytes", largest)
	c.Assert(largest <= 3*ipc.MaxFrameSize/4, qt.IsTrue, qt.Commentf("largest frame %d bytes of %d", largest, ipc.MaxFrameSize))
}

// TestAMaximalTaskReadFitsInAFrame fills tasks.get to its limits: the
// largest task, domain.MaxTaskLinks links with every member set, whose
// targets take twice their bytes on the wire and whose labels are 4-byte
// characters, and
// domain.MaxTaskContacts contacts with such names. It also fills
// contacts.list to domain.MaxContacts. Both answer in one frame with a
// quarter of it free, which is what the caps on contacts and links are
// for (docs/data-model.md §6).
func TestAMaximalTaskReadFitsInAFrame(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const id = "ffffffff-ffff-4fff-bfff-ffffffffffff"
	ts := time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
	wide := func(n int) string { return strings.Repeat("\U0001F600", n) }
	detail := ipc.TaskDetail{
		ID: id, WorkspaceID: id, Revision: 1<<63 - 1, Title: wide(domain.MaxTitleLength), Excerpt: wide(domain.MaxExcerptLength),
		Status: "in_progress", Urgency: "urgent", Pinned: true,
		Deadline:  ipc.Deadline{Kind: "datetime", At: ts, TimeZone: strings.Repeat("Z", domain.MaxZoneName)},
		OverdueAt: ts, CreatedAt: ts, CreatedBy: id, UpdatedAt: ts, UpdatedBy: id, CompletedAt: ts, CanceledAt: ts,
		ArchivedAt: ts, DeletedAt: ts, ActivationSeq: 1<<63 - 1, GroupID: id, SortKey: strings.Repeat("z", domain.MaxSortKeyLength),
		OrganizationAssignment: "explicit", OrganizationID: id, EffectiveOrganizationID: id,
		Details:       wide(domain.MaxDetailsLength),
		OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "organization", OrganizationID: id}, {Scope: "unknown"}}},
	}
	for range domain.MaxTaskLinks {
		detail.Links = append(detail.Links, ipc.TaskLink{
			ID: id, Kind: "source_reference", Target: strings.Repeat(`"`, domain.MaxLinkTargetLength),
			Label: wide(domain.MaxLinkLabelLength), SourceOriginID: id, TargetDeleted: true, CreatedAt: ts, UpdatedAt: ts,
		})
	}
	for range domain.MaxTaskContacts {
		detail.Contacts = append(detail.Contacts, ipc.TaskContact{
			ID: id, ContactID: id, DisplayName: wide(domain.MaxNameLength), Role: "collaborator",
		})
	}
	var contacts ipc.ListContactsResult
	for range domain.MaxContacts {
		contacts.Contacts = append(contacts.Contacts, ipc.ContactSummary{ID: id, Revision: 1<<63 - 1, DisplayName: wide(domain.MaxNameLength)})
	}
	largest := max(frameOf(c, detail), frameOf(c, contacts))
	c.Logf("the largest task read or contact list takes %d bytes", largest)
	c.Assert(largest <= 3*ipc.MaxFrameSize/4, qt.IsTrue, qt.Commentf("largest frame %d bytes of %d", largest, ipc.MaxFrameSize))
}
