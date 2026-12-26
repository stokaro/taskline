package telegram_test

import (
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// The reference the buttons of the fixtures carry: 62 characters, as a
// sealed one has.
const fixtureReference = "c3ludGhldGljLXJlZmVyZW5jZS1mb3ItYS10ZXN0LWZpeHR1cmUtMDAwMDAwMQ"

// sentAt returns the time of a message of the fixtures, which are sent a
// number of seconds after the first.
func sentAt(seconds int) time.Time {
	return time.Date(2026, 11, 18, 11, 6, 40, 0, time.UTC).Add(time.Duration(seconds) * time.Second)
}

// receive returns what Receive makes of an answer of getUpdates.
func receive(c *qt.C, body string) ([]domain.ChannelUpdate, error) {
	c.Helper()
	transport := newFake(c, answers(http.StatusOK, body))
	got, err := transport.adapter().Receive(c.Context(), auth(), 0, 0)
	transport.settled(c, 1<<20)
	return got, err
}

// result returns an answer of getUpdates with the updates.
func result(updates ...string) string {
	return `{"ok":true,"result":[` + strings.Join(updates, ",") + `]}`
}

// The parts of the updates the tests write themselves.
const (
	adaUser     = `{"id":100000001,"is_bot":false,"first_name":"Ada"}`
	privateChat = `{"id":100000001,"first_name":"Ada","type":"private"}`
)

// textUpdate returns the update of a text message of Ada in her private
// chat. The text is a JSON string, quotes included.
func textUpdate(id int, text string) string {
	return `{"update_id":` + strconv.Itoa(id) + `,"message":{"message_id":1,"from":` + adaUser + `,"chat":` + privateChat +
		`,"date":1795000000,"text":` + text + `}}`
}

// callbackUpdate returns the update of a callback query with the members.
func callbackUpdate(id int, members string) string {
	return `{"update_id":` + strconv.Itoa(id) + `,"callback_query":{` + members + `}}`
}

// The message a callback query of the tests comes from.
const callbackMessage = `"message":{"message_id":9,"chat":` + privateChat + `,"date":1795000000}`

// TestUpdatesOfTheContractFixture maps one answer with every kind of
// update the adapter tells apart.
func TestUpdatesOfTheContractFixture(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	bo := domain.ChannelPeer{Conversation: "-1001000000001", Sender: "100000002"}
	long := strings.Repeat("a", 4094) + "\U0001D11E\U0001D11E"

	want := []struct {
		name   string
		update domain.ChannelUpdate
	}{
		{"a text message in a private chat", domain.ChannelUpdate{
			ID: 900000001, Kind: domain.UpdateMessage, Peer: ada(), Private: true, SentAt: sentAt(0), Text: "Buy oat milk",
		}},
		{"/start with a code", domain.ChannelUpdate{
			ID: 900000002, Kind: domain.UpdatePairing, Peer: ada(), Private: true, SentAt: sentAt(10), Code: "KQ7M2XWP9R",
		}},
		{"/start alone", domain.ChannelUpdate{ID: 900000003, Kind: domain.UpdateOther, Peer: ada(), Private: true, SentAt: sentAt(20)}},
		{"another command", domain.ChannelUpdate{ID: 900000004, Kind: domain.UpdateOther, Peer: ada(), Private: true, SentAt: sentAt(30)}},
		{"a callback query", domain.ChannelUpdate{
			ID: 900000005, Kind: domain.UpdateAction, Peer: ada(), Private: true,
			Reference: fixtureReference, ActionID: "429496729600000001",
		}},
		{"an edited message", domain.ChannelUpdate{ID: 900000006, Kind: domain.UpdateOther, Peer: ada(), Private: true, SentAt: sentAt(0)}},
		{"a message in a group, from a person with the name of the peer", domain.ChannelUpdate{
			ID: 900000007, Kind: domain.UpdateMessage, Peer: bo, SentAt: sentAt(50), Text: "Buy oat milk",
		}},
		{"a message without a sender", domain.ChannelUpdate{ID: 900000008, Kind: domain.UpdateOther}},
		{"a message without text", domain.ChannelUpdate{ID: 900000009, Kind: domain.UpdateOther, Peer: ada(), Private: true, SentAt: sentAt(70)}},
		{"a text longer than an update carries", domain.ChannelUpdate{
			ID: 900000010, Kind: domain.UpdateMessage, Peer: ada(), Private: true, SentAt: sentAt(80), Text: long,
		}},
		{"/start for the bot by name, in a group", domain.ChannelUpdate{
			ID: 900000011, Kind: domain.UpdatePairing, Peer: bo, SentAt: sentAt(90), Code: "KQ7M2XWP9R",
		}},
		{"a message of an anonymous administrator", domain.ChannelUpdate{ID: 900000012, Kind: domain.UpdateOther}},
		{"a callback query without a message", domain.ChannelUpdate{
			ID: 900000013, Kind: domain.UpdateOther, ActionID: "429496729600000002",
		}},
		{"a callback query without data", domain.ChannelUpdate{
			ID: 900000014, Kind: domain.UpdateOther, Peer: ada(), Private: true, ActionID: "429496729600000003",
		}},
		{"a callback query of a message the bot cannot read", domain.ChannelUpdate{
			ID: 900000015, Kind: domain.UpdateAction, Peer: ada(), Private: true,
			Reference: fixtureReference, ActionID: "429496729600000004",
		}},
		{"a channel post", domain.ChannelUpdate{ID: 900000016, Kind: domain.UpdateOther}},
		{"a change of the bot's membership", domain.ChannelUpdate{ID: 900000017, Kind: domain.UpdateOther}},
		{"/start with two arguments", domain.ChannelUpdate{
			ID: 900000018, Kind: domain.UpdateOther, Peer: ada(), Private: true, SentAt: sentAt(130),
		}},
		{"text that begins with a slash and is no command", domain.ChannelUpdate{
			ID: 900000019, Kind: domain.UpdateMessage, Peer: ada(), Private: true, SentAt: sentAt(140),
			Text: "/etc/hosts needs a new entry",
		}},
		{"a message of a business account", domain.ChannelUpdate{ID: 900000020, Kind: domain.UpdateOther}},
		{"a kind of update the adapter does not know", domain.ChannelUpdate{ID: 900000021, Kind: domain.UpdateOther}},
	}

	got, err := receive(c, fixture(t, "get_updates.json"))
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.HasLen, len(want))
	for i, w := range want {
		c.Assert(got[i], qt.DeepEquals, w.update, qt.Commentf("%s", w.name))
	}
	c.Assert(len([]rune(got[9].Text)), qt.Equals, domain.MaxUpdateText)
}

