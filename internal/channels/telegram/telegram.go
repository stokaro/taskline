// Package telegram is the Telegram Bot API adapter of a notification
// channel (docs/notifications.md). It only carries: it sends the messages
// internal/channelrouting built, returns the updates the Bot API had, and
// decides nothing about either.
//
// # Endpoint
//
// Every call is an HTTPS POST with a JSON body to https://api.telegram.org.
// The origin is a constant: no configuration, argument or answer changes
// it. The adapter hands each request to its transport itself and never to
// an http.Client, so nothing follows a redirect, which would carry the
// token in its URL to another host. An answer with a 3xx status is a
// fault, and so is an answer longer than the call reads.
//
// # Credentials
//
// One [Adapter] serves every Telegram channel and keeps no token: each
// call takes the credentials of its channel. The token is a segment of
// the URL path, so its shape is checked before any request: digits, a
// colon, then 30 to 64 letters, digits, '_' or '-'. A token of another
// shape is [domain.FaultUnauthorized] without a request. No error of this
// package holds a token, a URL or text of the provider: a transport error
// names the URL, so it is classified and dropped, never wrapped or
// returned. The package logs nothing.
//
// # Faults
//
// Every failure is a [*channels.FaultError]. The HTTP status and the
// error_code of the answer classify it, and the description only tells a
// chat that is gone from another bad request:
//
//   - 401 and 404: [domain.FaultUnauthorized]. Every request is on the
//     path of a bot, so 404 means the Bot API knows no such token.
//   - 403, and 400 "chat not found": [domain.FaultBlocked].
//   - 409: [domain.FaultConflict], another consumer or a webhook.
//   - 429: [domain.FaultRateLimited] with the wait the answer asks for,
//     between one second and one hour, and 30 seconds when it names none.
//   - Any other 4xx: [domain.FaultRejected].
//   - Everything else is [domain.FaultUnavailable]: a 5xx, a redirect, a
//     body that is not the documented JSON or is too long, a transport
//     error, a timeout, and a context that is done.
//
// A context that is done is a fault like any other and never a bare
// context error. A caller that needs to tell its own cancellation from an
// outage checks the context it passed.
//
// A failed Send has Ambiguous set unless the message certainly was not
// accepted: the arguments or the token were refused before any request,
// the context was done before it, the provider answered with a 4xx, or
// the adapter's own transport never got a connection for the request. Any
// other failure may have left a message behind: a transport error after a
// connection was there, a timeout, a 5xx (a gateway can report a failure
// of a request the Bot API carried out), a redirect, and a success whose
// receipt cannot be read. With a transport from [Config] nothing tells
// whether a failed request left, so every transport error is ambiguous.
//
// # Updates
//
// [Adapter.Receive] documents how an update of the Bot API becomes a
// [domain.ChannelUpdate].
//
// The Bot API facts this package relies on were checked on 2026-11-29
// against https://core.telegram.org/bots/api (Bot API 10.5) and
// https://core.telegram.org/bots/features. The statuses and descriptions
// of errors are not part of that reference; they are the ones the Bot API
// is known to answer with.
package telegram

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// The operations of the adapter, as a fault names them.
const (
	opIdentify = "identify"
	opSend     = "send"
	opReceive  = "receive"
	opAnswer   = "answer"
)

// Times of a call.
const (
	// The bound of a call that does not wait for updates.
	callTimeout = 30 * time.Second
	// The longest Receive lets the Bot API hold a request.
	maxWait = 50 * time.Second
	// How much longer than the wait for updates the exchange of a Receive
	// may take, so the answer of a wait that passed still arrives.
	receiveGrace = 10 * time.Second
)

// The most bytes of an answer a call reads.
const (
	// For getMe and answerCallbackQuery.
	maxSmallBody = 64 << 10
	// For sendMessage, whose answer repeats the message.
	maxSendBody = 256 << 10
	// For getUpdates.
	maxUpdatesBody = 1 << 20
)

// Limits of what the adapter sends and returns.
const (
	// The most characters of the text of a message the Bot API takes.
	maxMessageText = 4096
	// The most bytes of the data of a callback button.
	maxCallbackData = 64
	// The most characters of the notice of an answered callback query.
	maxNotice = 200
	// The most buttons the adapter puts in one row.
	maxRow = 3
	// The bound of an identifier of a chat or a user: 52 significant bits.
	maxID = 1<<52 - 1
	// The most code points of the name or the user name of a bot the
	// adapter returns. The Bot API allows 64 and 32.
	maxIdentityText = 128
)

