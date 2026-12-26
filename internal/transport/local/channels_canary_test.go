package local_test

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// canaryToken builds a token shaped like a provider's, digits, a colon
// and 35 characters, at run time, so no such literal is in the source.
func canaryToken() string {
	return strconv.Itoa(900000000+4242) + ":" + strings.Repeat("Canary7", 5)
}

// logText is everything the server logged, each entry with its message
// and attributes.
func (r *logRecorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, e := range r.entries {
		fmt.Fprintf(&b, "%s %s %v\n", e.Level, e.Msg, e.Attrs)
	}
	return b.String()
}

// TestChannelTokenAndCodeStayOutOfLogsAndAnswers sends a canary token
// through every method that takes one, in requests that succeed, fail at
// the secret store and do not decode, and a canary pairing code through
// channels.pair. The token reaches the secret side and nothing else: no
// log entry, no answer and no command of the command layer, which is what
// receipts and audit records are made from. The code is in the answer of
// channels.pair alone.
func TestChannelTokenAndCodeStayOutOfLogsAndAnswers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	token := canaryToken()
	s := newChannels(c)
	pin, err := domain.NewPairingCode(strings.NewReader("canarycode"))
	c.Assert(err, qt.IsNil)
	e := channelEntity(c)
	e.State.Pairing = e.State.Pairing.Begin(pin, at)
	s.svc.set(func(f *fakeChannels) {
		f.entity, f.list = e, []application.ChannelEntity{e}
		f.started = application.PairingStarted{Channel: e, Code: pin, ExpiresAt: e.State.Pairing.ExpiresAt, CommitSeq: 9}
	})
	p := s.peer(c)
	add := `{` + chanBase + `,"name":"work-bot","kind":"telegram","token":"` + token + `"}`
	set := `{"workspace_id":"` + wsID + `","id":"` + chanA + `","token":"` + token + `"}`
	change := `{` + chanBase + `,"id":"` + chanA + `","expected_revision":1}`

	var answers []string
	call := func(method, params string) ipc.Response {
		r := p.call(len(answers)+1, method, jsontext.Value(params))
		answers = append(answers, fmt.Sprintf("%s %+v", r.Result, r.Error))
		if r.Error != nil && r.Error.Data != nil {
			answers = append(answers, fmt.Sprintf("%+v", *r.Error.Data))
		}
		return r
	}
	// Requests that succeed.
	c.Assert(call(ipc.MethodChannelsAdd, add).Error, qt.IsNil)
	c.Assert(call(ipc.MethodChannelsSetToken, set).Error, qt.IsNil)
	// Requests that fail at the secret store, whose failure is logged.
	s.secrets.fail(errStore)
	c.Assert(code(c, call(ipc.MethodChannelsAdd, add)), qt.Equals, ipc.CodeSecretUnavailable)
	c.Assert(code(c, call(ipc.MethodChannelsSetToken, set)), qt.Equals, ipc.CodeSecretUnavailable)
	c.Assert(code(c, call(ipc.MethodChannelsRemove, change)), qt.Equals, ipc.CodeSecretUnavailable)
	s.secrets.fail(nil)
	// Requests the command layer fails, with an error the server logs.
	s.svc.set(func(f *fakeChannels) { f.err = errors.New("disk I/O error") })
	c.Assert(code(c, call(ipc.MethodChannelsAdd, add)), qt.Equals, ipc.CodeInternal)
	s.svc.set(func(f *fakeChannels) { f.err = nil })
	// Requests that do not decode: a member the method does not take, a
	// token of another type that holds the canary, and a method that
	// takes no token at all. The value of a member is never quoted; the
	// name of an unknown member is, to the caller that sent it.
	for _, bad := range []struct{ method, params string }{
		{ipc.MethodChannelsAdd, `{` + chanBase + `,"name":"work-bot","kind":"telegram","token":"` + token + `","extra":"` + token + `"}`},
		{ipc.MethodChannelsAdd, `{` + chanBase + `,"name":"work-bot","kind":"telegram","token":{"value":"` + token + `"}}`},
		{ipc.MethodChannelsAdd, `{` + chanBase + `,"name":"work-bot","kind":"telegram","token":["` + token + `"]}`},
		{ipc.MethodChannelsSetToken, `{"workspace_id":"` + wsID + `","id":"bogus","token":"` + token + ` "}`},
		{ipc.MethodChannelsUpdate, `{` + chanBase + `,"id":"` + chanA + `","expected_revision":1,"token":"` + token + `"}`},
	} {
		c.Assert(code(c, call(bad.method, bad.params)), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", bad.params))
	}
	// A frame that is no request at all, with the canary in it; the
	// server rejects it, logs the rejection and ends that connection.
	broken := s.peer(c)
	broken.send(`{"jsonrpc":"2.0","id":99,"method":"channels.add","params":{"token":"` + token + `"`)
	answers = append(answers, fmt.Sprintf("%+v", broken.recv().Error))
	c.Assert(s.logs.find("reject a frame"), qt.HasLen, 1)

	// The pairing code is in the answer of channels.pair and in no other.
	paired := result[ipc.PairChannelResult](c, p.call(100, ipc.MethodChannelsPair, jsontext.Value(chanRef)))
	c.Assert(paired.Code, qt.Equals, pin.Reveal())
	call(ipc.MethodChannelsGet, chanRef)
	call(ipc.MethodChannelsList, `{"workspace_id":"`+wsID+`"}`)
	call(ipc.MethodChannelsUnpair, change)
	call(ipc.MethodChannelsTest, chanRef)

	logs := s.logs.text()
	c.Assert(s.logs.find("channel secret store call failed"), qt.HasLen, 3, qt.Commentf("the failures are logged"))
	c.Assert(s.logs.find("request failed"), qt.HasLen, 1)
	for _, secret := range []string{token, pin.Reveal(), pin.Hash().String()} {
		c.Assert(logs, qt.Not(qt.Contains), secret, qt.Commentf("the log holds a secret"))
		for _, a := range answers {
			c.Assert(a, qt.Not(qt.Contains), secret, qt.Commentf("an answer holds a secret"))
		}
	}

	// The token reached the secret side, as it must, and no command.
	stored := 0
	for _, event := range s.trace.take() {
		if strings.HasPrefix(event, "store ") {
			c.Assert(event, qt.Equals, "store telegram "+chanA+" "+token)
			stored++
		}
	}
	c.Assert(stored, qt.Equals, 4)
	s.svc.mu.Lock()
	defer s.svc.mu.Unlock()
	c.Assert(len(s.svc.commands) > 8, qt.IsTrue)
	for _, cmd := range s.svc.commands {
		c.Assert(fmt.Sprintf("%+v %#v", cmd, cmd), qt.Not(qt.Contains), token, qt.Commentf("a command holds the token"))
	}
}
