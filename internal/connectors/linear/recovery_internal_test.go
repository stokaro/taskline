package linear

import (
	"net/http"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func TestOnlyRejectedLinearContinuationsRestartTheWindow(t *testing.T) {
	t.Parallel()
	const invalid = `{"extensions":{"code":"INVALID_CURSOR"}}`
	const expired = `{"extensions":{"code":"CURSOR_EXPIRED"}}`
	const other = `{"extensions":{"code":"BAD_USER_INPUT"},"message":"invalid team"}`
	const throttled = `{"extensions":{"code":"RATELIMITED"}}`
	for name, tc := range map[string]struct {
		cursor contract.Cursor
		errors string
		want   contract.Class
	}{
		"invalid":            {"previous", invalid, contract.ClassCursorExpired},
		"expired":            {"previous", expired, contract.ClassCursorExpired},
		"input":              {"previous", `{"extensions":{"code":"BAD_USER_INPUT"},"message":"Invalid cursor"}`, contract.ClassCursorExpired},
		"first page":         {"", invalid, contract.ClassMalformed},
		"different argument": {"previous", other, contract.ClassMalformed},
		"mixed failure":      {"previous", invalid + "," + other, contract.ClassMalformed},
		"rate limit first":   {"previous", invalid + "," + throttled, contract.ClassRateLimited},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := request(t)
			req.Cursor = tc.cursor
			out, err := linearPage(t, req, `{"errors":[`+tc.errors+`],"data":null}`)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.want)
			qt.Assert(t, out, qt.DeepEquals, contract.Page{})
		})
	}
	req := request(t)
	req.Cursor = "saved"
	partial := strings.Replace(sample, `{"data"`, `{"errors":[`+invalid+`],"data"`, 1)
	for _, body := range []string{issues(`{}`), issues(`{"hasNextPage":null}`), partial} {
		page, err := linearPage(t, req, body)
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
		qt.Assert(t, page, qt.DeepEquals, contract.Page{})
	}
	reader := New(fixtureSecret{}, fixtureTransport(func(*http.Request) (*http.Response, error) {
		return reply(http.StatusBadRequest, `{"errors":[`+invalid+`]}`)
	}))
	_, err := reader.Acquire(t.Context(), req)
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
}

func TestLinearTrashNeedsAnExplicitInScopeObservation(t *testing.T) {
	t.Parallel()
	req := request(t)
	adapter := New(nil, nil)
	m := adapter.Manifest()
	qt.Assert(t, m.Tombstones, qt.IsTrue)
	qt.Assert(t, m.ScanCoverage(domain.CapabilitySearch, contract.ScanSummary{}), qt.Equals, contract.CoveragePartial)
	qt.Assert(t, issuesQuery, qt.Contains, "trashed")
	archived := strings.Replace(sample, `"title":`, `"archivedAt":"2026-11-29T14:15:00Z","title":`, 1)
	for _, trash := range []string{"null", "false", "true"} {
		json := strings.Replace(archived, `"title":`, `"trashed":`+trash+`,"title":`, 1)
		p, err := linearPage(t, req, json)
		qt.Assert(t, err, qt.IsNil)
		checked, err := contract.Check(adapter.URLPrefixes(req.Source), req, p)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, checked.Observations, qt.HasLen, 1)
		item := checked.Observations[0]
		qt.Assert(t, item.Deleted, qt.Equals, trash == "true")
		qt.Assert(t, item.ExternalID, qt.Equals, issueID)
		if item.Deleted {
			qt.Assert(t, item.Body, qt.Equals, "")
			qt.Assert(t, item.Version, qt.Not(qt.Equals), "2026-11-29T14:15:00Z")
			_, err = linearPage(t, req, strings.Replace(json, teamID, viewerID, 1))
			qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
		} else {
			qt.Assert(t, item.Body, qt.Equals, "Review the guide")
		}
	}
}