// Config configures an [Adapter]. The zero Config is the one the product
// uses.
type Config struct {
	// Transport makes the HTTPS exchanges. Nil means a transport of the
	// adapter's own: TLS 1.2 or later, HTTP/1.1, no proxy and nothing else
	// taken from the environment, bounded times to dial, to shake hands
	// and to wait for an answer, and a bounded set of idle connections.
	// Tests hand in a fake. Whatever it is, the adapter gives it requests
	// for https://api.telegram.org only.
	Transport http.RoundTripper
}

// Adapter carries the messages of Telegram channels to and from the Bot
// API. It holds a transport and nothing of a channel, so one Adapter
// serves all of them, and its methods may be called concurrently.
type Adapter struct {
	transport http.RoundTripper
	// traced reports that the transport is the adapter's own, whose
	// connection trace tells whether a failed request left.
	traced bool
}

var _ channels.Adapter = (*Adapter)(nil)

// New returns an adapter.
func New(cfg Config) *Adapter {
	// A type switch, since the mutation sweep inverts a comparison with
	// nil, and the tests' calls would then leave for the real Bot API.
	switch transport := cfg.Transport.(type) {
	case nil:
		return &Adapter{transport: newTransport(), traced: true}
	default:
		return &Adapter{transport: transport}
	}
}

// Kind returns [domain.ChannelTelegram].
func (*Adapter) Kind() domain.ChannelKind { return domain.ChannelTelegram }

// Identify asks getMe whom the token belongs to: the ID of the bot in
// decimal, its name and its user name. The name and the user name are
// text of the provider for display, cut to 128 code points; nothing may
// decide by them.
func (a *Adapter) Identify(ctx context.Context, auth channels.Credentials) (channels.Identity, error) {
	result, f := a.call(ctx, auth, request{method: "getMe", params: struct{}{}, timeout: callTimeout, maxBody: maxSmallBody})
	if f != nil {
		return channels.Identity{}, f.fault(opIdentify)
	}
	var bot struct {
		ID        int64  `json:"id"`
		FirstName string `json:"first_name"`
		Username  string `json:"username"`
	}
	if err := unmarshal(result, &bot); err != nil || bot.ID < 1 || bot.ID > maxID {
		return channels.Identity{}, undocumented().fault(opIdentify)
	}
	return channels.Identity{
		ID:     strconv.FormatInt(bot.ID, 10),
		Name:   cut(bot.FirstName, maxIdentityText),
		Handle: cut(bot.Username, maxIdentityText),
	}, nil
}

// content is what the adapter reads of a message. The exported API takes
// a [channelrouting.Message] for it and nothing else.
type content interface {
	IsZero() bool
	Text() string
	Actions() []channelrouting.Action
}

// Send sends the message with sendMessage to the chat the peer's
// conversation names, and returns the ID of the sent message in decimal.
// The sender of the peer is not used: a chat is all the Bot API takes.
//
// The text goes as plain text, without a parse mode, so nothing in it is
// markup, and with link previews off. The actions become the buttons of
// an inline keyboard, in their order, in rows of at most three that are
// as even as they go; a button shows the label of its action and carries
// the reference at the same index as its callback data.
//
// Send refuses, as [domain.FaultRejected] and without a request, what
// [channels.Outgoing.Check] refuses: the zero message, a message made for
// another channel than the one the call names, and references that are
// not one sealed reference for each action. It refuses the same way a
// conversation that is not a chat ID in decimal, text that is not valid
// UTF-8 or is longer than 4096 code points, and a label that is empty or
// not valid UTF-8.
//
// The package comment says when a failed Send is ambiguous.
func (a *Adapter) Send(
	ctx context.Context, auth channels.Credentials, to domain.ChannelPeer, out channels.Outgoing,
) (channels.Receipt, error) {
	// The check of the port comes before anything else, so a message made
	// for another channel never leaves through this one.
	if out.Check() != nil {
		return channels.Receipt{}, refused().fault(opSend)
	}
	return a.deliver(ctx, auth, to, out.Message, out.References)
}

