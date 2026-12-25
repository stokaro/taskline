package telegram_test

import (
	"bytes"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/telegram"
	"github.com/stokaro/taskline/internal/domain"
)

// path returns the path of a method of the bot with the credentials.
func path(auth channels.Credentials, method string) string {
	return "/bot" + string(auth.Token) + "/" + method
}

// checkRequest checks what every request of the adapter has: a POST of
// JSON to the method of the bot, with the token in the path and nowhere
// else. The fake already checked the origin.
func checkRequest(c *qt.C, got seen, auth channels.Credentials, method string, body any) {
	c.Helper()
	c.Assert(got.Method, qt.Equals, http.MethodPost)
	c.Assert(got.Path, qt.Equals, path(auth, method))
	c.Assert(got.Header.Get("Content-Type"), qt.Equals, "application/json")
	c.Assert(got.Body, qt.JSONEquals, body)
	c.Assert(got.Body, qt.Not(qt.Contains), string(auth.Token))
	for name, values := range got.Header {
		c.Assert(strings.Join(values, " "), qt.Not(qt.Contains), string(auth.Token), qt.Commentf("the header %s", name))
	}
}

func TestAdapterServesTelegram(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var adapter channels.Adapter = telegram.New(telegram.Config{})
	c.Assert(adapter.Kind(), qt.Equals, domain.ChannelTelegram)
	c.Assert(telegram.New(telegram.Config{}).UsesOwnTransport(), qt.IsTrue)
	c.Assert(newFake(t, answers(http.StatusOK, "{}")).adapter().UsesOwnTransport(), qt.IsFalse)
}

func TestIdentify(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	transport := newFake(t, answers(http.StatusOK, fixture(t, "get_me.json")))

	got, err := transport.adapter().Identify(t.Context(), auth())
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, channels.Identity{ID: "7000000001", Name: "Taskline Test Bot", Handle: "taskline_test_bot"})
	checkRequest(c, transport.only(c), auth(), "getMe", map[string]any{})
	transport.settled(c, 64<<10)
}

func TestIdentifyBoundsTheNames(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	long := strings.Repeat("é", 300)
	transport := newFake(t, answers(http.StatusOK, `{"ok":true,"result":{"id":7000000001,"first_name":"`+long+`","username":"`+long+`"}}`))

	got, err := transport.adapter().Identify(t.Context(), auth())
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, channels.Identity{ID: "7000000001", Name: long[:2*128], Handle: long[:2*128]})

	// A bot without a user name, which the Bot API allows.
	transport = newFake(t, answers(http.StatusOK, `{"ok":true,"result":{"id":7000000001,"first_name":"Taskline Test Bot"}}`))
	got, err = transport.adapter().Identify(t.Context(), auth())
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, channels.Identity{ID: "7000000001", Name: "Taskline Test Bot"})
}

func TestIdentifyTakesOnlyTheIDOfABot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for id, want := range map[string]bool{
		"0": false, "1": true, "-1": false, "4503599627370495": true, "4503599627370496": false,
	} {
		transport := newFake(t, answers(http.StatusOK, `{"ok":true,"result":{"id":`+id+`}}`))
		got, err := transport.adapter().Identify(t.Context(), auth())
		c.Check(err == nil, qt.Equals, want, qt.Commentf("bot %s: %v", id, err))
		c.Check(got.ID == id, qt.Equals, want)
	}
}

