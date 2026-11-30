package gmail

import (
	"context"
	"errors"
	"mime"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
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
		Headers []header `json:"headers"`
	} `json:"payload"`
}

type header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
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
	title, author := messageHeaders(msg.Payload.Headers)
	return contract.Item{
		ExternalID: msg.ID, Version: msg.HistoryID, Kind: "email_message", Thread: msg.Thread,
		Title: title, Body: msg.Snippet, BodyTruncated: true, Author: author,
		URL: mailPrefix + url.PathEscape(account) + "/#all/" + msg.Thread, CreatedAt: at, UpdatedAt: at,
	}, nil
}

func messageHeaders(headers []header) (string, contract.Party) {
	var title string
	var sender contract.Party
	for _, h := range headers {
		switch strings.ToLower(h.Name) {
		case "subject":
			title = h.Value
			if decoded, err := new(mime.WordDecoder).DecodeHeader(title); err == nil {
				title = decoded
			}
		case "from":
			if address, err := mail.ParseAddress(h.Value); err == nil {
				sender = contract.Party{Name: address.Name, Handle: address.Address}
			}
		}
	}
	return title, sender
}