func TestMessageKinds(t *testing.T) {
	t.Parallel()
	code64 := strings.Repeat("K", 64)

	for _, tc := range []struct {
		name string
		// text is the JSON string of the message's text.
		text string
		kind domain.UpdateKind
		// want is the text of a message or the code of a pairing.
		want string
	}{
		{"plain text", `"Buy oat milk"`, domain.UpdateMessage, "Buy oat milk"},
		{"text with a slash inside", `"Review a/b test"`, domain.UpdateMessage, "Review a/b test"},
		{"text of white space", `"  "`, domain.UpdateMessage, "  "},
		{"a word that is no command", `"start KQ7M2XWP9R"`, domain.UpdateMessage, "start KQ7M2XWP9R"},
		{"a slash alone", `"/"`, domain.UpdateMessage, "/"},
		{"a slash and a space", `"/ start"`, domain.UpdateMessage, "/ start"},
		{"a path", `"/etc/hosts"`, domain.UpdateMessage, "/etc/hosts"},
		{"a slash and a hyphenated word", `"/follow-up with Bo"`, domain.UpdateMessage, "/follow-up with Bo"},
		{"a slash and a word of another script", `"/купить молоко"`, domain.UpdateMessage, "/купить молоко"},
		{"a name of 33 characters", `"/` + strings.Repeat("a", 33) + `"`, domain.UpdateMessage, "/" + strings.Repeat("a", 33)},
		{"a command for nobody", `"/start@ KQ7M2XWP9R"`, domain.UpdateMessage, "/start@ KQ7M2XWP9R"},
		{"a space before the slash", `" /start KQ7M2XWP9R"`, domain.UpdateMessage, " /start KQ7M2XWP9R"},

		{"/start with a code", `"/start KQ7M2XWP9R"`, domain.UpdatePairing, "KQ7M2XWP9R"},
		{"the code is taken as sent", `"/start kq7m2xwp9r"`, domain.UpdatePairing, "kq7m2xwp9r"},
		{"a code that is no pairing code", `"/start hello!"`, domain.UpdatePairing, "hello!"},
		{"/start in capitals", `"/START KQ7M2XWP9R"`, domain.UpdatePairing, "KQ7M2XWP9R"},
		{"/start for a bot by name", `"/start@taskline_test_bot KQ7M2XWP9R"`, domain.UpdatePairing, "KQ7M2XWP9R"},
		{"spaces around the code", `"/start   KQ7M2XWP9R  "`, domain.UpdatePairing, "KQ7M2XWP9R"},
		{"a line break before the code", `"/start\nKQ7M2XWP9R"`, domain.UpdatePairing, "KQ7M2XWP9R"},
		{"a tab before the code", `"/start\tKQ7M2XWP9R"`, domain.UpdatePairing, "KQ7M2XWP9R"},
		{"a code of 64 bytes", `"/start ` + code64 + `"`, domain.UpdatePairing, code64},

		{"/start alone", `"/start"`, domain.UpdateOther, ""},
		{"/start and a space", `"/start "`, domain.UpdateOther, ""},
		{"/start for a bot by name, alone", `"/start@taskline_test_bot"`, domain.UpdateOther, ""},
		{"/start with two arguments", `"/start KQ7M2XWP9R now"`, domain.UpdateOther, ""},
		{"a code of 65 bytes", `"/start ` + code64 + `K"`, domain.UpdateOther, ""},
		{"a command that begins like /start", `"/startle KQ7M2XWP9R"`, domain.UpdateOther, ""},
		{"/start_ with a code", `"/start_ KQ7M2XWP9R"`, domain.UpdateOther, ""},
		{"/help", `"/help"`, domain.UpdateOther, ""},
		{"/help with words", `"/help me with this"`, domain.UpdateOther, ""},
		{"a command of 32 characters", `"/` + strings.Repeat("a", 32) + `"`, domain.UpdateOther, ""},
		{"no text", `""`, domain.UpdateOther, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			want := domain.ChannelUpdate{ID: 5, Kind: tc.kind, Peer: ada(), Private: true, SentAt: sentAt(0)}
			switch tc.kind {
			case domain.UpdateMessage:
				want.Text = tc.want
			case domain.UpdatePairing:
				want.Code = tc.want
			case domain.UpdateAction, domain.UpdateOther:
			}

			got, err := receive(c, result(textUpdate(5, tc.text)))
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.DeepEquals, []domain.ChannelUpdate{want})
		})
	}
}