func TestSendRequest(t *testing.T) {
	t.Parallel()
	refs := references(7)
	button := func(label string, i int) map[string]any {
		return map[string]any{"text": label, "callback_data": refs[i]}
	}
	markup := "*bold* _italic_ `code` [link](https://example.com) <b>tag</b> &amp; \\n #1"

	for _, tc := range []struct {
		name       string
		to         string
		msg        note
		references []string
		body       map[string]any
	}{
		{
			name: "text without actions has no keyboard and no parse mode",
			to:   "100000001", msg: note{text: "Reminder: Buy oat milk"},
			body: map[string]any{
				"chat_id": 100000001, "text": "Reminder: Buy oat milk", "link_preview_options": map[string]any{"is_disabled": true},
			},
		},
		{
			name: "text that looks like markup goes as it is",
			to:   "100000001", msg: note{text: markup},
			body: map[string]any{"chat_id": 100000001, "text": markup, "link_preview_options": map[string]any{"is_disabled": true}},
		},
		{
			name: "a group chat has a negative ID",
			to:   "-1001000000001", msg: note{text: "Reminder: Buy oat milk"},
			body: map[string]any{
				"chat_id": -1001000000001, "text": "Reminder: Buy oat milk", "link_preview_options": map[string]any{"is_disabled": true},
			},
		},
		{
			name: "one action is one button",
			to:   "100000001", msg: note{text: "Added: Buy oat milk", actions: labeled("Undo")}, references: refs[:1],
			body: map[string]any{
				"chat_id": 100000001, "text": "Added: Buy oat milk", "link_preview_options": map[string]any{"is_disabled": true},
				"reply_markup": map[string]any{"inline_keyboard": []any{[]any{button("Undo", 0)}}},
			},
		},
		{
			name: "the actions of a reminder fill two rows of three, in order",
			to:   "100000001",
			msg: note{
				text:    "Reminder: Buy oat milk",
				actions: labeled("Done", "Got it", "15 min", "1 hour", "Tomorrow", "Open"),
			},
			references: refs[:6],
			body: map[string]any{
				"chat_id": 100000001, "text": "Reminder: Buy oat milk", "link_preview_options": map[string]any{"is_disabled": true},
				"reply_markup": map[string]any{"inline_keyboard": []any{
					[]any{button("Done", 0), button("Got it", 1), button("15 min", 2)},
					[]any{button("1 hour", 3), button("Tomorrow", 4), button("Open", 5)},
				}},
			},
		},
		{
			name: "four actions make two rows of two",
			to:   "100000001", msg: note{text: "Reminder", actions: labeled("Done", "Got it", "15 min", "1 hour")}, references: refs[:4],
			body: map[string]any{
				"chat_id": 100000001, "text": "Reminder", "link_preview_options": map[string]any{"is_disabled": true},
				"reply_markup": map[string]any{"inline_keyboard": []any{
					[]any{button("Done", 0), button("Got it", 1)},
					[]any{button("15 min", 2), button("1 hour", 3)},
				}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))

			peer := domain.ChannelPeer{Conversation: tc.to, Sender: "100000001"}
			got, err := transport.adapter().SendContent(t.Context(), auth(), peer, tc.msg, tc.references)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, channels.Receipt{MessageID: "121"})
			request := transport.only(c)
			checkRequest(c, request, auth(), "sendMessage", tc.body)
			c.Assert(request.Body, qt.Not(qt.Contains), "parse_mode")
			c.Assert(request.Body, qt.Not(qt.Contains), "entities")
			transport.settled(c, 256<<10)
		})
	}
}