func (a *Adapter) deliver(
	ctx context.Context, auth channels.Credentials, to domain.ChannelPeer, msg content, references []string,
) (channels.Receipt, error) {
	params, ok := sendParams(to, msg, references)
	if !ok {
		return channels.Receipt{}, refused().fault(opSend)
	}
	result, f := a.call(ctx, auth, request{method: "sendMessage", params: params, timeout: callTimeout, maxBody: maxSendBody})
	if f == nil {
		var sent struct {
			MessageID *int64 `json:"message_id"`
		}
		if err := unmarshal(result, &sent); err == nil && sent.MessageID != nil {
			return channels.Receipt{MessageID: strconv.FormatInt(*sent.MessageID, 10)}, nil
		}
		// The Bot API accepted the message and its receipt cannot be read.
		f = undocumented()
	}
	fault := f.fault(opSend)
	fault.Ambiguous = f.ambiguous
	return channels.Receipt{}, fault
}

// sendMessage is the parameters of the method of that name. It has no
// parse mode and no entities: the text is plain.
type sendMessage struct {
	ChatID      int64       `json:"chat_id"`
	Text        string      `json:"text"`
	LinkPreview linkPreview `json:"link_preview_options"`
	ReplyMarkup *keyboard   `json:"reply_markup,omitzero"`
}

type linkPreview struct {
	IsDisabled bool `json:"is_disabled"`
}

// keyboard is an InlineKeyboardMarkup.
type keyboard struct {
	Rows [][]button `json:"inline_keyboard"`
}

// button is an InlineKeyboardButton that sends its data back.
type button struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

// sendParams builds the parameters of a sendMessage, or reports false for
// arguments Send refuses. Text that is not valid UTF-8 is refused where
// the parameters are encoded: JSON cannot carry it.
func sendParams(to domain.ChannelPeer, msg content, references []string) (sendMessage, bool) {
	chat, ok := chatID(to.Conversation)
	if !ok || msg == nil || msg.IsZero() {
		return sendMessage{}, false
	}
	text, actions := msg.Text(), msg.Actions()
	if text == "" || utf8.RuneCountInString(text) > maxMessageText || len(references) != len(actions) {
		return sendMessage{}, false
	}
	buttons := make([]button, len(actions))
	for i := range actions {
		if actions[i].Label == "" || references[i] == "" || len(references[i]) > maxCallbackData {
			return sendMessage{}, false
		}
		buttons[i] = button{Text: actions[i].Label, CallbackData: references[i]}
	}
	return sendMessage{ChatID: chat, Text: text, LinkPreview: linkPreview{IsDisabled: true}, ReplyMarkup: layout(buttons)}, true
}

// chatID parses a conversation as the ID of a chat: a decimal integer in
// its shortest form, not zero and within the 52 bits of an identifier of
// the Bot API. A user name, which sendMessage also takes, is refused.
func chatID(conversation string) (int64, bool) {
	id, err := strconv.ParseInt(conversation, 10, 64)
	if err != nil || id == 0 || id > maxID || id < -maxID || strconv.FormatInt(id, 10) != conversation {
		return 0, false
	}
	return id, true
}

// layout puts the buttons in rows of at most [maxRow], in order and as
// even as they go: four buttons make two rows of two. No button is no
// keyboard.
func layout(buttons []button) *keyboard {
	if len(buttons) == 0 {
		return nil
	}
	rows := (len(buttons) + maxRow - 1) / maxRow
	out := make([][]button, 0, rows)
	for row := range rows {
		left := rows - row
		n := (len(buttons) + left - 1) / left
		out = append(out, buttons[:n])
		buttons = buttons[n:]
	}
	return &keyboard{Rows: out}
}

// getUpdates is the parameters of the method of that name.
type getUpdates struct {
	Offset         int64    `json:"offset,omitzero"`
	Limit          int      `json:"limit"`
	Timeout        int64    `json:"timeout"`
	AllowedUpdates []string `json:"allowed_updates"`
}

