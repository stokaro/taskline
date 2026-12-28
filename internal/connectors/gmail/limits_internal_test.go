package gmail

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func TestGmailRefusesAnotherSource(t *testing.T) {
	t.Parallel()
	const host = "@example.test"
	longest := strings.Repeat("a", 254-len(host)) + host
	mailbox := func(address string) func(*contract.Request) {
		return func(r *contract.Request) { r.Source.Account, r.Access.Identity = address, address }
	}
	for name, tc := range map[string]struct {
		change func(*contract.Request)
		class  contract.Class
	}{
		"the largest page":   {func(r *contract.Request) { r.Limit = maxPage }, ""},
		"a larger page":      {func(r *contract.Request) { r.Limit = maxPage + 1 }, contract.ClassMalformed},
		"the longest name":   {mailbox(longest), ""},
		"a longer name":      {mailbox("a" + longest), contract.ClassMalformed},
		"a display name":     {mailbox("Planner <planner@example.test>"), contract.ClassMalformed},
		"a name with a path": {mailbox("a/b@example.test"), contract.ClassMalformed},
		"another provider":   {func(r *contract.Request) { r.Source.Provider = "slack" }, contract.ClassMalformed},
		"another engine":     {func(r *contract.Request) { r.Access.Engine = domain.EngineMCP }, contract.ClassMalformed},
		"another host":       {func(r *contract.Request) { r.Access.Host = "studio" }, contract.ClassMalformed},
		"another account":    {func(r *contract.Request) { r.Access.Identity = "other@example.test" }, contract.ClassAccessDenied},
		"no label":           {func(r *contract.Request) { r.Access.Capability = domain.CapabilityDelta }, contract.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := readRequest(t)
			tc.change(&req)
			qt.Assert(t, contract.ClassOf(check(req)), qt.Equals, tc.class)
		})
	}
	for value, want := range map[string]bool{
		"": false, "aZ09_-": true, strings.Repeat("a", 128): true, strings.Repeat("a", 129): false, "a/b": false, "a.b": false,
	} {
		qt.Check(t, validID(value), qt.Equals, want, qt.Commentf("ID %q", value))
	}
}

// mailServer serves one listing and a message for each ID in dates, dated
// so many milliseconds after the epoch, with the label Label_42.
func mailServer(t *testing.T, listing string, dates map[string]int64) *Adapter {
	t.Helper()
	return New(fixtureSecret{t}, gmailTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == myMailbox+"/messages" {
			return gmailResponse(http.StatusOK, listing)
		}
		id := strings.TrimPrefix(r.URL.Path, myMailbox+"/messages/")
		return gmailResponse(http.StatusOK, fmt.Sprintf(`{"id":%q,"threadId":"thread","labelIds":["Label_42"],"internalDate":"%d"}`,
			id, dates[id]))
	}))
}

// listed is a listing of the messages named ids.
func listed(next string, ids ...string) string {
	refs := make([]string, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, fmt.Sprintf(`{"id":%q,"threadId":"thread"}`, id))
	}
	return `{"nextPageToken":"` + next + `","messages":[` + strings.Join(refs, ",") + `]}`
}

func TestGmailPagesStayWithinTheirBounds(t *testing.T) {
	t.Parallel()
	req := readRequest(t)
	req.Limit, req.Cursor = 2, "saved"
	from, to := req.Since.UnixMilli(), req.Until.UnixMilli()
	dates := map[string]int64{"first": from, "last": to, "early": from - 1, "late": to + 1, "undated": 0, "epoch": 1}
	for name, tc := range map[string]struct {
		body, label string
		want        []string
		next        contract.Cursor
		class       contract.Class
	}{
		"same message in two threads": {
			`{"messages":[{"id":"first","threadId":"thread"},{"id":"first","threadId":"other"}]}`, "", nil, "", contract.ClassMalformed,
		},
		"duplicates over the limit":  {listed("", "first", "first", "first"), "", nil, "", contract.ClassMalformed},
		"a full page":                {listed("", "first", "last"), "", []string{"first", "last"}, "", ""},
		"a full page with another":   {listed("next", "first", "last"), "", []string{"first", "last"}, "next", ""},
		"outside the window":         {listed("", "early", "late"), "", nil, "", ""},
		"a label outside the window": {listed("", "early", "late"), planningLabel, []string{"late"}, "", ""},
		"more messages than asked":   {listed("", "first", "last", "late"), "", nil, "", contract.ClassMalformed},
		"the token it was given":     {listed("saved", "first"), "", nil, "", contract.ClassMalformed},
		"a message without a date":   {listed("", "undated"), "", nil, "", contract.ClassMalformed},
		"the earliest date":          {listed("", "epoch"), "", nil, "", ""},
		"the longest body":           {pad(listed("", "first"), responseLimit), "", []string{"first"}, "", ""},
		"a body over the limit":      {pad(listed("", "first"), responseLimit+1), "", nil, "", contract.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := mailServer(t, tc.body, dates)
			page, err := a.messages(t.Context(), contract.NewSecret([]byte("synthetic")), req, url.Values{}, tc.label)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			var got []string
			for i := range page.Items {
				got = append(got, page.Items[i].ExternalID)
			}
			qt.Assert(t, got, qt.DeepEquals, tc.want)
			qt.Assert(t, page.Next, qt.Equals, tc.next)
		})
	}
}

