package slack

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

type message struct {
	Subtype   string `json:"subtype"`
	Channel   string `json:"channel"`
	DeletedID string `json:"deleted_ts"`
	Previous  *struct {
		Channel string `json:"channel"`
		ID      string `json:"ts"`
		Thread  string `json:"thread_ts"`
	} `json:"previous_message"`
	Changed *message `json:"message"`
	Type    string   `json:"type"`
	Text    string   `json:"text"`
	User    string   `json:"user"`
	Bot     string   `json:"bot_id"`
	ID      string   `json:"ts"`
	Thread  string   `json:"thread_ts"`
	Edited  *struct {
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

// A matching inner message cannot override conflicting metadata in
// the event envelope or the previous version of the message.
func (m *message) conflictsWithScope(s sourceScope) bool {
	if m.Channel != "" && m.Channel != s.channel ||
		m.Previous != nil && m.Previous.Channel != "" && m.Previous.Channel != s.channel {
		return true
	}
	if s.thread == "" {
		return false
	}
	return m.Thread != "" && m.Thread != s.thread ||
		m.Previous != nil && m.Previous.Thread != "" && m.Previous.Thread != s.thread
}

func (m *message) item(s sourceScope) (contract.Item, bool) {
	if m.Type != "message" || m.conflictsWithScope(s) {
		return contract.Item{}, false
	}
	switch m.Subtype {
	case "message_deleted":
		return m.deletion(s)
	case "message_changed":
		if m.Changed == nil || m.Changed.Subtype == "message_changed" || m.Changed.Subtype == "message_deleted" ||
			m.Changed.Edited == nil || m.Previous != nil && m.Previous.ID != m.Changed.ID {
			return contract.Item{}, false
		}
		return m.Changed.item(s)
	}
	return m.content(s)
}

func (m *message) deletion(s sourceScope) (contract.Item, bool) {
	start, ok := timestamp(m.DeletedID)
	deleted, valid := timestamp(m.ID)
	if !ok || !valid || deleted.Before(start) || m.Previous != nil && m.Previous.ID != m.DeletedID {
		return contract.Item{}, false
	}
	if s.thread != "" && m.DeletedID != s.thread && (m.Previous == nil || m.Previous.Thread != s.thread) {
		return contract.Item{}, false
	}
	return contract.Item{ExternalID: s.channel + ":" + m.DeletedID, Version: m.ID, UpdatedAt: deleted, Deleted: true}, true
}

func (m *message) content(s sourceScope) (contract.Item, bool) {
	start, ok := timestamp(m.ID)
	if !ok || s.thread != "" && m.ID != s.thread && m.Thread != s.thread {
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

// MatchesPermalink binds an externally read item to the same channel,
// timestamp and selected thread as the Slack API adapter.
func MatchesPermalink(src contract.Source, id, link string) bool {
	s, ok := parseSource(src)
	channel, ts, found := strings.Cut(id, ":")
	if !ok || !found || channel != s.channel {
		return false
	}
	msg := message{ID: ts}
	base, query, hasQuery := strings.Cut(link, "?")
	if hasQuery {
		q, err := url.ParseQuery(query)
		if err != nil || len(q) != 2 || len(q["thread_ts"]) != 1 || len(q["cid"]) != 1 || q.Get("cid") != channel {
			return false
		}
		msg.Thread = q.Get("thread_ts")
		if msg.Thread == "" || msg.Thread == ts || ts == s.thread {
			return false
		}
		link = base + "?" + q.Encode()
	}
	item, valid := msg.content(s)
	return valid && link == item.URL
}
