package gmail

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// A fixed upper history ID bounds a scan even while new mail arrives.
// Offset is used when one history record describes more than one page of
// messages. The next part must still name the same record.
type historyCursor struct {
	Label   string `json:"label"`
	Mode    string `json:"mode"`
	Base    uint64 `json:"base"`
	Through uint64 `json:"through,omitzero"`
	Page    string `json:"page,omitzero"`
	Record  uint64 `json:"record,omitzero"`
	Offset  int    `json:"offset,omitzero"`
}

const (
	cursorListing = "listing"
	cursorHistory = "history"
)

func labelID(resource string) string {
	label, found := strings.CutPrefix(resource, "label-id:")
	if !found {
		return ""
	}
	return label
}

func (a *Adapter) delta(
	ctx context.Context, token contract.Secret, req contract.Request, profileHistory string,
) (contract.Page, error) {
	latest := historyNumber(profileHistory)
	if latest == 0 {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("the Gmail profile has no valid mailbox history ID"))
	}
	label := labelID(req.Source.Resource)
	cursor, err := decodeHistoryCursor(req.Cursor, label, latest)
	if err != nil {
		return contract.Page{}, err
	}
	if cursor.Mode == cursorListing {
		return a.bootstrapLabel(ctx, token, req, cursor)
	}
	return a.readHistory(ctx, token, req, cursor)
}

func historyNumber(value string) uint64 {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || strconv.FormatUint(n, 10) != value {
		return 0
	}
	return n
}

func decodeHistoryCursor(raw contract.Cursor, label string, latest uint64) (historyCursor, error) {
	if raw == "" {
		return historyCursor{Label: label, Mode: cursorListing, Base: latest}, nil
	}
	var c historyCursor
	if err := json.Unmarshal([]byte(raw), &c, json.RejectUnknownMembers(true)); err != nil || c.Label != label ||
		!c.valid() || c.Base > latest || c.Through > latest {
		return historyCursor{}, contract.Fail(contract.ClassCursorExpired, errors.New("the Gmail label position is no longer valid"))
	}
	if c.Mode == cursorHistory && c.Through == 0 {
		c.Through = latest
	}
	return c, nil
}

func (c historyCursor) valid() bool {
	if c.Base == 0 || c.Offset < 0 || (c.Offset == 0) != (c.Record == 0) {
		return false
	}
	switch c.Mode {
	case cursorListing:
		return c.Page != "" && c.Through == 0 && c.Record == 0
	case cursorHistory:
		if c.Through == 0 {
			return c.Page == "" && c.Record == 0
		}
		return c.Through >= c.Base && (c.Record == 0 || c.Base < c.Record && c.Record <= c.Through)
	default:
		return false
	}
}

func (a *Adapter) bootstrapLabel(
	ctx context.Context, token contract.Secret, req contract.Request, cursor historyCursor,
) (contract.Page, error) {
	query := url.Values{
		"labelIds": {cursor.Label}, maxResults: {strconv.Itoa(req.Limit)}, "includeSpamTrash": {"true"},
	}
	if !req.Since.IsZero() {
		query.Set("q", "after:"+strconv.FormatInt(req.Since.Unix()-1, 10))
	}
	if cursor.Page != "" {
		query.Set("pageToken", cursor.Page)
	}
	// The history anchor predates the first listing page. Later messages
	// may appear here and in the first incremental read and are deduplicated
	// using their source version.
	req.Cursor = contract.Cursor(cursor.Page)
	page, err := a.messages(ctx, token, req, query, cursor.Label)
	if err != nil {
		return contract.Page{}, err
	}
	if page.More {
		cursor.Page = string(page.Next)
	} else {
		cursor.Mode, cursor.Page = cursorHistory, ""
	}
	return historyPosition(page, cursor)
}

func historyPosition(page contract.Page, c historyCursor) (contract.Page, error) {
	next, err := json.Marshal(c)
	if err != nil || len(next) > contract.MaxCursorLength {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("the Gmail continuation is too large"))
	}
	page.Next = contract.Cursor(next)
	return page, nil
}

type historyListing struct {
	Records []historyRecord `json:"history"`
	Next    string          `json:"nextPageToken"`
	Latest  string          `json:"historyId"`
}

type historyMessage struct {
	Message messageRef `json:"message"`
	Labels  []string   `json:"labelIds"`
}

type historyRecord struct {
	ID            string           `json:"id"`
	Added         []historyMessage `json:"messagesAdded"`
	Deleted       []historyMessage `json:"messagesDeleted"`
	LabelsAdded   []historyMessage `json:"labelsAdded"`
	LabelsRemoved []historyMessage `json:"labelsRemoved"`
}

func (a *Adapter) readHistory(
	ctx context.Context, token contract.Secret, req contract.Request, cursor historyCursor,
) (contract.Page, error) {
	page := contract.Page{Usage: contract.Usage{
		Requests: 1, InputTokens: contract.Exactly(0), OutputTokens: contract.Exactly(0),
	}}
	if cursor.Through == cursor.Base {
		return completedHistory(page, cursor)
	}
	listed, err := a.historyRecord(ctx, token, cursor)
	if err != nil {
		return contract.Page{}, err
	}
	page.Usage.Requests++
	if len(listed.Records) == 0 {
		if cursor.Offset != 0 {
			return contract.Page{}, expiredHistoryPage()
		}
		return nextHistory(page, cursor, listed.Next)
	}
	record := &listed.Records[0]
	id := historyNumber(record.ID)
	if id <= cursor.Base || cursor.Record != 0 && cursor.Record != id {
		return contract.Page{}, expiredHistoryPage()
	}
	if id > cursor.Through {
		return completedHistory(page, cursor)
	}
	return a.collectHistory(ctx, token, req, cursor, page, record, listed.Next)
}

