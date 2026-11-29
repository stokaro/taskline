package application

import (
	"context"
	"slices"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// MaxEpochLength is the most code points of the epoch a position names.
// A feed's own epoch is 32 hexadecimal digits.
const MaxEpochLength = 64

// MaxPageChanges is the most change records one page of the change feed
// holds. A record takes at most 192 bytes on the wire, so a full page
// stays well inside the local protocol's page budget.
const MaxPageChanges = 2048

// ListChanges asks for the change feed of a workspace after a position.
// A client keeps the epoch and the next position of the last page it
// applied, and asks with both.
type ListChanges struct {
	Workspace domain.WorkspaceID
	// Epoch is the epoch of the page the position comes from; "" with a
	// position of 0 starts at the beginning. It has at most
	// [MaxEpochLength] code points.
	Epoch string
	// After is the next position of the last page the client applied; 0
	// starts at the beginning. The commit sequence of a command's result
	// is never a position: other commands may have committed before it,
	// and the client has not read their records.
	After int64
	// AfterIndex is the next index of that page: how many records of the
	// commit after After the client applied, when the page ended inside
	// that commit. Indexed reports that the client sends it, 0 included,
	// as a client does that can continue inside a commit.
	AfterIndex int
	Indexed    bool
	// Limit is the most commits to return; zero means [DefaultPageSize].
	Limit int
}

// ChangePage is one page of a workspace's change feed.
type ChangePage struct {
	// Epoch is the feed's epoch, which the client keeps with Next.
	Epoch string
	// Changes are the change records of the commits after the position
	// and up to Next, in sequence order and, within a commit, in the
	// order it recorded them.
	Changes []ChangeRecord
	// Next is the position to ask from next: the last commit the page
	// holds entirely.
	Next int64
	// NextIndex is the index to ask from next: the records of the commit
	// after Next that the page holds, when it ends inside that commit,
	// else 0.
	NextIndex int
	// More reports that records exist after the position of Next and
	// NextIndex.
	More bool
	// Reset reports that the feed cannot say what changed after the
	// position: the position belongs to another epoch, has no epoch and is
	// not 0 (the start), is below the feed's floor or is above its last
	// commit. The caller reads again everything it keeps and continues
	// from Next, the last commit, in this page's epoch.
	Reset bool
}

// ListChanges returns the change records of the commits after the
// position of q (docs/migrations-and-sync.md §7). A record names an
// entity and its revision; the caller reads the entity through the
// ordinary queries, which apply its permissions.
//
// A page holds at most [MaxPageChanges] records. It ends before the commit
// that would take it over, and splits only its first commit, when that
// commit alone has more records left: for a client that sends no index it
// fails instead, so such a client never asks again from the same position.
func (s *Service) ListChanges(ctx context.Context, actor Actor, q ListChanges) (ChangePage, error) {
	limit, invalid := checkListChanges(q)
	if invalid != nil {
		return ChangePage{}, invalid
	}
	var page ChangePage
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, err := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); err != nil {
			return err
		}
		feed, err := tx.ChangeFeed(ctx, q.Workspace)
		if err != nil {
			return err
		}
		if !feed.continues(q) {
			page = ChangePage{Epoch: feed.Epoch, Next: feed.Seq, Reset: true}
			return nil
		}
		// Every commit after the floor has a record, so the limit counts
		// sequences.
		through := min(q.After+int64(limit), feed.Seq)
		from := FeedPosition{Seq: q.After, Index: q.AfterIndex}
		// One record more than a page holds tells where the page ends.
		records, err := tx.Changes(ctx, q.Workspace, from, through, MaxPageChanges+1)
		if err != nil {
			return err
		}
		if !startsAt(records, from) {
			page = ChangePage{Epoch: feed.Epoch, Next: feed.Seq, Reset: true}
			return nil
		}
		page, err = pageOf(feed, q, through, records)
		return err
	})
	if err != nil {
		return ChangePage{}, err
	}
	return page, nil
}

// checkListChanges checks the members of q and returns the most commits
// a page holds.
func checkListChanges(q ListChanges) (int, error) {
	if q.Workspace.IsZero() {
		return 0, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	if utf8.RuneCountInString(q.Epoch) > MaxEpochLength {
		return 0, domain.Invalid("epoch", domain.ReasonTooLong, "the epoch must have at most 64 characters")
	}
	if q.After < 0 {
		return 0, domain.Invalid("after_seq", domain.ReasonInvalidValue, "the position must not be negative")
	}
	if q.AfterIndex < 0 {
		return 0, domain.Invalid("after_index", domain.ReasonInvalidValue, "the index must not be negative")
	}
	return pageLimit(q.Limit)
}

// startsAt reports whether records, read after from, start where from
// points: with an index, at the record of that index in the commit after
// from.Seq. An index past the end of that commit is not one a page gave.
func startsAt(records []ChangeRecord, from FeedPosition) bool {
	if from.Index == 0 {
		return true
	}
	return len(records) > 0 && records[0].Ordinal == from.Index
}

// pageOf ends a page of the records read after the position of q, through
// the commit through, at [MaxPageChanges] records.
func pageOf(feed Feed, q ListChanges, through int64, records []ChangeRecord) (ChangePage, error) {
	page := ChangePage{Epoch: feed.Epoch, Changes: records, Next: through, More: through < feed.Seq}
	if len(records) <= MaxPageChanges {
		return page, nil
	}
	// The commit of the first record left out does not fit: the page ends
	// before it, or inside it when it is the page's first commit.
	left := records[MaxPageChanges]
	start := slices.IndexFunc(records, func(r ChangeRecord) bool { return r.Seq == left.Seq })
	page.More = true
	if start > 0 {
		page.Changes, page.Next = records[:start], records[start-1].Seq
		return page, nil
	}
	if !q.Indexed {
		return ChangePage{}, domain.Invalid("after_index", domain.ReasonRequired,
			"this commit is larger than one page; this client must send after_index")
	}
	page.Changes, page.Next, page.NextIndex = records[:MaxPageChanges], q.After, left.Ordinal
	return page, nil
}

// continues reports whether the feed can list the records after the
// position of q: the position is in the feed's epoch, or is the beginning
// without one, and lies between the floor and the last commit; with an
// index, a commit follows it.
func (f Feed) continues(q ListChanges) bool {
	sameEpoch := q.Epoch == f.Epoch || q.Epoch == "" && q.After == 0 && q.AfterIndex == 0
	inside := q.AfterIndex == 0 || q.After < f.Seq
	return sameEpoch && inside && q.After >= f.Floor && q.After <= f.Seq
}
