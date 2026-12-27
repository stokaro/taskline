package jira

import (
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

type person struct {
	ID   string `json:"accountId"`
	Name string `json:"displayName"`
}

func (p person) party() contract.Party { return contract.Party{Handle: p.ID, Name: p.Name} }

type issueComment struct {
	ID     string `json:"id"`
	Body   adf    `json:"body"`
	Author person `json:"author"`
}

type issueComments struct {
	Total    int            `json:"total"`
	Comments []issueComment `json:"comments"`
}

type issue struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Fields struct {
		Summary     string `json:"summary"`
		Description adf    `json:"description"`
		Due         string `json:"duedate"`
		Created     string `json:"created"`
		Updated     string `json:"updated"`
		Reporter    person `json:"reporter"`
		Assignee    person `json:"assignee"`
		Status      struct {
			Category struct {
				Key string `json:"key"`
			} `json:"statusCategory"`
		} `json:"status"`
		Comments issueComments `json:"comment"`
	} `json:"fields"`
}

func (i *issue) item(s site) (contract.Item, bool) {
	updated, ok := parseTime(i.Fields.Updated)
	if _, err := strconv.ParseUint(i.ID, 10, 64); err != nil || !ok || !issueKey(i.Key) {
		return contract.Item{}, false
	}
	created, _ := parseTime(i.Fields.Created)
	out := contract.Item{
		ExternalID: i.ID, Version: updated.Format(time.RFC3339Nano), Kind: "issue", Title: i.Fields.Summary,
		URL: s.webURL() + "/browse/" + i.Key, CreatedAt: created, UpdatedAt: updated,
		DueDate: i.Fields.Due, Author: i.Fields.Reporter.party(),
		Attributes: []contract.Attribute{{Name: "issue_key", Value: i.Key}},
	}
	switch i.Fields.Status.Category.Key {
	case "done":
		out.Status = contract.StatusDone
	case "new", "indeterminate":
		out.Status = contract.StatusOpen
	}
	if assignee := i.Fields.Assignee.party(); assignee != (contract.Party{}) {
		out.Participants = append(out.Participants, assignee)
		out.Attributes = append(out.Attributes, contract.AssigneeAttributes(assignee)...)
	}
	i.content(&out)
	return out, true
}

func issueKey(key string) bool {
	prefix, num, ok := strings.Cut(key, "-")
	if !ok || !safePart(prefix, "_") {
		return false
	}
	n, err := strconv.ParseUint(num, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == num
}

func parseTime(text string) (time.Time, bool) {
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		parsed, err = time.Parse("2006-01-02T15:04:05.999999999-0700", text)
	}
	return parsed.UTC(), err == nil
}

const maxComments = 20

func (i *issue) content(out *contract.Item) {
	body := adfText{}
	body.add(&i.Fields.Description, 0)
	comments := i.Fields.Comments.Comments
	for j := range min(len(comments), maxComments) {
		_ = body.WriteByte('\n')
		body.add(&comments[j].Body, 0)
		if p := comments[j].Author.party(); p != (contract.Party{}) {
			out.Participants = append(out.Participants, p)
		}
	}
	out.Body = strings.TrimSpace(body.String())
	out.BodyTruncated = body.truncated || i.Fields.Comments.Total > len(comments) || len(comments) > maxComments
}

type adf struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Content []adf  `json:"content"`
}

type adfText struct {
	strings.Builder
	truncated bool
}

func (w *adfText) add(n *adf, depth int) {
	if depth > 24 || w.Len() >= 4*contract.MaxBodyLength {
		w.truncated = true
		return
	}
	switch n.Type {
	case "text":
		_, _ = w.WriteString(n.Text)
	case "hardBreak":
		_ = w.WriteByte('\n')
	case "media", "mediaSingle", "mediaGroup":
		w.truncated = true
	}
	for i := range n.Content {
		w.add(&n.Content[i], depth+1)
	}
	switch n.Type {
	case "paragraph", "heading", "listItem":
		_ = w.WriteByte('\n')
	}
}

// MatchesIssueLink accepts the canonical numeric issue ID and a browse
// link to a single issue on the configured site. The selected reader owns
// the upstream mapping between the stable ID and the mutable issue key.
func MatchesIssueLink(src contract.Source, id, link string) bool {
	s, valid := parseSite(src.Account)
	n, err := strconv.ParseUint(id, 10, 64)
	key, ok := strings.CutPrefix(link, s.webURL()+"/browse/")
	return valid && err == nil && n > 0 && strconv.FormatUint(n, 10) == id && ok && issueKey(key)
}