func TestUpdateOrigins(t *testing.T) {
	t.Parallel()
	const head = `{"update_id":5,"message":{"message_id":1,`
	other := domain.ChannelUpdate{ID: 5, Kind: domain.UpdateOther}
	message := domain.ChannelUpdate{ID: 5, Kind: domain.UpdateMessage, Peer: ada(), Private: true, Text: "Buy oat milk"}
	action := domain.ChannelUpdate{ID: 5, Kind: domain.UpdateAction, Peer: ada(), Private: true, Reference: "ref", ActionID: "77"}
	groupMessage, groupAction := message, action
	groupMessage.Private, groupMessage.SentAt, groupAction.Private = false, sentAt(0), false
	dated := message
	dated.SentAt = sentAt(0)
	latest := message
	latest.SentAt = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	pressed, unanswerable := other, other
	pressed.ActionID = "77"
	pressedByAda := pressed
	pressedByAda.Peer, pressedByAda.Private = ada(), true
	unanswerable.Peer, unanswerable.Private = ada(), true
	longest := action
	longest.Reference = strings.Repeat("r", 64)
	longestID := action
	longestID.ActionID = strings.Repeat("7", 128)

	for _, tc := range []struct {
		name   string
		update string
		want   domain.ChannelUpdate
	}{
		{"a message with its date", head + `"from":` + adaUser + `,"chat":` + privateChat + `,"date":1795000000,"text":"Buy oat milk"}}`, dated},
		{"a message without a date", head + `"from":` + adaUser + `,"chat":` + privateChat + `,"text":"Buy oat milk"}}`, message},
		{"a date of zero", head + `"from":` + adaUser + `,"chat":` + privateChat + `,"date":0,"text":"Buy oat milk"}}`, message},
		{"a date before the epoch", head + `"from":` + adaUser + `,"chat":` + privateChat + `,"date":-5,"text":"Buy oat milk"}}`, message},
		{
			"the last date", head + `"from":` + adaUser + `,"chat":` + privateChat + `,"date":253402300799,"text":"Buy oat milk"}}`,
			latest,
		},
		{
			"a date after the last", head + `"from":` + adaUser + `,"chat":` + privateChat + `,"date":253402300800,"text":"Buy oat milk"}}`,
			message,
		},
		{
			"a chat of the type group",
			head + `"from":` + adaUser + `,"chat":{"id":100000001,"type":"group"},"date":1795000000,"text":"Buy oat milk"}}`,
			groupMessage,
		},
		{
			"a chat without a type",
			head + `"from":` + adaUser + `,"chat":{"id":100000001},"date":1795000000,"text":"Buy oat milk"}}`, groupMessage,
		},
		{
			"a chat whose type is written another way",
			head + `"from":` + adaUser + `,"chat":{"id":100000001,"type":"Private"},"date":1795000000,"text":"Buy oat milk"}}`,
			groupMessage,
		},
		{"no sender", head + `"chat":` + privateChat + `,"date":1795000000,"text":"Buy oat milk"}}`, other},
		{"a sender without an ID", head + `"from":{"first_name":"Ada"},"chat":` + privateChat + `,"text":"Buy oat milk"}}`, other},
		{"a sender with the ID zero", head + `"from":{"id":0},"chat":` + privateChat + `,"text":"Buy oat milk"}}`, other},
		{"a sender ID over 52 bits", head + `"from":{"id":4503599627370496},"chat":` + privateChat + `,"text":"Buy oat milk"}}`, other},
		{"no chat", head + `"from":` + adaUser + `,"date":1795000000,"text":"Buy oat milk"}}`, other},
		{"a chat with the ID zero", head + `"from":` + adaUser + `,"chat":{"id":0,"type":"private"},"text":"Buy oat milk"}}`, other},
		{
			"a chat ID over 52 bits",
			head + `"from":` + adaUser + `,"chat":{"id":-4503599627370496,"type":"private"},"text":"Buy oat milk"}}`, other,
		},
		{
			"a message on behalf of a chat",
			head + `"from":` + adaUser + `,"sender_chat":{"id":-1001000000001,"type":"supergroup"},"chat":` + privateChat +
				`,"text":"Buy oat milk"}}`,
			other,
		},
		{
			"a message through a business connection",
			head + `"from":` + adaUser + `,"chat":` + privateChat + `,"business_connection_id":"synthetic","text":"Buy oat milk"}}`,
			other,
		},
		{
			"a message of a guest query",
			head + `"from":` + adaUser + `,"chat":` + privateChat + `,"guest_query_id":"synthetic","text":"Buy oat milk"}}`, other,
		},

		{"a callback query", callbackUpdate(5, `"id":"77","from":`+adaUser+`,`+callbackMessage+`,"data":"ref"`), action},
		{
			"a callback query in a group",
			callbackUpdate(5, `"id":"77","from":`+adaUser+`,"message":{"message_id":9,"chat":{"id":100000001,"type":"group"}},"data":"ref"`),
			groupAction,
		},
		{
			"data of 64 bytes",
			callbackUpdate(5, `"id":"77","from":`+adaUser+`,`+callbackMessage+`,"data":"`+strings.Repeat("r", 64)+`"`), longest,
		},
		{
			"data of 65 bytes",
			callbackUpdate(5, `"id":"77","from":`+adaUser+`,`+callbackMessage+`,"data":"`+strings.Repeat("r", 65)+`"`), pressedByAda,
		},
		{"empty data", callbackUpdate(5, `"id":"77","from":`+adaUser+`,`+callbackMessage+`,"data":""`), pressedByAda},
		{"no data", callbackUpdate(5, `"id":"77","from":`+adaUser+`,`+callbackMessage), pressedByAda},
		{"no message", callbackUpdate(5, `"id":"77","from":`+adaUser+`,"inline_message_id":"synthetic","data":"ref"`), pressed},
		{"a message without a chat", callbackUpdate(5, `"id":"77","from":`+adaUser+`,"message":{"message_id":9},"data":"ref"`), pressed},
		{
			"a message of a business account",
			callbackUpdate(5, `"id":"77","from":`+adaUser+`,"message":{"chat":`+privateChat+`,"business_connection_id":"synthetic"},"data":"ref"`),
			pressed,
		},
		{"nobody who pressed", callbackUpdate(5, `"id":"77",`+callbackMessage+`,"data":"ref"`), pressed},
		{"a presser with the ID zero", callbackUpdate(5, `"id":"77","from":{"id":0},`+callbackMessage+`,"data":"ref"`), pressed},
		{"no ID of the query", callbackUpdate(5, `"from":`+adaUser+`,`+callbackMessage+`,"data":"ref"`), unanswerable},
		{"an empty ID of the query", callbackUpdate(5, `"id":"","from":`+adaUser+`,`+callbackMessage+`,"data":"ref"`), unanswerable},
		{
			"an ID of the query of 128 bytes",
			callbackUpdate(5, `"id":"`+strings.Repeat("7", 128)+`","from":`+adaUser+`,`+callbackMessage+`,"data":"ref"`), longestID,
		},
		{
			"an ID of the query of 129 bytes",
			callbackUpdate(5, `"id":"`+strings.Repeat("7", 129)+`","from":`+adaUser+`,`+callbackMessage+`,"data":"ref"`), unanswerable,
		},
		{
			"an ID of the query with a space",
			callbackUpdate(5, `"id":"7 7","from":`+adaUser+`,`+callbackMessage+`,"data":"ref"`), unanswerable,
		},

		{
			"an edited message of a person",
			`{"update_id":5,"edited_message":{"from":` + adaUser + `,"chat":` + privateChat + `,"date":1795000000,"text":"Buy oat milk"}}`,
			domain.ChannelUpdate{ID: 5, Kind: domain.UpdateOther, Peer: ada(), Private: true, SentAt: sentAt(0)},
		},
		{
			"an edited channel post",
			`{"update_id":5,"edited_channel_post":{"chat":{"id":-1001000000002,"type":"channel"},"date":1795000000,"text":"A post"}}`,
			other,
		},
		{"an update with an ID alone", `{"update_id":5}`, other},
		{"a message that is null", `{"update_id":5,"message":null}`, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := receive(c, result(tc.update))
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.DeepEquals, []domain.ChannelUpdate{tc.want})
		})
	}
}

