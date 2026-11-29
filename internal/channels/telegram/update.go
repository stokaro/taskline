package telegram

import (
	"cmp"
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/stokaro/taskline/internal/domain"
)

// Limits of what an update hands on.
const (
	// The most bytes of an argument of /start that is taken as a code:
	// the longest parameter of a deep link.
	maxPairingCode = 64
	// The most characters of the name of a command, and of the user name
	// it is addressed to.
	maxCommand = 32
	// The last date of a message the adapter takes: the end of the year
	// 9999.
	maxDate = 253402300799
)

// chatPrivate is the type of a chat of one user with the bot.
const chatPrivate = "private"

// update is an Update of the Bot API, with the members that name a chat
// of the bot. Every other member is skipped.
type update struct {
	ID                int64          `json:"update_id"`
	Message           *message       `json:"message"`
	EditedMessage     *message       `json:"edited_message"`
	ChannelPost       *message       `json:"channel_post"`
	EditedChannelPost *message       `json:"edited_channel_post"`
	CallbackQuery     *callbackQuery `json:"callback_query"`
}

// message is a Message, or the InaccessibleMessage of a callback query,
// which has the chat alone.
type message struct {
	From       *user  `json:"from"`
	SenderChat *chat  `json:"sender_chat"`
	Chat       *chat  `json:"chat"`
	Date       int64  `json:"date"`
	Text       string `json:"text"`
	// A message with either of these belongs to a chat of a business
	// account or to the chat a guest bot was called in, whose ID may be
	// that of another chat of the bot.
	BusinessConnectionID string `json:"business_connection_id"`
	GuestQueryID         string `json:"guest_query_id"`
}

type chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type user struct {
	ID int64 `json:"id"`
}

