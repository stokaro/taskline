package wire

import (
	"net/http"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
)

// TestClientBoundsEachPhase: no phase of a call before its response waits
// for ever.
func TestClientBoundsEachPhase(t *testing.T) {
	t.Parallel()
	transport, ok := NewClient().Transport.(*http.Transport)
	qt.Assert(t, ok, qt.IsTrue)
	dialer := newDialer()
	qt.Assert(t, []time.Duration{
		dialer.Timeout, dialer.KeepAlive, transport.TLSHandshakeTimeout, transport.ResponseHeaderTimeout, transport.IdleConnTimeout,
	}, qt.DeepEquals, []time.Duration{30 * time.Second, 30 * time.Second, 10 * time.Second, 2 * time.Minute, 90 * time.Second})
}
