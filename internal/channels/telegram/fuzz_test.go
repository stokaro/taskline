package telegram_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// FuzzReceive gives Receive any bytes as the answer of getUpdates. It
// returns a fault of its own or updates that keep what the mapping
// promises, whatever the bytes are.
func FuzzReceive(f *testing.F) {
	for _, name := range []string{
		"get_updates.json", "get_updates_empty.json", "get_me.json", "error_429_retry_after.json", "error_502_bad_gateway.html",
	} {
		f.Add([]byte(fixture(f, name)))
	}
	f.Add([]byte(result(
		textUpdate(3, `"/start KQ7M2XWP9R"`), `{"update_id":2,"message":"odd"}`, `{"update_id":"1"}`, `null`,
		callbackUpdate(4, `"id":"77","from":`+adaUser+`,`+callbackMessage+`,"data":"ref"`),
		textUpdate(5, `"half of a pair: \ud834"`),
	)))
	f.Add([]byte(`{"ok":true,"result":[{"update_id":9223372036854775807,"message":{"date":253402300800}}]}`))

	f.Fuzz(func(t *testing.T, body []byte) {
		transport := newFake(t, answers(http.StatusOK, string(body)))

		got, err := transport.adapter().Receive(t.Context(), auth(), 0, 0)
		if err != nil {
			fault, ok := err.(*channels.FaultError) //nolint:errorlint // the adapter returns the fault itself
			if !ok || fault.Op != opReceive || !slices.Contains(domain.ChannelFaults(), fault.Code) || fault.Ambiguous || got != nil {
				t.Fatalf("not a fault of a receive: %#v with %d updates", err, len(got))
			}
			return
		}
		last := int64(1)
		for i := range got {
			u := &got[i]
			if problem := first(origin(u), sizes(u), byKind(u)); problem != "" {
				t.Fatalf("%s: %+v", problem, *u)
			}
			if u.ID < last {
				t.Fatalf("update %d comes after update %d", u.ID, last)
			}
			last = u.ID
		}
	})
}

// first returns the first text that is not empty.
func first(texts ...string) string {
	for _, text := range texts {
		if text != "" {
			return text
		}
	}
	return ""
}

// origin names what is wrong with where and when an update of any kind
// came from, or returns "".
func origin(u *domain.ChannelUpdate) string {
	paired := chatID(u.Peer.Conversation) && chatID(u.Peer.Sender)
	switch {
	case u.ID < 1:
		return "an ID below 1"
	case !u.Peer.IsZero() && !paired:
		return "a peer that is neither empty nor two IDs"
	case u.Private && u.Peer.IsZero():
		return "a private update without a peer"
	case !u.SentAt.IsZero() && (u.SentAt.Location() != time.UTC || u.SentAt.Year() < 1970 || u.SentAt.Year() > 9999):
		return "a time out of its range"
	}
	return ""
}

// sizes names what is wrong with the text of an update of any kind, or
// returns "".
func sizes(u *domain.ChannelUpdate) string {
	switch {
	case !utf8.ValidString(u.Text + u.Code + u.Reference + u.ActionID):
		return "text that is not UTF-8"
	case len(u.Code) > 64 || len(u.Reference) > 64 || len(u.ActionID) > domain.MaxPeerLength:
		return "a member that is too long"
	case utf8.RuneCountInString(u.Text) > domain.MaxUpdateText:
		return "text that is too long"
	}
	return ""
}

// chatID reports whether s is an ID as the adapter writes one.
func chatID(s string) bool {
	id, err := strconv.ParseInt(s, 10, 64)
	return err == nil && id != 0 && id < 1<<52 && id > -(1<<52) && strconv.FormatInt(id, 10) == s
}

// byKind names what is wrong with an update for its kind, or returns "".
func byKind(u *domain.ChannelUpdate) string {
	var wrong bool
	switch u.Kind {
	case domain.UpdateMessage:
		wrong = u.Peer.IsZero() || u.Text == "" || u.Code+u.Reference+u.ActionID != ""
	case domain.UpdatePairing:
		wrong = u.Peer.IsZero() || u.Code == "" || strings.ContainsFunc(u.Code, unicode.IsSpace) || u.Text+u.Reference+u.ActionID != ""
	case domain.UpdateAction:
		wrong = u.Peer.IsZero() || u.Reference == "" || u.ActionID == "" || !u.SentAt.IsZero() || u.Text+u.Code != ""
	case domain.UpdateOther:
		wrong = u.Text+u.Code+u.Reference != ""
	default:
		return "an unknown kind"
	}
	if wrong {
		return "members that do not fit the kind " + string(u.Kind)
	}
	return ""
}
