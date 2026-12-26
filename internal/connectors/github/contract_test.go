package github_test

import (
	"cmp"
	"encoding/json/v2"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/contract/contracttest"
	"github.com/stokaro/taskline/internal/connectors/github"
)

func TestGitHubConnectorContract(t *testing.T) {
	t.Parallel()
	contracttest.Run(t, func(t *testing.T) contracttest.Fixture {
		t.Helper()
		return &repositoryFixture{t: t, req: request(t), rows: map[string]restIssue{}}
	}, contracttest.Options{Skip: []contracttest.Skip{
		{Scenario: contracttest.SourceDeletion, Reason: "a partial listing gives no independent deletion evidence"},
		{Scenario: contracttest.CursorExpiry, Reason: "the repository API uses page numbers instead of expiring cursors"},
	}})
}

type restIssue struct {
	ID      string    `json:"node_id"`
	Number  int       `json:"number"`
	URL     string    `json:"html_url"`
	State   string    `json:"state"`
	Title   string    `json:"title"`
	Body    string    `json:"body"`
	Updated time.Time `json:"updated_at"`
}

type repositoryFixture struct {
	t      *testing.T
	req    contract.Request
	rows   map[string]restIssue
	fault  contracttest.Fault
	writes int
}

func (f *repositoryFixture) Source() contract.Source { return f.req.Source }
func (f *repositoryFixture) Access() contract.Access { return f.req.Access }
func (f *repositoryFixture) Writes() int             { return f.writes }

func (f *repositoryFixture) Adapter() contract.Adapter {
	return github.New(tokenStore{t: f.t}, transport(f.roundTrip))
}

func (f *repositoryFixture) Put(tb testing.TB, o contracttest.Object) string {
	tb.Helper()
	row, ok := f.rows[o.Key]
	if !ok {
		n := len(f.rows) + 1
		row = restIssue{
			ID: "I_" + o.Key, Number: n, URL: "https://github.com/" + repository + "/issues/" + strconv.Itoa(n), State: "open",
		}
	}
	row.Title, row.Body, row.Updated = o.Title, o.Body, o.At
	f.rows[o.Key] = row
	return row.ID
}

func (f *repositoryFixture) Delete(_ testing.TB, key string, _ time.Time) { delete(f.rows, key) }

func (f *repositoryFixture) Arm(_ testing.TB, fault contracttest.Fault) { f.fault = fault }

func (f *repositoryFixture) Disarm(_ testing.TB, fault contracttest.Fault) {
	if f.fault == fault {
		f.fault = ""
	}
}

func (f *repositoryFixture) roundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet {
		f.writes++
		return (fixture{code: http.StatusMethodNotAllowed}).reply(r)
	}
	if f.fault == contracttest.FaultRevokedToken {
		return (fixture{code: http.StatusUnauthorized}).reply(r)
	}
	if r.URL.Path == "/user" {
		return (fixture{code: http.StatusOK, body: identity}).reply(r)
	}
	qt.Assert(f.t, r.URL.Path, qt.Equals, issuePath)
	if reply, broken := f.failure(); broken {
		return reply.reply(r)
	}
	return f.page(r).reply(r)
}

func (f *repositoryFixture) failure() (fixture, bool) {
	switch f.fault {
	case contracttest.FaultRevokedAccess:
		return fixture{code: http.StatusNotFound}, true
	case contracttest.FaultRateLimit:
		f.fault = ""
		wait := strconv.Itoa(int(contracttest.RateLimitHint / time.Second))
		return fixture{code: http.StatusTooManyRequests, head: http.Header{"Retry-After": {wait}}}, true
	case contracttest.FaultPageFailure:
		f.fault = ""
		return fixture{code: http.StatusBadGateway}, true
	case "", contracttest.FaultRevokedToken, contracttest.FaultExpiredCursor:
		return fixture{}, false
	}
	return fixture{}, false
}

func (f *repositoryFixture) page(r *http.Request) fixture {
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("per_page"))
	qt.Assert(f.t, err, qt.IsNil)
	number, err := strconv.Atoi(q.Get("page"))
	qt.Assert(f.t, err, qt.IsNil)
	var since time.Time
	if raw := q.Get("since"); raw != "" {
		since, err = time.Parse(time.RFC3339, raw)
		qt.Assert(f.t, err, qt.IsNil)
	}
	rows := slices.DeleteFunc(slices.Collect(maps.Values(f.rows)), func(row restIssue) bool {
		return !row.Updated.After(since)
	})
	slices.SortFunc(rows, func(a, b restIssue) int { return cmp.Or(b.Updated.Compare(a.Updated), cmp.Compare(a.Number, b.Number)) })
	start, end := min(len(rows), (number-1)*limit), min(len(rows), number*limit)
	body, err := json.Marshal(rows[start:end])
	qt.Assert(f.t, err, qt.IsNil)
	out := fixture{code: http.StatusOK, body: string(body)}
	if end < len(rows) {
		target := "https://api.github.com" + issuePath + "?page=" + strconv.Itoa(number+1)
		out.head = http.Header{"Link": {"<" + target + `>; rel="next"`}}
	}
	return out
}
