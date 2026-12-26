package jira

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

func TestJiraCommentPagesAreBoundedAndReportCoverage(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		total, reads int
		truncated    bool
		badOffset    bool
	}{
		"multiple comment pages": {total: 2, reads: 2},
		"shared request limit":   {total: maxComments, reads: maxCommentRequests, truncated: true},
		"misplaced comment page": {total: 2, reads: 2, badOffset: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request(t)
			base := "/ex/jira/" + cloudID + "/rest/api/3"
			reads := 0
			adapter := New(fixtureSecret{}, fixtureTransport(func(r *http.Request) (*http.Response, error) {
				qt.Assert(t, r.Method, qt.Equals, http.MethodGet)
				qt.Assert(t, r.URL.Host, qt.Equals, apiHost)
				switch r.URL.Path {
				case "/oauth/token/accessible-resources":
					return reply(http.StatusOK, resource)
				case base + "/myself":
					return reply(http.StatusOK, `{"accountId":"`+accountID+`"}`)
				case base + "/search/jql":
					return reply(http.StatusOK, closedIssue)
				default:
					qt.Assert(t, r.URL.Path, qt.Equals, base+"/issue/404981/comment")
					qt.Assert(t, r.URL.Query().Get("startAt"), qt.Equals, strconv.Itoa(reads))
					qt.Assert(t, r.URL.Query().Get("maxResults"), qt.Equals, strconv.Itoa(maxComments-reads))
					offset := reads
					if reads == 1 && tc.badOffset {
						offset = 0
					}
					reads++
					return reply(http.StatusOK, sampleCommentPage(tc.total, offset))
				}
			}))
			page, err := adapter.read(t.Context(), req)
			qt.Assert(t, reads, qt.Equals, tc.reads)
			if tc.badOffset {
				qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
				qt.Assert(t, page, qt.DeepEquals, contract.Page{})
				return
			}
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, page.Usage.Requests, qt.Equals, 3+tc.reads)
			qt.Assert(t, page.Truncated, qt.Equals, tc.truncated)
			checked, err := contract.Check(adapter.URLPrefixes(req.Source), req, page)
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, checked.Observations, qt.HasLen, 1)
			qt.Assert(t, checked.Observations[0].BodyTruncated, qt.Equals, tc.truncated)
			qt.Assert(t, checked.Observations[0].Body, qt.Contains, "Comment from page 1")
		})
	}
}

func sampleCommentPage(total, offset int) string {
	return fmt.Sprintf(`{"startAt":%d,"total":%d,"comments":[{
	  "id":%q,"author":{"accountId":"desk-reviewer"},"body":{"type":"text","text":"Comment from page %d"}
	}]}`, offset, total, strconv.Itoa(2000+offset), offset)
}