// Receive asks getUpdates for the updates after the offset: messages and
// callback queries, at most 100. It lets the Bot API hold the request for
// the wait, in whole seconds and at most 50, and gives the exchange ten
// seconds more than that, within the caller's context. With an offset of
// 0 it names none, so the Bot API starts at the earliest update it holds.
// A negative offset is refused as [domain.FaultRejected] without a
// request: the Bot API would read it as a position from the end and drop
// what is before it.
//
// An answer longer than 1 MiB is not read. Receive asks again for 10
// updates and then for 1, without a wait, so a batch of long messages
// cannot stop a consumer; one update longer than that is a fault.
//
// The updates come back in the order of their IDs, each as follows:
//
//   - The ID is update_id. The peer is the chat and the user, both in
//     decimal; Private says that the chat is of the type "private"; SentAt
//     is the date of the message in UTC.
//   - A message of a person whose text is no command is
//     [domain.UpdateMessage], with the text cut to
//     [domain.MaxUpdateText] code points.
//   - The command /start, also as /start@name, with exactly one argument
//     of at most 64 bytes is [domain.UpdatePairing], and the argument, as
//     sent, is the code.
//   - A callback query with a message and with data of 1 to 64 bytes is
//     [domain.UpdateAction]: the data is the reference, the ID of the
//     query is the action ID, the peer is the chat of the message and the
//     user who pressed. SentAt stays zero. The ID of a query is 1 to 128
//     printable ASCII characters; a query with another ID is
//     [domain.UpdateOther] without an action ID.
//   - Everything else is [domain.UpdateOther] and is returned too, so the
//     offset moves past it: /start with no argument or with several, any
//     other command, a message without text, an edited message, a channel
//     post, a callback query without a message or without data, and every
//     kind of update the adapter does not take. It has the peer when the
//     update is a message a person sent in a chat of the bot or a callback
//     query with a message, and the action ID when it is a callback query,
//     so its sender's client can be told to stop waiting.
//
// A command is '/', 1 to 32 letters of the Latin alphabet, digits or
// underscores, and optionally '@' with a user name, followed by white
// space or the end of the text. Other text that begins with '/' is a
// message.
//
// A message is a person's only with a user as its sender. One sent on
// behalf of a chat, as by an anonymous administrator or a channel, or
// received through a business connection or as a guest, is
// [domain.UpdateOther] without a peer: its user is a stand-in, or its
// chat ID may be that of another chat of the bot.
//
// An update that is not the documented JSON does not cost the others. If
// its update_id reads, it is [domain.UpdateOther] with that ID. If not,
// it is left out, and taking a later update moves the offset past it. An
// answer in which no update has an ID is a fault, as is one that is not
// JSON at all.
func (a *Adapter) Receive(
	ctx context.Context, auth channels.Credentials, after int64, wait time.Duration,
) ([]domain.ChannelUpdate, error) {
	if after < 0 || after == math.MaxInt64 {
		return nil, refused().fault(opReceive)
	}
	params := getUpdates{Timeout: int64(min(max(wait, 0), maxWait) / time.Second), AllowedUpdates: []string{"message", "callback_query"}}
	if after > 0 {
		params.Offset = after + 1
	}
	var f *failure
	for _, batch := range [...]int{100, 10, 1} {
		params.Limit = batch
		var updates []domain.ChannelUpdate
		if updates, f = a.poll(ctx, auth, params); f == nil {
			return updates, nil
		}
		if !f.tooLarge {
			break
		}
		// The updates are there: a smaller batch needs no wait.
		params.Timeout = 0
	}
	return nil, f.fault(opReceive)
}

// poll makes one getUpdates call and maps the updates of its answer.
func (a *Adapter) poll(ctx context.Context, auth channels.Credentials, params getUpdates) ([]domain.ChannelUpdate, *failure) {
	result, f := a.call(ctx, auth, request{
		method: "getUpdates", params: params, maxBody: maxUpdatesBody,
		timeout: time.Duration(params.Timeout)*time.Second + receiveGrace,
	})
	if f != nil {
		return nil, f
	}
	return decodeUpdates(result)
}

// answerCallbackQuery is the parameters of the method of that name.
type answerCallbackQuery struct {
	ID   string `json:"callback_query_id"`
	Text string `json:"text,omitzero"`
}

// Answer tells answerCallbackQuery that the action was handled. The
// text, when not empty, is the notice the Bot API shows; it is cut to 200
// UTF-16 code units, which is within 200 characters however the Bot API
// counts them. An action ID that is not 1 to 128 printable ASCII
// characters, and text that is not valid UTF-8, are refused as
// [domain.FaultRejected] without a request.
func (a *Adapter) Answer(ctx context.Context, auth channels.Credentials, actionID, text string) error {
	if !handle(actionID) {
		return refused().fault(opAnswer)
	}
	params := answerCallbackQuery{ID: actionID, Text: cutUnits(text, maxNotice)}
	_, f := a.call(ctx, auth, request{method: "answerCallbackQuery", params: params, timeout: callTimeout, maxBody: maxSmallBody})
	if f != nil {
		return f.fault(opAnswer)
	}
	return nil
}