func TestSendLaysButtonsOutInEvenRows(t *testing.T) {
	t.Parallel()

	for n, want := range [][]int{{}, {1}, {2}, {3}, {2, 2}, {3, 2}, {3, 3}, {3, 2, 2}, {3, 3, 2}, {3, 3, 3}, {3, 3, 2, 2}} {
		c := qt.New(t)
		transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))
		labels := make([]string, n)
		for i := range labels {
			labels[i] = "Action " + string(rune('A'+i))
		}
		refs := references(n)

		_, err := transport.adapter().SendContent(t.Context(), auth(), ada(), note{text: "Reminder", actions: labeled(labels...)}, refs)
		c.Assert(err, qt.IsNil, qt.Commentf("%d actions", n))

		var sent struct {
			ReplyMarkup *struct {
				Rows [][]struct {
					Text string `json:"text"`
					Data string `json:"callback_data"`
				} `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		decode(c, transport.only(c).Body, &sent)
		if n == 0 {
			c.Assert(sent.ReplyMarkup, qt.IsNil, qt.Commentf("a message without actions has no keyboard"))
			continue
		}
		var sizes []int
		next := 0
		for _, row := range sent.ReplyMarkup.Rows {
			sizes = append(sizes, len(row))
			for _, b := range row {
				c.Assert(b.Text, qt.Equals, labels[next], qt.Commentf("%d actions, button %d", n, next))
				c.Assert(b.Data, qt.Equals, refs[next], qt.Commentf("%d actions, button %d", n, next))
				next++
			}
		}
		c.Assert(sizes, qt.DeepEquals, want, qt.Commentf("%d actions", n))
	}
}

// TestSendCarriesSealedReferences seals the references the runtime makes
// and checks that a callback button takes each as it is.
func TestSendCarriesSealedReferences(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	channel, err := domain.ParseChannelID("0c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	occurrence, err := domain.ParseOccurrenceID("0c000000-0000-4000-8000-000000000002")
	c.Assert(err, qt.IsNil)
	key := bytes.Repeat([]byte{7}, channelrouting.MinReferenceKey)
	expires := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)

	var (
		actions []channelrouting.Action
		refs    []string
	)
	for _, kind := range channelrouting.ActionKinds() {
		if !kind.Alert() {
			continue
		}
		a := channelrouting.Action{Kind: kind, Label: string(kind), Occurrence: occurrence, Generation: 3, Expires: expires}
		sealed, sealErr := channelrouting.Seal(key, channel, 1, a)
		c.Assert(sealErr, qt.IsNil)
		c.Assert(len(sealed) <= 64, qt.IsTrue, qt.Commentf("a callback button carries at most 64 bytes"))
		actions, refs = append(actions, a), append(refs, sealed)
	}
	transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))

	_, err = transport.adapter().SendContent(t.Context(), auth(), ada(), note{text: "Reminder", actions: actions}, refs)
	c.Assert(err, qt.IsNil)
	for _, ref := range refs {
		c.Assert(transport.only(c).Body, qt.Contains, `"callback_data":"`+ref+`"`)
	}
}

func TestSendRefusesBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	invalid := string([]byte{'a', 0xff, 'b'})
	fine := note{text: "Reminder: Buy oat milk", actions: labeled("Done", "Got it")}

	for _, tc := range []struct {
		name       string
		to         string
		msg        telegram.Content
		references []string
	}{
		{"no conversation", "", fine, references(2)},
		{"a user name", "@ada_example", fine, references(2)},
		{"a word", "chat", fine, references(2)},
		{"zero", "0", fine, references(2)},
		{"negative zero", "-0", fine, references(2)},
		{"a leading zero", "0100000001", fine, references(2)},
		{"a plus sign", "+100000001", fine, references(2)},
		{"a fraction", "100000001.0", fine, references(2)},
		{"an exponent", "1e9", fine, references(2)},
		{"a space before", " 100000001", fine, references(2)},
		{"a line break after", "100000001\n", fine, references(2)},
		{"a path", "100000001/../getMe", fine, references(2)},
		{"digits of another script", "１００", fine, references(2)},
		{"more than 52 bits", "4503599627370496", fine, references(2)},
		{"more than 52 bits below zero", "-4503599627370496", fine, references(2)},
		{"more than 64 bits", "92233720368547758070", fine, references(2)},
		{"the zero message", "100000001", note{}, nil},
		{"a zero message with text", "100000001", note{text: "Reminder", empty: true}, nil},
		{"no message", "100000001", nil, nil},
		{"text that is not UTF-8", "100000001", note{text: invalid}, nil},
		{"text of 4097 code points", "100000001", note{text: strings.Repeat("é", 4097)}, nil},
		{"a reference too few", "100000001", fine, references(1)},
		{"a reference too many", "100000001", fine, references(3)},
		{"references without actions", "100000001", note{text: "Reminder"}, references(1)},
		{"an empty reference", "100000001", fine, []string{references(1)[0], ""}},
		{"a reference of 65 bytes", "100000001", fine, []string{references(1)[0], strings.Repeat("r", 65)}},
		{"a reference that is not UTF-8", "100000001", fine, []string{invalid, references(1)[0]}},
		{"an empty label", "100000001", note{text: "Reminder", actions: labeled("Done", "")}, references(2)},
		{"a label that is not UTF-8", "100000001", note{text: "Reminder", actions: labeled(invalid, "Done")}, references(2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))

			peer := domain.ChannelPeer{Conversation: tc.to, Sender: "100000001"}
			got, err := transport.adapter().SendContent(t.Context(), auth(), peer, tc.msg, tc.references)
			c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultRejected, Op: opSend})
			c.Assert(got, qt.Equals, channels.Receipt{})
			c.Assert(transport.requests(), qt.HasLen, 0)
		})
	}
}

// TestSendRefusesTheZeroMessage goes through Send itself with the one
// message a test of this package can make.
func TestSendRefusesTheZeroMessage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))

	_, err := transport.adapter().Send(t.Context(), auth(), ada(), channels.Outgoing{})
	c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultRejected, Op: opSend})
	_, err = transport.adapter().Send(t.Context(), auth(), ada(), channels.Outgoing{References: references(1)})
	c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultRejected, Op: opSend})
	c.Assert(transport.requests(), qt.HasLen, 0)
}

func TestSendTakesTheLargestItMay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	transport := newFake(t, answers(http.StatusOK, fixture(t, "send_message.json")))
	msg := note{text: strings.Repeat("é", 4096), actions: labeled("Done")}
	peer := domain.ChannelPeer{Conversation: "4503599627370495", Sender: "100000001"}

	_, err := transport.adapter().SendContent(t.Context(), auth(), peer, msg, []string{strings.Repeat("r", 64)})
	c.Assert(err, qt.IsNil)
	c.Assert(transport.requests(), qt.HasLen, 1)
}

func TestReceiveRequest(t *testing.T) {
	t.Parallel()
	allowed := []any{"message", "callback_query"}

	for _, tc := range []struct {
		name  string
		after int64
		wait  time.Duration
		body  map[string]any
	}{
		{
			"the first call names no offset", 0, 25 * time.Second,
			map[string]any{"limit": 100, "timeout": 25, "allowed_updates": allowed},
		},
		{
			"the offset is one after the last update taken", 900000041, 25 * time.Second,
			map[string]any{"offset": 900000042, "limit": 100, "timeout": 25, "allowed_updates": allowed},
		},
		{
			"the wait goes in whole seconds", 41, 25*time.Second + 900*time.Millisecond,
			map[string]any{"offset": 42, "limit": 100, "timeout": 25, "allowed_updates": allowed},
		},
		{
			"less than a second is no wait", 41, 999 * time.Millisecond,
			map[string]any{"offset": 42, "limit": 100, "timeout": 0, "allowed_updates": allowed},
		},
		{
			"no wait", 41, 0,
			map[string]any{"offset": 42, "limit": 100, "timeout": 0, "allowed_updates": allowed},
		},
		{
			"a negative wait is no wait", 41, -time.Minute,
			map[string]any{"offset": 42, "limit": 100, "timeout": 0, "allowed_updates": allowed},
		},
		{
			"the longest wait is 50 seconds", 41, time.Hour,
			map[string]any{"offset": 42, "limit": 100, "timeout": 50, "allowed_updates": allowed},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			transport := newFake(t, answers(http.StatusOK, fixture(t, "get_updates_empty.json")))

			got, err := transport.adapter().Receive(t.Context(), auth(), tc.after, tc.wait)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.HasLen, 0)
			checkRequest(c, transport.only(c), auth(), "getUpdates", tc.body)
			transport.settled(c, 1<<20)
		})
	}
}

// TestReceiveNamesTheLargestOffset compares the text of the body: the
// number is too large for a comparison of decoded JSON to tell it from
// its neighbors.
func TestReceiveNamesTheLargestOffset(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	transport := newFake(t, answers(http.StatusOK, fixture(t, "get_updates_empty.json")))

	_, err := transport.adapter().Receive(t.Context(), auth(), math.MaxInt64-1, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(transport.only(c).Body, qt.Equals,
		`{"offset":9223372036854775807,"limit":100,"timeout":0,"allowed_updates":["message","callback_query"]}`)
}

func TestReceiveRefusesAnOffsetItCannotName(t *testing.T) {
	t.Parallel()

	for _, after := range []int64{-1, -2, math.MinInt64, math.MaxInt64} {
		c := qt.New(t)
		transport := newFake(t, answers(http.StatusOK, fixture(t, "get_updates_empty.json")))

		got, err := transport.adapter().Receive(t.Context(), auth(), after, 0)
		c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultRejected, Op: opReceive}, qt.Commentf("after %d", after))
		c.Assert(got, qt.IsNil)
		c.Assert(transport.requests(), qt.HasLen, 0, qt.Commentf("after %d", after))
	}
}

func TestAnswerRequest(t *testing.T) {
	t.Parallel()
	// A character outside the basic plane is two UTF-16 code units.
	const clef = "\U0001D11E"

	for _, tc := range []struct {
		name string
		text string
		body map[string]any
	}{
		{"without a notice", "", map[string]any{"callback_query_id": "429496729600000001"}},
		{"with a notice", "Completed: Buy oat milk", map[string]any{
			"callback_query_id": "429496729600000001", "text": "Completed: Buy oat milk",
		}},
		{"a notice of 200 characters", strings.Repeat("é", 200), map[string]any{
			"callback_query_id": "429496729600000001", "text": strings.Repeat("é", 200),
		}},
		{"a longer notice is cut", strings.Repeat("é", 201), map[string]any{
			"callback_query_id": "429496729600000001", "text": strings.Repeat("é", 200),
		}},
		{"a notice of 200 code units", strings.Repeat(clef, 100), map[string]any{
			"callback_query_id": "429496729600000001", "text": strings.Repeat(clef, 100),
		}},
		{"a cut ends on a character", "é" + strings.Repeat(clef, 100), map[string]any{
			"callback_query_id": "429496729600000001", "text": "é" + strings.Repeat(clef, 99),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			transport := newFake(t, answers(http.StatusOK, fixture(t, "answer_callback_query.json")))

			c.Assert(transport.adapter().Answer(t.Context(), auth(), "429496729600000001", tc.text), qt.IsNil)
			checkRequest(c, transport.only(c), auth(), "answerCallbackQuery", tc.body)
			transport.settled(c, 64<<10)
		})
	}
}

func TestAnswerRefusesBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	invalid := string([]byte{'a', 0xff})

	for _, tc := range []struct{ name, actionID, text string }{
		{"no action ID", "", "Done"},
		{"an action ID of 129 bytes", strings.Repeat("1", 129), "Done"},
		{"an action ID with a space", "42949 6729", "Done"},
		{"an action ID with a line break", "429496729\n", "Done"},
		{"an action ID that is not ASCII", "４２９", "Done"},
		{"an action ID that is not UTF-8", invalid, "Done"},
		{"a notice that is not UTF-8", "429496729600000001", invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			transport := newFake(t, answers(http.StatusOK, fixture(t, "answer_callback_query.json")))

			err := transport.adapter().Answer(t.Context(), auth(), tc.actionID, tc.text)
			c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultRejected, Op: opAnswer})
			c.Assert(transport.requests(), qt.HasLen, 0)
		})
	}
}

// TestEachCallCarriesOnlyItsOwnToken runs two channels through one
// adapter, in turn and at once: the token of a call is in the path of its
// own requests and in nothing of the other's.
func TestEachCallCarriesOnlyItsOwnToken(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	first, second := credentials("7000000001", "x"), credentials("7000000002", "y")
	transport := newFake(t, func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/getMe"):
			return reply(http.StatusOK, fixture(t, "get_me.json")), nil
		case strings.HasSuffix(req.URL.Path, "/sendMessage"):
			return reply(http.StatusOK, fixture(t, "send_message.json")), nil
		case strings.HasSuffix(req.URL.Path, "/getUpdates"):
			return reply(http.StatusOK, fixture(t, "get_updates_empty.json")), nil
		}
		return reply(http.StatusOK, fixture(t, "answer_callback_query.json")), nil
	})
	adapter := transport.adapter()

	const rounds = 8
	var wg sync.WaitGroup
	for _, auth := range []channels.Credentials{first, second} {
		for _, op := range operations() {
			c.Assert(op.call(t.Context(), adapter, auth), qt.IsNil)
			wg.Go(func() {
				for range rounds {
					if err := op.call(t.Context(), adapter, auth); err != nil {
						t.Errorf("%s: %v", op.op, err)
					}
				}
			})
		}
	}
	wg.Wait()

	requests := transport.requests()
	c.Assert(requests, qt.HasLen, 2*len(operations())*(rounds+1))
	counts := map[string]int{}
	for _, r := range requests {
		own, other := first, second
		if strings.HasPrefix(r.Path, "/bot"+string(second.Token)+"/") {
			own, other = second, first
		}
		c.Assert(strings.HasPrefix(r.Path, "/bot"+string(own.Token)+"/"), qt.IsTrue)
		parts := []string{r.Path, r.Body}
		for _, values := range r.Header {
			parts = append(parts, values...)
		}
		whole := strings.Join(parts, " ")
		c.Assert(whole, qt.Not(qt.Contains), string(other.Token))
		c.Assert(strings.Count(whole, string(own.Token)), qt.Equals, 1)
		counts[string(own.Token)]++
	}
	c.Assert(counts[string(first.Token)], qt.Equals, len(operations())*(rounds+1))
	c.Assert(counts[string(second.Token)], qt.Equals, len(operations())*(rounds+1))
}
