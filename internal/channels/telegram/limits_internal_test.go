package telegram

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// TestIdentifiersAreBounded takes each value at its limit and refuses the
// next one.
func TestIdentifiersAreBounded(t *testing.T) {
	t.Parallel()
	for id, want := range map[int64]bool{0: false, 1: true, -1: true, maxID: true, -maxID: true, maxID + 1: false, -maxID - 1: false} {
		qt.Check(t, validID(id), qt.Equals, want, qt.Commentf("ID %d", id))
		got, ok := chatID(strconv.FormatInt(id, 10))
		qt.Check(t, ok, qt.Equals, want, qt.Commentf("chat %d", id))
		qt.Check(t, got == id, qt.Equals, want || id == 0, qt.Commentf("chat %d", id))
		raw := fmt.Sprintf(`{"update_id":%d}`, id)
		_, ok = decodeUpdate([]byte(raw))
		qt.Check(t, ok, qt.Equals, id > 0, qt.Commentf("update %d", id))
		_, ok = decodeUpdate([]byte(strings.Replace(raw, "}", `,"message":"text"}`, 1)))
		qt.Check(t, ok, qt.Equals, id > 0, qt.Commentf("update %d, whose message is none", id))
	}
	for id, want := range map[string]bool{
		"": false, "!": true, "~": true, " ": false, "\x7f": false, "a b": false,
		strings.Repeat("a", domain.MaxPeerLength): true, strings.Repeat("a", domain.MaxPeerLength+1): false,
	} {
		qt.Check(t, handle(id), qt.Equals, want, qt.Commentf("callback %q", id))
	}
	secret := ":" + strings.Repeat("a", minTokenSecret-4)
	for token, want := range map[string]bool{
		"0" + secret + "azAZ": true, "9" + secret + "09_-": true, "/" + secret + "azAZ": false, ":" + secret + "azAZ": false,
		"0" + secret + "aaa`": false, "0" + secret + "aaa{": false, "0" + secret + "aaa@": false, "0" + secret + "aaa[": false,
		"0" + secret + "aaa/": false, "0" + secret + "aaa:": false,
	} {
		qt.Check(t, validToken([]byte(token)), qt.Equals, want, qt.Commentf("token %q", token))
	}
}

func TestCommandsAreRead(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]struct {
		name string
		args []string
		ok   bool
	}{
		"/start":              {"start", nil, true},
		"/Start@Desk_bot a b": {"start", []string{"a", "b"}, true},
		"/start\n code ":      {"start", []string{"code"}, true},
		"/ start":             {},
		"/":                   {},
		" /start":             {},
		"/start@":             {},
		"/start-now":          {},
		"start":               {},
	} {
		name, args, ok := command(text)
		qt.Check(t, []any{name, ok, len(args)}, qt.DeepEquals, []any{want.name, want.ok, len(want.args)}, qt.Commentf("%q", text))
		for i := range want.args {
			qt.Check(t, args[i], qt.Equals, want.args[i], qt.Commentf("%q", text))
		}
	}
}

// TestAnswersAreSettled: the error code of a body wins over the status
// only when it is the code of an error.
func TestAnswersAreSettled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		body   string
		want   int
	}{
		{http.StatusOK, `{"ok":true,"result":1}`, 0},
		{299, `{"ok":true,"result":1}`, 0},
		{300, `{"ok":true,"result":1}`, 300},
		{199, `{"ok":true,"result":1}`, 199},
		{http.StatusBadGateway, `{"ok":false,"error_code":399}`, http.StatusBadGateway},
		{http.StatusBadGateway, `{"ok":false,"error_code":400}`, 400},
		{http.StatusBadRequest, `{"ok":false,"error_code":599}`, 599},
		{http.StatusBadRequest, `{"ok":false,"error_code":600}`, http.StatusBadRequest},
		{http.StatusBadRequest, `{"ok":true,"error_code":500}`, http.StatusBadRequest},
	} {
		_, f := settle(tc.status, []byte(tc.body), int64(len(tc.body)), nil)
		var got int
		if f != nil {
			got = f.status
		}
		qt.Check(t, got, qt.Equals, tc.want, qt.Commentf("HTTP %d with %s", tc.status, tc.body))
	}
}