type callbackQuery struct {
	ID      string   `json:"id"`
	From    *user    `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

// decodeUpdates maps the result of getUpdates, in the order of the IDs.
// An update whose ID does not read is left out; a result in which none
// reads is not the documented JSON.
func decodeUpdates(result jsontext.Value) ([]domain.ChannelUpdate, *failure) {
	var raws []jsontext.Value
	if err := unmarshal(result, &raws); err != nil {
		return nil, undocumented()
	}
	out := make([]domain.ChannelUpdate, 0, len(raws))
	for _, raw := range raws {
		if u, ok := decodeUpdate(raw); ok {
			out = append(out, u)
		}
	}
	if len(out) == 0 && len(raws) > 0 {
		return nil, undocumented()
	}
	slices.SortStableFunc(out, func(a, b domain.ChannelUpdate) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// decodeUpdate maps one update, and reports false for one without an ID a
// channel can take: update identifiers are positive.
func decodeUpdate(raw jsontext.Value) (domain.ChannelUpdate, bool) {
	var u update
	if err := unmarshal(raw, &u); err != nil {
		// Something in the update is not the documented JSON. Its ID
		// alone still lets the offset move past it.
		var bare struct {
			ID int64 `json:"update_id"`
		}
		if err := unmarshal(raw, &bare); err != nil || bare.ID < 1 {
			return domain.ChannelUpdate{}, false
		}
		return domain.ChannelUpdate{ID: bare.ID, Kind: domain.UpdateOther}, true
	}
	if u.ID < 1 {
		return domain.ChannelUpdate{}, false
	}
	out := domain.ChannelUpdate{ID: u.ID, Kind: domain.UpdateOther}
	switch {
	case u.Message != nil:
		u.Message.read(&out)
	case u.CallbackQuery != nil:
		u.CallbackQuery.read(&out)
	default:
		// An edit or a channel post is never taken; it only names where
		// it came from.
		for _, m := range []*message{u.EditedMessage, u.ChannelPost, u.EditedChannelPost} {
			if m != nil {
				m.source(&out)
				break
			}
		}
	}
	return out, true
}

// source fills in where and when a person sent the message, and reports
// whether one did, in a chat of the bot.
func (m *message) source(out *domain.ChannelUpdate) bool {
	if !m.ownChat() || m.From == nil || !validID(m.From.ID) || m.SenderChat != nil {
		return false
	}
	out.Peer = domain.ChannelPeer{Conversation: strconv.FormatInt(m.Chat.ID, 10), Sender: strconv.FormatInt(m.From.ID, 10)}
	out.Private = m.Chat.Type == chatPrivate
	if m.Date > 0 && m.Date <= maxDate {
		out.SentAt = time.Unix(m.Date, 0).UTC()
	}
	return true
}

// ownChat reports whether the message names a chat of the bot itself.
func (m *message) ownChat() bool {
	return m.Chat != nil && validID(m.Chat.ID) && m.BusinessConnectionID == "" && m.GuestQueryID == ""
}

// validID reports whether id can be an identifier of a chat or a user.
func validID(id int64) bool { return id != 0 && id >= -maxID && id <= maxID }

// read maps a new message: text, a pairing or neither.
func (m *message) read(out *domain.ChannelUpdate) {
	if !m.source(out) || m.Text == "" {
		return
	}
	name, args, ok := command(m.Text)
	switch {
	case !ok:
		out.Kind, out.Text = domain.UpdateMessage, cut(m.Text, domain.MaxUpdateText)
	case name == "start" && len(args) == 1 && len(args[0]) <= maxPairingCode:
		out.Kind, out.Code = domain.UpdatePairing, args[0]
	}
}

// read maps a callback query. The user who pressed is the sender; the
// message is the bot's own and only names the chat.
func (q *callbackQuery) read(out *domain.ChannelUpdate) {
	if handle(q.ID) {
		out.ActionID = q.ID
	}
	if q.Message == nil || !q.Message.ownChat() || q.From == nil || !validID(q.From.ID) {
		return
	}
	out.Peer = domain.ChannelPeer{
		Conversation: strconv.FormatInt(q.Message.Chat.ID, 10), Sender: strconv.FormatInt(q.From.ID, 10),
	}
	out.Private = q.Message.Chat.Type == chatPrivate
	if out.ActionID != "" && q.Data != "" && len(q.Data) <= maxCallbackData {
		out.Kind, out.Reference = domain.UpdateAction, q.Data
	}
}

// handle reports whether id can be the ID of a callback query: 1 to
// [domain.MaxPeerLength] printable ASCII characters.
func handle(id string) bool {
	if id == "" || len(id) > domain.MaxPeerLength {
		return false
	}
	for i := range len(id) {
		if id[i] <= ' ' || id[i] > '~' {
			return false
		}
	}
	return true
}

// command reports whether the text begins with a command, and returns
// the name of the command in lower case and its arguments. A command is
// '/', a name, and optionally '@' and the user name of the bot it is
// for, up to white space or the end of the text.
func command(text string) (name string, args []string, ok bool) {
	rest, found := strings.CutPrefix(text, "/")
	if !found {
		return "", nil, false
	}
	head := rest
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		head, rest = rest[:i], rest[i:]
	} else {
		rest = ""
	}
	name, bot, addressed := strings.Cut(head, "@")
	if !word(name) || addressed && !word(bot) {
		return "", nil, false
	}
	return strings.ToLower(name), strings.Fields(rest), true
}

// word reports whether s is 1 to [maxCommand] ASCII letters, digits or
// underscores.
func word(s string) bool {
	if s == "" || len(s) > maxCommand {
		return false
	}
	for i := range len(s) {
		if !wordByte(s[i]) {
			return false
		}
	}
	return true
}

// cut returns s with at most limit code points.
func cut(s string, limit int) string {
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

// cutUnits returns s with at most limit UTF-16 code units, ending on a
// code point.
func cutUnits(s string, limit int) string {
	n := 0
	for i, r := range s {
		if n += utf16.RuneLen(r); n > limit {
			return s[:i]
		}
	}
	return s
}