// TestOddUpdatesDoNotCostTheOthers checks what Receive documents for an
// update that is not the documented JSON: with its ID it is an update of
// the kind other, without one it is left out, and the rest of the answer
// is returned either way, in the order of the IDs.
func TestOddUpdatesDoNotCostTheOthers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	text := func(id int64, text string) domain.ChannelUpdate {
		return domain.ChannelUpdate{ID: id, Kind: domain.UpdateMessage, Peer: ada(), Private: true, SentAt: sentAt(0), Text: text}
	}
	other := func(id int64) domain.ChannelUpdate { return domain.ChannelUpdate{ID: id, Kind: domain.UpdateOther} }

	got, err := receive(c, result(
		textUpdate(12, `"twelve"`),
		`{"update_id":11,"message":"not an object"}`,
		`{"update_id":10,"message":{"from":`+adaUser+`,"chat":{"id":"100000001","type":"private"},"text":"a chat ID in quotes"}}`,
		`{"update_id":9,"message":{"from":{"id":1.5},"chat":`+privateChat+`,"text":"a fraction for an ID"}}`,
		`{"update_id":8,"callback_query":[1,2,3]}`,
		`{"update_id":7,"message":{"from":`+adaUser+`,"chat":`+privateChat+`,"date":"yesterday","text":"a date in words"}}`,
		`{"message":{"from":`+adaUser+`,"chat":`+privateChat+`,"text":"no ID"}}`,
		`{"update_id":"6","message":{"from":`+adaUser+`,"chat":`+privateChat+`,"text":"an ID in quotes"}}`,
		`{"update_id":0,"message":{"from":`+adaUser+`,"chat":`+privateChat+`,"text":"the ID zero"}}`,
		`{"update_id":-4,"message":{"from":`+adaUser+`,"chat":`+privateChat+`,"text":"a negative ID"}}`,
		`{"update_id":92233720368547758070}`,
		`{"update_id":3.5}`,
		`null`, `7`, `"text"`, `[]`, `true`,
		textUpdate(2, `"two"`),
		`{"update_id":13,"update_id":14,"message":{"from":`+adaUser+`,"from":`+adaUser+`,"chat":`+privateChat+
			`,"date":1795000000,"text":"a name twice"}}`,
		textUpdate(15, `"half of a pair: \ud834 and \udd1e"`),
		textUpdate(16, "\"a byte that is not UTF-8: \xff\""),
		textUpdate(1, `"one"`),
	))
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, []domain.ChannelUpdate{
		text(1, "one"), text(2, "two"), other(7), other(8), other(9), other(10), other(11), text(12, "twelve"),
		text(14, "a name twice"), text(15, "half of a pair: � and �"), text(16, "a byte that is not UTF-8: �"),
	})
}

