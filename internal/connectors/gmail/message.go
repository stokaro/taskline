package gmail

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/email"
)

type messageRef struct {
	ID     string `json:"id"`
	Thread string `json:"threadId"`
}

type message struct {
	messageRef

	HistoryID string   `json:"historyId"`
	Labels    []string `json:"labelIds"`
	Date      string   `json:"internalDate"`
	Snippet   string   `json:"snippet"`
	Payload   struct {
		Headers []email.Header `json:"headers"`
	} `json:"payload"`
}

func validID(value string) bool {
	const allowed = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_-"
	return value != "" && len(value) <= 128 && !strings.ContainsFunc(value, func(r rune) bool {
		return !strings.ContainsRune(allowed, r)
	})
}

func (a *Adapter) detail(ctx context.Context, token contract.Secret, account string, ref *messageRef, label string) (contract.Item, error) {
	var msg message
	fields := url.Values{"format": {"full"}, "fields": {"id,threadId,historyId,internalDate,snippet,payload(headers),labelIds"}}
	if err := a.get(ctx, token, myMailbox+"/messages/"+ref.ID, fields, &msg); err != nil {
		return contract.Item{}, err
	}
	date, err := strconv.ParseInt(msg.Date, 10, 64)
	if msg.ID != ref.ID || msg.Thread != ref.Thread || err != nil || date <= 0 {
		return contract.Item{}, contract.Fail(contract.ClassMalformed, errors.New("the Gmail message was different or malformed"))
	}
	if label != "" && !slices.Contains(msg.Labels, label) {
		return contract.Item{}, errMissing
	}
	at := time.UnixMilli(date).UTC()
	excerpt := email.Message{
		ID: msg.ID, ThreadID: msg.Thread, Revision: msg.HistoryID, Headers: msg.Payload.Headers, Snippet: msg.Snippet,
		URL: mailPrefix + url.PathEscape(account) + "/#all/" + msg.Thread, CreatedAt: at, UpdatedAt: at,
	}
	return excerpt.Item(), nil
}