func (a *Adapter) historyRecord(ctx context.Context, token contract.Secret, cursor historyCursor) (historyListing, error) {
	query := url.Values{"labelId": {cursor.Label}, "startHistoryId": {strconv.FormatUint(cursor.Base, 10)}, maxResults: {"1"}}
	if cursor.Page != "" {
		query.Set("pageToken", cursor.Page)
	}
	var listed historyListing
	if err := a.get(ctx, token, myMailbox+"/history", query, &listed); err != nil {
		if errors.Is(err, errMissing) || cursor.Page != "" && errors.Is(err, errInvalidPage) {
			return historyListing{}, expiredHistoryPage()
		}
		return historyListing{}, err
	}
	if len(listed.Records) > 1 || listed.Next != "" && listed.Next == cursor.Page {
		return historyListing{}, contract.Fail(contract.ClassMalformed, errors.New("invalid Gmail history page"))
	}
	if historyNumber(listed.Latest) < cursor.Through {
		return historyListing{}, contract.Fail(contract.ClassTransient, errors.New("the Gmail history has not reached the mailbox checkpoint"))
	}
	return listed, nil
}

func expiredHistoryPage() error {
	return contract.Fail(contract.ClassCursorExpired, errors.New("the Gmail history position expired or changed"))
}

func completedHistory(page contract.Page, cursor historyCursor) (contract.Page, error) {
	return historyPosition(page, historyCursor{Label: cursor.Label, Mode: cursorHistory, Base: cursor.Through})
}

func nextHistory(page contract.Page, cursor historyCursor, next string) (contract.Page, error) {
	if next == "" {
		return completedHistory(page, cursor)
	}
	cursor.Page, cursor.Record, cursor.Offset = next, 0, 0
	page.More = true
	return historyPosition(page, cursor)
}

type labelChange struct {
	Ref     messageRef
	Removed bool
	Deleted bool
}

// A history record may mention the same message in several lists. Check
// identity before merging them by ID, even across a page boundary.
func (r *historyRecord) messageThreads() (map[string]string, bool) {
	threads := map[string]string{}
	for _, list := range [][]historyMessage{r.Added, r.LabelsAdded, r.LabelsRemoved, r.Deleted} {
		for _, change := range list {
			ref := change.Message
			if ref.ID == "" || ref.Thread == "" {
				continue
			}
			if prev := threads[ref.ID]; prev != "" && prev != ref.Thread {
				return nil, false
			}
			threads[ref.ID] = ref.Thread
		}
	}
	return threads, true
}

func (r *historyRecord) changes(label string) []labelChange {
	byID := map[string]labelChange{}
	for _, removal := range r.LabelsRemoved {
		if slices.Contains(removal.Labels, label) {
			byID[removal.Message.ID] = labelChange{Ref: removal.Message, Removed: true}
		}
	}
	for _, addition := range r.Added {
		byID[addition.Message.ID] = labelChange{Ref: addition.Message}
	}
	for _, addition := range r.LabelsAdded {
		if slices.Contains(addition.Labels, label) {
			byID[addition.Message.ID] = labelChange{Ref: addition.Message}
		}
	}
	for _, deletion := range r.Deleted {
		byID[deletion.Message.ID] = labelChange{Ref: deletion.Message, Deleted: true}
	}
	changes := slices.Collect(maps.Values(byID))
	slices.SortFunc(changes, func(a, b labelChange) int { return cmp.Compare(a.Ref.ID, b.Ref.ID) })
	return changes
}

func (a *Adapter) collectHistory(
	ctx context.Context, token contract.Secret, req contract.Request, cursor historyCursor, page contract.Page,
	record *historyRecord, next string,
) (contract.Page, error) {
	threads, ok := record.messageThreads()
	if !ok {
		return contract.Page{}, contract.Fail(contract.ClassMalformed, errors.New("conflicting Gmail threads in one history record"))
	}
	changes := record.changes(cursor.Label)
	if cursor.Offset > len(changes) {
		return contract.Page{}, expiredHistoryPage()
	}
	end := min(cursor.Offset+req.Limit, len(changes))
	// A newly applied label can make an older message relevant.
	req.Since = time.Time{}
	for i := cursor.Offset; i < end; i++ {
		// A later label addition can omit a thread already identified
		// by the message addition in the same record.
		changes[i].Ref.Thread = threads[changes[i].Ref.ID]
		if err := a.collectChange(ctx, token, req, cursor.Label, record.ID, changes[i], &page); err != nil {
			return contract.Page{}, err
		}
	}
	if end < len(changes) {
		cursor.Record, cursor.Offset = historyNumber(record.ID), end
		page.More = true
		return historyPosition(page, cursor)
	}
	return nextHistory(page, cursor, next)
}

func (a *Adapter) collectChange(
	ctx context.Context, token contract.Secret, req contract.Request, label, historyID string, change labelChange, out *contract.Page,
) error {
	if !validID(change.Ref.ID) {
		out.Skipped = append(out.Skipped, contract.Skipped{})
		return nil
	}
	if change.Deleted {
		out.Items = append(out.Items, contract.Item{
			ExternalID: change.Ref.ID, Version: "history-" + historyID, Deleted: true, UpdatedAt: req.Until,
		})
		return nil
	}
	if change.Removed {
		// Leaving a label is a coverage hole. It does not prove deletion.
		out.Skipped = append(out.Skipped, contract.Skipped{ExternalID: change.Ref.ID})
		return nil
	}
	return a.collectMessage(ctx, token, req, &change.Ref, label, out)
}