// pad fills a JSON body up to size bytes.
func pad(body string, size int) string { return body + strings.Repeat(" ", size-len(body)) }

// TestGmailHistoryPositionsAreBounded: a position the adapter wrote reads
// back, and one that a mailbox could not have reached does not.
func TestGmailHistoryPositionsAreBounded(t *testing.T) {
	t.Parallel()
	const latest = 100
	at := func(change func(*historyCursor)) historyCursor {
		c := historyCursor{Label: planningLabel, Mode: cursorHistory, Base: 40, Through: 60}
		change(&c)
		return c
	}
	for name, tc := range map[string]struct {
		cursor historyCursor
		ok     bool
	}{
		"a scan under way":           {at(func(*historyCursor) {}), true},
		"a scan with nothing to do":  {at(func(c *historyCursor) { c.Base, c.Through = 60, 60 }), true},
		"a scan up to the latest":    {at(func(c *historyCursor) { c.Through = latest }), true},
		"a scan beyond the latest":   {at(func(c *historyCursor) { c.Through = latest + 1 }), false},
		"a scan that runs backwards": {at(func(c *historyCursor) { c.Base, c.Through = 60, 59 }), false},
		"a checkpoint":               {at(func(c *historyCursor) { c.Base, c.Through = latest, 0 }), true},
		"a checkpoint beyond":        {at(func(c *historyCursor) { c.Base, c.Through = latest+1, 0 }), false},
		"no checkpoint":              {at(func(c *historyCursor) { c.Base, c.Through = 0, 0 }), false},
		"a record within":            {at(func(c *historyCursor) { c.Record, c.Offset = 41, 1 }), true},
		"the last record":            {at(func(c *historyCursor) { c.Record, c.Offset = 60, 1 }), true},
		"a record past the end":      {at(func(c *historyCursor) { c.Record, c.Offset = 61, 1 }), false},
		"a record already read":      {at(func(c *historyCursor) { c.Record, c.Offset = 40, 1 }), false},
		"a record without an offset": {at(func(c *historyCursor) { c.Record = 41 }), false},
		"an offset without a record": {at(func(c *historyCursor) { c.Offset = 1 }), false},
		"a negative offset":          {at(func(c *historyCursor) { c.Record, c.Offset = 41, -1 }), false},
		"a listing":                  {historyCursor{Label: planningLabel, Mode: cursorListing, Base: 40, Page: "next"}, true},
		"a listing without a page":   {historyCursor{Label: planningLabel, Mode: cursorListing, Base: 40}, false},
		"another mode":               {at(func(c *historyCursor) { c.Mode = "watch" }), false},
		"another label":              {at(func(c *historyCursor) { c.Label = "Label_1" }), false},
	} {
		page, err := historyPosition(contract.Page{}, tc.cursor)
		qt.Assert(t, err, qt.IsNil)
		got, err := decodeHistoryCursor(page.Next, planningLabel, latest)
		qt.Check(t, err == nil, qt.Equals, tc.ok, qt.Commentf("%s: %v", name, err))
		if err != nil {
			qt.Check(t, contract.ClassOf(err), qt.Equals, contract.ClassCursorExpired, qt.Commentf("%s", name))
			continue
		}
		want := tc.cursor
		if want.Mode == cursorHistory && want.Through == 0 {
			want.Through = latest
		}
		qt.Check(t, got, qt.Equals, want, qt.Commentf("%s", name))
	}
	empty, err := historyPosition(contract.Page{}, historyCursor{})
	qt.Assert(t, err, qt.IsNil)
	room := contract.MaxCursorLength - len(empty.Next)
	for extra, ok := range map[int]bool{0: true, 1: false} {
		_, err := historyPosition(contract.Page{}, historyCursor{Label: strings.Repeat("a", room+extra)})
		qt.Check(t, err == nil, qt.Equals, ok, qt.Commentf("%d bytes over the limit", extra))
	}
}

