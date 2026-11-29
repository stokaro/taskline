package channels_test

import (
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

func TestSecretReferences(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	id, err := domain.ParseChannelID("0c000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)

	token, key := channels.TokenRef(domain.ChannelTelegram, id), channels.KeyRef(domain.ChannelTelegram, id)
	c.Assert(token, qt.Equals, "channel/telegram/0c000000-0000-4000-8000-000000000001/token")
	c.Assert(key, qt.Equals, "channel/telegram/0c000000-0000-4000-8000-000000000001/key")
	for _, ref := range []string{token, key} {
		c.Assert(len(ref) <= channels.MaxSecretRef, qt.IsTrue)
		c.Assert(ref, qt.Matches, `[A-Za-z0-9/._-]+`, qt.Commentf("the characters a secret store accepts in a reference"))
	}
}

func TestCredentialsAreNeverPrinted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	secret := "synthetic-token-" + "value"
	auth := channels.Credentials{Token: []byte(secret)}

	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		c.Assert(fmt.Sprintf(format, auth), qt.Equals, "[channel credentials]", qt.Commentf("%s", format))
		c.Assert(fmt.Sprintf(format, &auth), qt.Not(qt.Contains), secret, qt.Commentf("a pointer, %s", format))
	}
}

func TestFaultErrorText(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, tc := range []struct {
		fault channels.FaultError
		want  string
	}{
		{channels.FaultError{Code: domain.FaultUnavailable, Op: "receive"}, "channel receive: unavailable"},
		{channels.FaultError{Code: domain.FaultBlocked, Op: "send", Status: 403}, "channel send: blocked (status 403)"},
		{
			channels.FaultError{Code: domain.FaultRateLimited, Op: "send", Status: 429, RetryAfter: 30 * time.Second},
			"channel send: rate_limited (status 429)",
		},
		{channels.FaultError{Code: domain.FaultUnavailable, Op: "send", Ambiguous: true}, "channel send: unavailable, outcome unknown"},
	} {
		var err error = &tc.fault
		c.Assert(err.Error(), qt.Equals, tc.want)
	}
}
