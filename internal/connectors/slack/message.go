package slack

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

type message struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	User   string `json:"user"`
	Bot    string `json:"bot_id"`
	ID     string `json:"ts"`
	Thread string `json:"thread_ts"`
	Edited *struct {
		ID string `json:"ts"`
	} `json:"edited"`
}

// timestamp parses a Slack message ID without floating point rounding.
func timestamp(id string) (time.Time, bool) {
	sec, frac, ok := strings.Cut(id, ".")
	if !ok || len(frac) != 6 || sec == "" || len(sec) > 12 || sec[0] == '0' ||
		!digits(sec) || !digits(frac) {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(sec, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	microseconds, err := strconv.ParseInt(frac, 10, 32)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(seconds, microseconds*1000).UTC(), true
}

func digits(value string) bool {
	return !strings.ContainsFunc(value, func(r rune) bool { return r < '0' || r > '9' })
}

func (m *message) item(s sourceScope) (contract.Item, bool) {
	start, ok := timestamp(m.ID)
	if !ok || m.Type != "message" || s.thread != "" && m.ID != s.thread && m.Thread != s.thread {
		return contract.Item{}, false
	}
	changed, version := start, m.ID
	if m.Edited != nil {
		when, valid := timestamp(m.Edited.ID)
		if !valid || when.Before(start) {
			return contract.Item{}, false
		}
		changed, version = when, m.Edited.ID
	}
	link := s.linkPrefix() + "p" + strings.Replace(m.ID, ".", "", 1)
	var thread string
	if m.Thread != "" {
		if _, valid := timestamp(m.Thread); !valid {
			return contract.Item{}, false
		}
		thread = s.channel + ":" + m.Thread
		if m.Thread != m.ID {
			link += "?" + (url.Values{"thread_ts": {m.Thread}, "cid": {s.channel}}).Encode()
		}
	}
	title, _, _ := strings.Cut(m.Text, "\n")
	author := m.User
	if author == "" {
		author = m.Bot
	}
	return contract.Item{
		ExternalID: s.channel + ":" + m.ID, Version: version, Kind: "message", Thread: thread,
		URL: link, Title: title, Body: m.Text, Author: contract.Party{Handle: author},
		CreatedAt: start, UpdatedAt: changed,
	}, true
}