// TestGmailReadsOneHistoryRecordAtATime puts the record a mailbox answers
// with at the edges of the scan.
func TestGmailReadsOneHistoryRecordAtATime(t *testing.T) {
	t.Parallel()
	record := func(id int, messages ...string) string {
		added := make([]string, 0, len(messages))
		for _, m := range messages {
			added = append(added, fmt.Sprintf(`{"message":{"id":%q,"threadId":"thread"}}`, m))
		}
		return fmt.Sprintf(`{"id":"%d","messagesAdded":[%s]}`, id, strings.Join(added, ","))
	}
	answer := func(latest int, next string, records ...string) string {
		return fmt.Sprintf(`{"historyId":"%d","nextPageToken":%q,"history":[%s]}`, latest, next, strings.Join(records, ","))
	}
	scan := historyCursor{Label: planningLabel, Mode: cursorHistory, Base: 40, Through: 60}
	inside := scan
	inside.Record, inside.Offset = 50, 2
	paged := scan
	paged.Page = "page"
	done := historyCursor{Label: planningLabel, Mode: cursorHistory, Base: 60}
	for name, tc := range map[string]struct {
		cursor historyCursor
		status int
		body   string
		next   historyCursor
		items  int
		class  contract.Class
	}{
		"repeated addition": {scan, 200, answer(60, "", record(60, "a", "a")), done, 1, ""},
		"conflicting threads": {
			scan, 200, answer(60, "", strings.Replace(record(60, "a", "a"), `"thread"`, `"other"`, 1)),
			historyCursor{},
			0, contract.ClassMalformed,
		},
		"missing thread on later addition": {
			scan, 200, answer(60, "", `{"id":"60","messagesAdded":[{"message":{"id":"a","threadId":"thread"}},{"message":{"id":"a"}}]}`),
			done, 1, "",
		},
		"missing thread on label addition": {
			scan, 200, answer(60, "", `{"id":"60","messagesAdded":[{"message":{"id":"a","threadId":"thread"}}],`+
				`"labelsAdded":[{"message":{"id":"a"},"labelIds":["Label_42"]}]}`), done, 1, "",
		},
		"missing thread on earlier addition": {
			scan, 200, answer(60, "", strings.Replace(record(60, "a", "a"), `"thread"`, `""`, 1)), done, 1, "",
		},
		"the last record":             {scan, 200, answer(60, "", record(60, "a")), done, 1, ""},
		"a record after the scan":     {scan, 200, answer(61, "more", record(61, "a")), done, 0, ""},
		"a record it began after":     {scan, 200, answer(60, "", record(40, "a")), historyCursor{}, 0, contract.ClassCursorExpired},
		"another record":              {inside, 200, answer(60, "", record(51, "a")), historyCursor{}, 0, contract.ClassCursorExpired},
		"the end of a record":         {inside, 200, answer(60, "", record(50, "a", "b")), done, 0, ""},
		"the rest of a record":        {inside, 200, answer(60, "", record(50, "a", "b", "c")), done, 1, ""},
		"a record that shrank":        {inside, 200, answer(60, "", record(50, "a")), historyCursor{}, 0, contract.ClassCursorExpired},
		"a record that is gone":       {inside, 200, answer(60, ""), historyCursor{}, 0, contract.ClassCursorExpired},
		"no records":                  {scan, 200, answer(60, ""), done, 0, ""},
		"a mailbox that lags":         {scan, 200, answer(59, ""), historyCursor{}, 0, contract.ClassTransient},
		"two records":                 {scan, 200, answer(60, "", record(50), record(51)), historyCursor{}, 0, contract.ClassMalformed},
		"the page it was given":       {paged, 200, answer(60, "page"), historyCursor{}, 0, contract.ClassMalformed},
		"a page it refuses":           {paged, 400, `{}`, historyCursor{}, 0, contract.ClassCursorExpired},
		"a query it refuses":          {scan, 400, `{}`, historyCursor{}, 0, contract.ClassMalformed},
		"a position it no longer has": {scan, 404, `{}`, historyCursor{}, 0, contract.ClassCursorExpired},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := labelRequest(t)
			a := New(fixtureSecret{t}, gmailTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == myMailbox+"/history" {
					return gmailResponse(tc.status, tc.body)
				}
				return gmailResponse(http.StatusOK, labelDetail(strings.TrimPrefix(r.URL.Path, myMailbox+"/messages/"), req.Since))
			}))
			page, err := a.readHistory(t.Context(), contract.NewSecret([]byte("synthetic")), req, tc.cursor)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			qt.Assert(t, page.Items, qt.HasLen, tc.items)
			if err != nil {
				return
			}
			// The profile was read before, then the history and each message.
			qt.Assert(t, page.Usage.Requests, qt.Equals, 2+tc.items)
			want, err := historyPosition(contract.Page{}, tc.next)
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, page.Next, qt.Equals, want.Next)
		})
	}
}