func TestUpdatesWithEqualIDsKeepTheirOrder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	got, err := receive(c, result(textUpdate(5, `"first"`), textUpdate(4, `"before"`), textUpdate(5, `"second"`)))
	c.Assert(err, qt.IsNil)
	var texts []string
	for _, u := range got {
		texts = append(texts, u.Text)
	}
	c.Assert(texts, qt.DeepEquals, []string{"before", "first", "second"})
}

func TestReceiveWithoutUpdates(t *testing.T) {
	t.Parallel()

	for _, body := range []string{fixture(t, "get_updates_empty.json"), `{"ok":true,"result":null}`} {
		c := qt.New(t)
		got, err := receive(c, body)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", body))
		c.Assert(got, qt.HasLen, 0, qt.Commentf("%s", body))
	}
}

// TestReceiveFaultsOnAResultItCannotPlace checks the answers that report
// success with nothing a consumer can take: no error would let it ask for
// the same answer again at once, forever.
func TestReceiveFaultsOnAResultItCannotPlace(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, body string }{
		{"no result", `{"ok":true}`},
		{"a result that is an object", `{"ok":true,"result":{}}`},
		{"a result that is a number", `{"ok":true,"result":5}`},
		{"a result that is text", `{"ok":true,"result":"none"}`},
		{"one update without an ID", result(`{"message":{"from":` + adaUser + `,"chat":` + privateChat + `,"text":"no ID"}}`)},
		{"updates without IDs", result(`{}`, `null`, `{"update_id":"5"}`, `{"update_id":0}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := receive(c, tc.body)
			c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnavailable, Op: opReceive, Status: http.StatusOK})
			c.Assert(got, qt.IsNil)
		})
	}
}

// endless returns a body that begins like an answer of getUpdates and
// never ends.
func endless() io.ReadCloser {
	return io.NopCloser(io.MultiReader(strings.NewReader(`{"ok":true,"result":[`), spaces{}))
}

// spaces is a reader of spaces without an end.
type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

// tooLong answers a request with a body longer than any call reads.
func tooLong(*http.Request) (*http.Response, error) {
	resp := reply(http.StatusOK, "")
	resp.Body = endless()
	return resp, nil
}

// TestReceiveAsksForFewerUpdatesAfterALongAnswer checks that an answer
// over the limit is not read, and that the next request asks for a
// smaller batch without a wait.
func TestReceiveAsksForFewerUpdatesAfterALongAnswer(t *testing.T) {
	t.Parallel()
	type params struct {
		Offset  int64 `json:"offset"`
		Limit   int   `json:"limit"`
		Timeout int   `json:"timeout"`
	}
	asked := func(c *qt.C, transport *fake) []params {
		var out []params
		for _, r := range transport.requests() {
			var p params
			decode(c, r.Body, &p)
			out = append(out, p)
		}
		return out
	}

	t.Run("ten updates fit", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		transport := newFake(t, inTurn(tooLong, answers(http.StatusOK, result(textUpdate(42, `"Buy oat milk"`)))))

		got, err := transport.adapter().Receive(t.Context(), auth(), 41, 25*time.Second)
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.HasLen, 1)
		c.Assert(got[0].ID, qt.Equals, int64(42))
		c.Assert(asked(c, transport), qt.DeepEquals, []params{{42, 100, 25}, {42, 10, 0}})
		transport.settled(c, 1<<20)
	})

	t.Run("one update fits", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		steps := append(slices.Repeat([]responder{tooLong}, 2), answers(http.StatusOK, result(textUpdate(42, `"Buy oat milk"`))))
		transport := newFake(t, inTurn(steps...))

		got, err := transport.adapter().Receive(t.Context(), auth(), 41, 25*time.Second)
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.HasLen, 1)
		c.Assert(asked(c, transport), qt.DeepEquals, []params{{42, 100, 25}, {42, 10, 0}, {42, 1, 0}})
		transport.settled(c, 1<<20)
	})

	t.Run("one update is too long", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		transport := newFake(t, tooLong)

		got, err := transport.adapter().Receive(t.Context(), auth(), 41, 25*time.Second)
		c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultUnavailable, Op: opReceive, Status: http.StatusOK})
		c.Assert(got, qt.IsNil)
		c.Assert(asked(c, transport), qt.DeepEquals, []params{{42, 100, 25}, {42, 10, 0}, {42, 1, 0}})
		transport.settled(c, 1<<20)
	})

	t.Run("another fault ends the call", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		transport := newFake(t, inTurn(tooLong, answers(http.StatusConflict, fixture(t, "error_409_other_consumer.json"))))

		_, err := transport.adapter().Receive(t.Context(), auth(), 41, 25*time.Second)
		c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{Code: domain.FaultConflict, Op: opReceive, Status: http.StatusConflict})
		c.Assert(asked(c, transport), qt.DeepEquals, []params{{42, 100, 25}, {42, 10, 0}})
	})
}
