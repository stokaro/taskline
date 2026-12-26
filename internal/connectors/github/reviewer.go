package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

func (a *Adapter) readReviewRequest(
	ctx context.Context, token contract.Secret, selected repositoryScope, number int64, item *contract.Item,
) (bool, error) {
	var response struct {
		Users []user `json:"users"`
	}
	path := "/repos/" + selected.repo + "/pulls/" + strconv.FormatInt(number, 10) + "/requested_reviewers"
	if _, _, err := a.get(ctx, token, path, nil, "", &response); err != nil {
		return false, err
	}
	if response.Users == nil {
		return false, contract.Fail(contract.ClassMalformed, errors.New("invalid GitHub requested reviewers"))
	}
	for _, reviewer := range response.Users {
		if !strings.EqualFold(reviewer.Login, selected.actor) {
			continue
		}
		if reviewer.ID < 1 {
			return false, contract.Fail(contract.ClassMalformed, errors.New("invalid GitHub requested reviewer identity"))
		}
		id := sha256.Sum256([]byte(item.ExternalID + "\x00" + strconv.FormatInt(reviewer.ID, 10)))
		item.ExternalID = reviewKind + ":" + hex.EncodeToString(id[:])
		item.Kind = reviewKind
		item.Participants = []contract.Party{{Handle: reviewer.Login}}
		return true, nil
	}
	return false, nil
}