func TestGmailFailuresAreClassified(t *testing.T) {
	t.Parallel()
	quota := `{"error":{"errors":[{"reason":"forbidden"},{"reason":"dailyLimitExceeded"}]}}`
	for name, tc := range map[string]struct {
		status int
		body   string
		want   contract.Class
	}{
		"too many requests":    {http.StatusTooManyRequests, "", contract.ClassRateLimited},
		"unauthorized":         {http.StatusUnauthorized, "", contract.ClassNeedsUserAction},
		"bad request":          {http.StatusBadRequest, "", contract.ClassMalformed},
		"not found":            {http.StatusNotFound, "", contract.ClassAccessDenied},
		"forbidden":            {http.StatusForbidden, `{"error":{"errors":[{"reason":"forbidden"}]}}`, contract.ClassAccessDenied},
		"over quota":           {http.StatusForbidden, quota, contract.ClassRateLimited},
		"the longest reason":   {http.StatusForbidden, pad(quota, responseLimit), contract.ClassRateLimited},
		"a longer reason":      {http.StatusForbidden, pad(quota, responseLimit+1), contract.ClassAccessDenied},
		"a redirect":           {http.StatusPermanentRedirect, "", contract.ClassAccessDenied},
		"multiple choices":     {http.StatusMultipleChoices, "", contract.ClassAccessDenied},
		"a server error":       {http.StatusInternalServerError, "", contract.ClassTransient},
		"another client error": {http.StatusTeapot, "", contract.ClassMalformed},
	} {
		err := gmailError(&http.Response{StatusCode: tc.status, Header: http.Header{"Retry-After": {"30"}}}, []byte(tc.body))
		qt.Check(t, contract.ClassOf(err), qt.Equals, tc.want, qt.Commentf("%s", name))
		wait, _ := contract.RetryAfter(err)
		qt.Check(t, wait == 30*time.Second, qt.Equals, tc.want == contract.ClassRateLimited, qt.Commentf("%s", name))
	}
	run := func(ctx context.Context, tr gmailTransport) error {
		_, err := New(fixtureSecret{t}, tr).read(ctx, readRequest(t))
		return err
	}
	lost := func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }
	qt.Assert(t, contract.ClassOf(run(t.Context(), lost)), qt.Equals, contract.ClassTransient)
	ctx, cancel := context.WithCancel(t.Context())
	qt.Assert(t, run(ctx, func(*http.Request) (*http.Response, error) {
		cancel()
		return nil, io.ErrUnexpectedEOF
	}), qt.ErrorIs, context.Canceled)
}

func TestGmailRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.November, 29, 14, 0, 0, 0, time.UTC)
	on := func(at time.Time) string { return at.Format(http.TimeFormat) }
	for name, tc := range map[string]struct {
		retry, date string
		want        time.Duration
	}{
		"seconds":          {"90", "", 90 * time.Second},
		"a date":           {on(now.Add(time.Minute)), on(now), time.Minute},
		"a date long away": {on(now.Add(1000 * time.Hour)), on(now), contract.MaxRetryAfter},
		"a date gone by":   {on(now.Add(-time.Minute)), on(now), 0},
		"a date alone":     {on(now.Add(time.Minute)), "", 0},
		"neither":          {"soon", on(now), 0},
		"nothing":          {"", on(now), 0},
	} {
		got := retryAfter(http.Header{"Retry-After": {tc.retry}, "Date": {tc.date}})
		qt.Check(t, got, qt.Equals, tc.want, qt.Commentf("%s", name))
	}
	for value, want := range map[string]uint64{"0": 0, "1": 1, "01": 0, "+1": 0, "-1": 0, strconv.FormatUint(1<<63, 10): 1 << 63} {
		qt.Check(t, historyNumber(value), qt.Equals, want, qt.Commentf("history ID %q", value))
	}
}

func TestCallsHaveADeadline(t *testing.T) {
	t.Parallel()
	qt.Assert(t, New(nil, nil).client.Timeout, qt.Equals, 15*time.Second)
}

// TestGmailReadsTheWholeWindow: Gmail compares whole seconds and leaves
// both ends out.
func TestGmailReadsTheWholeWindow(t *testing.T) {
	t.Parallel()
	req := readRequest(t)
	from, to := strconv.FormatInt(req.Since.Unix()-1, 10), strconv.FormatInt(req.Until.Unix()+1, 10)
	qt.Assert(t, messageQuery(req).Get("q"), qt.Equals, "(label:Planning) before:"+to+" after:"+from)
	var asked string
	a := New(fixtureSecret{t}, gmailTransport(func(r *http.Request) (*http.Response, error) {
		asked = r.URL.Query().Get("q")
		return gmailResponse(http.StatusOK, `{}`)
	}))
	_, err := a.bootstrapLabel(t.Context(), contract.NewSecret([]byte("synthetic")), req, historyCursor{Label: planningLabel, Base: 40})
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, asked, qt.Equals, "after:"+from)
}
