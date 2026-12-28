package jira

import (
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// Jira can report more than one field change within the same timestamp.
// Only use the changelog as a revision marker, never to reconstruct fields.
func TestJiraVersionsIncludeOnlyRelevantChanges(t *testing.T) {
	t.Parallel()
	req := request(t)
	const stamp = "2026-11-29T14:30:00Z"
	const prefix = `{"issues":[{"key":"WORK-81","id":"404981","fields":{"updated":"` + stamp + `","summary":"Desk guide"}`
	const first = `{"id":"9","items":[{"fieldId":"assignee","fromString":"Old owner"}]}`
	const second = `{"id":"10","items":[{"fieldId":"status","toString":"Completed"}]}`
	const deadline = `{"id":"11","items":[{"fieldId":"duedate"}]}`
	const ignored = `{"id":"20","items":[{"fieldId":"customfield_10","field":"assignee"}]}`
	for history, want := range map[string]string{
		"": stamp, first: stamp + "-change-9", second: stamp + "-change-10", deadline: stamp + "-change-11",
		`{"id":"12","items":[{"fieldId":"project"}]}`:     stamp + "-change-12",
		`{"id":"13","items":[{"fieldId":"key"}]}`:         stamp + "-change-13",
		`{"id":"14","items":[{"fieldId":"summary"}]}`:     stamp + "-change-14",
		`{"id":"15","items":[{"fieldId":"description"}]}`: stamp + "-change-15",
		first + "," + second:                              stamp + "-change-10", second + "," + first: stamp + "-change-10", ignored: stamp,
		second + "," + ignored: stamp + "-change-10", strings.Replace(first, `"9"`, `"0"`, 1): stamp,
		strings.Replace(first, `"9"`, `"bad"`, 1): stamp,
	} {
		body := prefix + `,"changelog":{"histories":[` + history + `]}}]}`
		page, err := jiraPage(t, req, body)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, page.Items, qt.HasLen, 1)
		item := page.Items[0]
		qt.Check(t, item.Version, qt.Equals, want, qt.Commentf("%s", history))
		qt.Check(t, item.Status, qt.Equals, contract.StatusUnknown)
		qt.Check(t, item.Body, qt.Equals, "")
		qt.Check(t, item.Participants, qt.HasLen, 0)
	}
	for _, bad := range []string{"0", "0404981", "-1", "bad"} {
		page, err := jiraPage(t, req, strings.Replace(prefix, "404981", bad, 1)+`}]}`)
		qt.Assert(t, err, qt.IsNil)
		qt.Check(t, page.Items, qt.HasLen, 0)
		qt.Check(t, page.Skipped, qt.HasLen, 1)
	}
}

func TestJiraKeepsAssigneeAndAllTwentyComments(t *testing.T) {
	t.Parallel()
	req := request(t)
	for _, distinct := range []int{1, contract.MaxParticipants - 1, contract.MaxParticipants} {
		comments := someComments(1, maxComments)
		for i := range comments {
			comments[i].Author.ID = "author-" + strconv.Itoa(i%distinct)
		}
		data, err := json.Marshal(issueComments{Total: maxComments, Comments: comments})
		qt.Assert(t, err, qt.IsNil)
		const prefix = `{"issues":[{"key":"WORK-81","id":"404981","fields":{"updated":"2026-11-29T14:30:00Z",
            "summary":"Desk guide","assignee":{"accountId":"owner"},"comment":`
		page, err := jiraPage(t, req, prefix+string(data)+`}}]}`)
		qt.Assert(t, err, qt.IsNil)
		checked, err := contract.Check(New(nil, nil).URLPrefixes(req.Source), req, page)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, checked.Observations, qt.HasLen, 1)
		item := checked.Observations[0]
		qt.Check(t, item.Participants, qt.HasLen, min(1+distinct, contract.MaxParticipants))
		qt.Check(t, item.Participants, qt.Contains, contract.Party{Handle: "owner"})
		qt.Check(t, item.Body, qt.Contains, "Comment 20")
		qt.Check(t, item.BodyTruncated, qt.IsFalse)
		qt.Check(t, page.Truncated, qt.Equals, distinct == contract.MaxParticipants)
	}
}
