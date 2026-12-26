package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

type user struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// The repository issues endpoint includes pull requests, identified by
// the pull_request object. Both use globally unique node IDs.
type issue struct {
	NodeID      string    `json:"node_id"`
	Number      int64     `json:"number"`
	URL         string    `json:"html_url"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	Author      user      `json:"user"`
	Assignees   []user    `json:"assignees"`
	PullRequest *struct{} `json:"pull_request"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (r *issue) item(repo string) (contract.Item, bool) {
	if r.NodeID == "" || r.Number < 1 || r.UpdatedAt.IsZero() {
		return contract.Item{}, false
	}
	status, ok := sourceStatus(r.State)
	if !ok {
		return contract.Item{}, false
	}
	kind, section := issueKind, "issues"
	if r.PullRequest != nil {
		kind, section = pullKind, "pull"
	}
	canonical := webBase + repo + "/" + section + "/" + strconv.FormatInt(r.Number, 10)
	if !strings.EqualFold(r.URL, canonical) {
		return contract.Item{}, false
	}
	// updated_at orders observations but can be identical across edits.
	// Include the full issue fields we read, before the contract cuts long
	// bodies, so a second edit in the same second is not a replay.
	version, ok := recordVersion(r)
	if !ok {
		return contract.Item{}, false
	}
	var assignees []contract.Party
	for _, person := range r.Assignees {
		if person.Login != "" {
			assignees = append(assignees, contract.Party{Handle: person.Login})
		}
	}
	return contract.Item{
		ExternalID: r.NodeID, Kind: kind, URL: canonical, Title: r.Title, Body: r.Body, Status: status,
		Version: version,
		Author:  contract.Party{Handle: r.Author.Login}, Participants: assignees,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, true
}

func recordVersion(record any) (string, bool) {
	raw, err := json.Marshal(record)
	if err != nil {
		return "", false
	}
	version := sha256.Sum256(raw)
	return hex.EncodeToString(version[:]), true
}

// A login can change. Only a single identified assignee establishes
// ownership for comparison with the task's retained contacts.
func (r *issue) assignment() []contract.Attribute {
	if len(r.Assignees) != 1 || r.Assignees[0].ID < 1 {
		return nil
	}
	owner := r.Assignees[0]
	return contract.AssigneeAttributes(contract.Party{Handle: strconv.FormatInt(owner.ID, 10), Name: owner.Login})
}

func sourceStatus(state string) (contract.Status, bool) {
	switch state {
	case "open":
		return contract.StatusOpen, true
	case "closed":
		return contract.StatusDone, true
	default:
		return contract.StatusUnknown, false
	}
}
