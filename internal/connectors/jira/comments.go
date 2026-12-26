package jira

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/url"
	"strconv"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// Each Jira search page has one shared allowance for supplemental reads.
const maxCommentRequests = 8

type commentPage struct {
	Comments []issueComment `json:"comments"`
	Start    *int           `json:"startAt"`
	Total    *int           `json:"total"`
}

func (a *Adapter) completeComments(
	ctx context.Context, token contract.Secret, site site, issue *issue, base contract.Item, budget *int,
) (contract.Item, error) {
	embedded := issue.Fields.Comments
	if embedded.Total <= len(embedded.Comments) || len(embedded.Comments) >= maxComments || *budget == 0 {
		return base, nil
	}
	// The embedded search excerpt may start at a later offset. Read from
	// the issue endpoint's first page so the cache never relies on its order.
	comments, err := a.issueComments(ctx, token, site, issue.ID, budget)
	if contract.ClassOf(err) == contract.ClassAccessDenied {
		return base, nil
	}
	if err != nil {
		return contract.Item{}, err
	}
	if len(comments.Comments) < len(embedded.Comments) && comments.Total > len(comments.Comments) {
		return base, nil
	}
	issue.Fields.Comments = comments
	updated, _ := issue.item(site)
	encoded, err := json.Marshal(comments)
	if err != nil {
		return contract.Item{}, err
	}
	sum := sha256.Sum256(encoded)
	updated.Version += "-" + hex.EncodeToString(sum[:])
	return updated, nil
}

func (a *Adapter) issueComments(
	ctx context.Context, token contract.Secret, site site, id string, budget *int,
) (issueComments, error) {
	var out issueComments
	seen := map[string]bool{}
	for *budget > 0 && len(out.Comments) < maxComments {
		offset := len(out.Comments)
		limit := maxComments - offset
		params := url.Values{"startAt": {strconv.Itoa(offset)}, "maxResults": {strconv.Itoa(limit)}, "orderBy": {"created"}}
		var part commentPage
		(*budget)--
		if err := a.get(ctx, token, site.rest()+"/issue/"+id+"/comment", params, &part); err != nil {
			return issueComments{}, err
		}
		if err := part.check(offset, limit, seen); err != nil {
			return issueComments{}, err
		}
		out.Total = *part.Total
		out.Comments = append(out.Comments, part.Comments...)
		if len(part.Comments) == 0 || len(out.Comments) >= out.Total {
			break
		}
	}
	return out, nil
}

func (p commentPage) check(offset, limit int, seen map[string]bool) error {
	if p.Start == nil || p.Total == nil || *p.Start != offset || *p.Total < offset+len(p.Comments) || len(p.Comments) > limit {
		return contract.Fail(contract.ClassMalformed, errors.New("invalid Jira comment page"))
	}
	for i := range p.Comments {
		id := p.Comments[i].ID
		if _, err := strconv.ParseUint(id, 10, 64); err != nil || seen[id] {
			return contract.Fail(contract.ClassMalformed, errors.New("invalid or repeated Jira comment ID"))
		}
		seen[id] = true
	}
	return nil
}
