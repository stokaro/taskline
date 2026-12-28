package gmail

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const planningLabel = "Label_42"

func labelRequest(t *testing.T) contract.Request {
	t.Helper()
	query := readRequest(t)
	query.Source.Resource = "label-id:" + planningLabel
	query.Access.Capability = domain.CapabilityDelta
	query.Limit = 2
	return query
}

func checkLabelPage(t *testing.T, adapter *Adapter, query contract.Request) (contract.Page, contract.Checked) {
	t.Helper()
	page, err := adapter.read(t.Context(), query)
	qt.Assert(t, err, qt.IsNil)
	checked, err := contract.Check(adapter.URLPrefixes(query.Source), query, page)
	qt.Assert(t, err, qt.IsNil)
	return page, checked
}

func TestGmailStaysOnOneHistoryCheckpointAcrossLabelPages(t *testing.T) {
	t.Parallel()
	query := labelRequest(t)
	profileIDs := []int{100, 105, 140, 150, 155, 160}
	profileCalls := 0
	var detailIDs []string
	adapter := New(fixtureSecret{t}, gmailTransport(func(r *http.Request) (*http.Response, error) {
		qt.Assert(t, r.Method, qt.Equals, http.MethodGet)
		qt.Assert(t, r.URL.Host, qt.Equals, apiHost)
		q := r.URL.Query()
		switch r.URL.Path {
		case myMailbox + "/profile":
			qt.Assert(t, profileCalls < len(profileIDs), qt.IsTrue)
			id := profileIDs[profileCalls]
			profileCalls++
			return gmailResponse(http.StatusOK, fmt.Sprintf(`{"emailAddress":%q,"historyId":%q}`, exampleMailbox, strconv.Itoa(id)))
		case myMailbox + "/messages":
			qt.Assert(t, q.Get("labelIds"), qt.Equals, planningLabel)
			qt.Assert(t, q.Get("q"), qt.Contains, "after:")
			qt.Assert(t, q.Get("q"), qt.Not(qt.Contains), "before:")
			if q.Get("pageToken") == "" {
				return gmailResponse(http.StatusOK, `{"messages":[{"id":"seed","threadId":"thread"}],"nextPageToken":"seed/+"}`)
			}
			qt.Assert(t, q.Get("pageToken"), qt.Equals, "seed/+")
			return gmailResponse(http.StatusOK, `{}`)
		case myMailbox + "/history":
			qt.Assert(t, q.Get("labelId"), qt.Equals, planningLabel)
			qt.Assert(t, q.Get("maxResults"), qt.Equals, "1")
			if q.Get("startHistoryId") == "140" {
				return gmailResponse(http.StatusOK, laterHistory)
			}
			qt.Assert(t, q.Get("startHistoryId"), qt.Equals, "100")
			if q.Get("pageToken") == "history/+" {
				return gmailResponse(http.StatusOK, laterHistory)
			}
			qt.Assert(t, q.Get("pageToken"), qt.Equals, "")
			return gmailResponse(http.StatusOK, firstHistory)
		default:
			id := strings.TrimPrefix(r.URL.Path, myMailbox+"/messages/")
			detailIDs = append(detailIDs, id)
			return gmailResponse(http.StatusOK, labelDetail(id, query.Since))
		}
	}))
	var pages []contract.Page
	var checks []contract.Checked
	for range profileIDs {
		page, checked := checkLabelPage(t, adapter, query)
		pages = append(pages, page)
		checks = append(checks, checked)
		query.Cursor = page.Next
	}
	qt.Assert(t, []bool{pages[0].More, pages[1].More, pages[2].More, pages[3].More, pages[4].More, pages[5].More},
		qt.DeepEquals, []bool{true, false, true, true, false, false})
	qt.Assert(t, detailIDs, qt.DeepEquals, []string{"seed", "added", "older", "later"})
	qt.Assert(t, checks[2].Holes, qt.HasLen, 1)
	qt.Assert(t, checks[3].Observations, qt.HasLen, 2)
	qt.Assert(t, checks[3].Observations[0].UpdatedAt.Before(query.Since), qt.IsTrue)
	qt.Assert(t, checks[3].Observations[1].ExternalID, qt.Equals, "removed-mail")
	qt.Assert(t, checks[3].Observations[1].Deleted, qt.IsTrue)
	qt.Assert(t, checks[4].Observations, qt.HasLen, 0)
	qt.Assert(t, checks[5].Observations, qt.HasLen, 1)
	qt.Assert(t, checks[5].Observations[0].ExternalID, qt.Equals, "later")
}

const firstHistory = `{"historyId":"170","nextPageToken":"history/+","history":[{"id":"120",
  "messagesAdded":[{"message":{"id":"added","threadId":"thread"}}],
  "messagesDeleted":[{"message":{"id":"removed-mail","threadId":"thread"}}],
  "labelsAdded":[{"message":{"id":"older","threadId":"thread"},"labelIds":["Label_42"]}],
  "labelsRemoved":[{"message":{"id":"no-label","threadId":"thread"},"labelIds":["Label_42"]}]}]}`

const laterHistory = `{"historyId":"170","history":[{"id":"150",
  "messagesAdded":[{"message":{"id":"later","threadId":"thread"}}]}]}`

func labelDetail(id string, at time.Time) string {
	if id == "older" {
		at = at.Add(-48 * time.Hour)
	}
	return fmt.Sprintf(`{"id":%q,"threadId":"thread","historyId":"121","labelIds":[%q],"internalDate":%q,
		"snippet":"Review the release","payload":{"headers":[{"name":"Subject","value":"Release"}]}}`,
		id, planningLabel, strconv.FormatInt(at.UnixMilli(), 10))
}

func TestGmailHistoryExpiryAndScopeMismatch(t *testing.T) {
	t.Parallel()
	for _, label := range []string{planningLabel, "Label_elsewhere"} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			query := labelRequest(t)
			checkpoint, err := historyPosition(contract.Page{}, historyCursor{Label: label, Mode: cursorHistory, Base: 40})
			qt.Assert(t, err, qt.IsNil)
			query.Cursor = checkpoint.Next
			reads := 0
			adapter := New(fixtureSecret{t}, gmailTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == myMailbox+"/profile" {
					return gmailResponse(http.StatusOK, `{"emailAddress":"`+exampleMailbox+`","historyId":"100"}`)
				}
				qt.Assert(t, r.URL.Path, qt.Equals, myMailbox+"/history")
				reads++
				return gmailResponse(http.StatusNotFound, `{}`)
			}))
			page, err := adapter.read(t.Context(), query)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassCursorExpired)
			qt.Assert(t, page, qt.DeepEquals, contract.Page{})
			if label == planningLabel {
				qt.Assert(t, reads, qt.Equals, 1)
			} else {
				qt.Assert(t, reads, qt.Equals, 0)
			}
		})
	}
}

func TestHistoryIdentityBeforeMergingChanges(t *testing.T) {
	t.Parallel()
	msg := func(id, thread string) historyMessage {
		return historyMessage{Message: messageRef{ID: id, Thread: thread}, Labels: []string{planningLabel}}
	}
	record := historyRecord{
		Added:       []historyMessage{msg("one", "first"), msg("two", "second"), msg("", "first")},
		LabelsAdded: []historyMessage{msg("one", "first"), msg("", "second")},
		Deleted:     []historyMessage{msg("two", "")},
	}
	threads, ok := record.messageThreads()
	qt.Assert(t, ok, qt.IsTrue)
	qt.Assert(t, threads, qt.DeepEquals, map[string]string{"one": "first", "two": "second"})
	record.LabelsRemoved = []historyMessage{msg("one", "second")}
	_, ok = record.messageThreads()
	qt.Assert(t, ok, qt.IsFalse)
	record.LabelsRemoved = nil
	record.Deleted = append(record.Deleted, msg("two", "first"))
	_, ok = record.messageThreads()
	qt.Assert(t, ok, qt.IsFalse)
}
