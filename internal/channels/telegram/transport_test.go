package telegram_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/channels/telegram"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/testlimit"
)

// realLimit bounds the waits of these tests on real time. Nothing in them
// waits for time to pass: the limit only ends a test that hangs.
const realLimit = 10 * time.Second * testlimit.Scale

// The one address the adapter's own transport may dial.
const pinnedAddress = "tcp api.telegram.org:443"

// hit is one request a host got.
type hit struct {
	Method      string
	Path        string
	Host        string
	ServerName  string
	Proto       string
	ContentType string
	TLSVersion  uint16
}

// host stands in for the Bot API under the adapter's own transport: an
// HTTPS server in memory, which the transport reaches through the dial
// function of the host. No socket is opened and nothing leaves the
// process. Its certificate is for the pinned host and is made when the
// test runs.
type host struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	roots *x509.CertPool

	mu    sync.Mutex
	dials []string
	hits  []hit
}

// memory is the address of a host.
type memory struct{}

func (memory) Network() string { return "memory" }
func (memory) String() string  { return "memory" }

func newHost(c *qt.C, handler http.HandlerFunc) *host {
	cert, roots := certificate(c)
	h := &host{conns: make(chan net.Conn), done: make(chan struct{}), roots: roots}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.mu.Lock()
			h.hits = append(h.hits, hit{
				Method: r.Method, Path: r.URL.Path, Host: r.Host, ServerName: r.TLS.ServerName, Proto: r.Proto,
				ContentType: r.Header.Get("Content-Type"), TLSVersion: r.TLS.Version,
			})
			h.mu.Unlock()
			handler(w, r)
		}),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: realLimit,
		// A test that breaks a handshake or a connection on purpose makes
		// the server report it.
		ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
	}
	served := make(chan error, 1)
	go func() { served <- server.ServeTLS(h, "", "") }()
	c.Cleanup(func() {
		c.Check(server.Close(), qt.IsNil)
		limit := clock.Real{}.NewTimer(realLimit)
		defer limit.Stop()
		select {
		case err := <-served:
			c.Check(err, qt.ErrorIs, http.ErrServerClosed)
		case <-limit.C():
			c.Error("the host did not stop")
		}
	})
	return h
}

// certificate makes a self-signed certificate for the pinned host and the
// pool that trusts it.
func certificate(c *qt.C) (tls.Certificate, *x509.CertPool) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	c.Assert(err, qt.IsNil)
	now := clock.Real{}.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: pinnedHost}, DNSNames: []string{pinnedHost},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	c.Assert(err, qt.IsNil)
	leaf, err := x509.ParseCertificate(der)
	c.Assert(err, qt.IsNil)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}

// Accept implements [net.Listener].
func (h *host) Accept() (net.Conn, error) {
	select {
	case conn := <-h.conns:
		return conn, nil
	case <-h.done:
		return nil, net.ErrClosed
	}
}

// Close implements [net.Listener].
func (h *host) Close() error {
	h.once.Do(func() { close(h.done) })
	return nil
}

// Addr implements [net.Listener].
func (*host) Addr() net.Addr { return memory{} }

// dial is the dial function of a transport that reaches the host. It
// keeps what the transport asked to dial.
func (h *host) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	h.mu.Lock()
	h.dials = append(h.dials, network+" "+addr)
	h.mu.Unlock()
	near, far, closeAll := link()
	select {
	case h.conns <- far:
		return near, nil
	case <-h.done:
		return nil, errors.Join(net.ErrClosed, closeAll())
	case <-ctx.Done():
		return nil, errors.Join(context.Cause(ctx), closeAll())
	}
}

// link returns the two ends of a connection in memory and a function
// that closes it. A write to an end of net.Pipe waits for the far end to
// read it, so two ends that write at once, as the ends of a TLS handshake
// that fails do, would wait for each other. A socket takes a write at
// once; the relays in the middle make these ends do the same.
func link() (near, far net.Conn, closeAll func() error) {
	near, nearRelay := net.Pipe()
	farRelay, far := net.Pipe()
	go relay(farRelay, nearRelay)
	go relay(nearRelay, farRelay)
	return near, far, func() error { return errors.Join(near.Close(), nearRelay.Close(), farRelay.Close(), far.Close()) }
}

// relay moves what src gives to dst until an end closes, and then closes
// both, which ends the relay of the other direction.
func relay(dst, src net.Conn) {
	_, err := io.Copy(dst, src)
	ended(errors.Join(err, dst.Close(), src.Close()))
}

// ended takes the error a relay ends with. It is that of an end that
// closed, which is how every connection of a test ends.
func ended(error) {}

// seenByHost returns the requests the host got and the addresses its
// dial function was asked for.
func (h *host) seenByHost() (hits []hit, dials []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hit(nil), h.hits...), append([]string(nil), h.dials...)
}

// own returns an adapter over the adapter's own transport that reaches
// the host and trusts the roots.
func own(c *qt.C, dial func(ctx context.Context, network, addr string) (net.Conn, error), roots *x509.CertPool) *telegram.Adapter {
	adapter, closeIdle := telegram.NewOwn(dial, roots)
	c.Cleanup(closeIdle)
	return adapter
}

// bounded returns a context that ends a call that hangs.
func bounded(c *qt.C) context.Context {
	ctx, cancel := context.WithTimeout(c.Context(), realLimit)
	c.Cleanup(cancel)
	return ctx
}

// serveFixtures answers each method with its fixture.
func serveFixtures(tb testing.TB) http.HandlerFunc {
	tb.Helper()
	files := map[string]string{
		"getMe": "get_me.json", "sendMessage": "send_message.json", "getUpdates": "get_updates_empty.json",
		"answerCallbackQuery": "answer_callback_query.json",
	}
	bodies := map[string]string{}
	for method, name := range files {
		bodies[method] = fixture(tb, name)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(bodies[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]])); err != nil {
			tb.Errorf("write an answer: %v", err)
		}
	}
}

// TestOwnTransportTakesNothingFromTheEnvironment reads the settings of
// the transport an adapter makes for itself. A test cannot see them from
// the outside without a network.
func TestOwnTransportTakesNothingFromTheEnvironment(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	transport := telegram.OwnTransport()

	c.Assert(transport.Proxy, qt.IsNil, qt.Commentf("no proxy, from the environment or elsewhere"))
	c.Assert(transport.TLSClientConfig.MinVersion >= tls.VersionTLS12, qt.IsTrue)
	c.Assert(transport.TLSClientConfig.InsecureSkipVerify, qt.IsFalse)
	c.Assert(transport.TLSClientConfig.RootCAs, qt.IsNil, qt.Commentf("the roots of the system"))
	c.Assert(transport.TLSClientConfig.ServerName, qt.Equals, "", qt.Commentf("the name of the host that is dialed"))
	c.Assert(transport.Protocols.HTTP1(), qt.IsTrue)
	c.Assert(transport.Protocols.HTTP2(), qt.IsFalse)
	c.Assert(transport.Protocols.UnencryptedHTTP2(), qt.IsFalse)
	c.Assert(transport.DialContext, qt.IsNotNil)
	c.Assert(transport.DisableKeepAlives, qt.IsFalse)

	const longestCall = 60 * time.Second
	c.Assert(transport.TLSHandshakeTimeout > 0 && transport.TLSHandshakeTimeout <= 30*time.Second, qt.IsTrue)
	c.Assert(transport.ResponseHeaderTimeout > longestCall, qt.IsTrue, qt.Commentf("a wait for updates is not cut short"))
	c.Assert(transport.ResponseHeaderTimeout <= 2*longestCall, qt.IsTrue)
	c.Assert(transport.IdleConnTimeout > 0 && transport.IdleConnTimeout <= 90*time.Second, qt.IsTrue)
	c.Assert(transport.MaxIdleConns > 0 && transport.MaxIdleConns <= 100, qt.IsTrue)
	c.Assert(transport.MaxIdleConnsPerHost > 0 && transport.MaxIdleConnsPerHost <= transport.MaxIdleConns, qt.IsTrue)
	c.Assert(transport.MaxConnsPerHost, qt.Equals, 0, qt.Commentf("a wait for updates does not hold a send back"))
	c.Assert(transport.MaxResponseHeaderBytes > 0, qt.IsTrue)
	c.Assert(telegram.OwnTransport() != transport, qt.IsTrue, qt.Commentf("each adapter has a transport of its own"))
}

// TestOwnTransportReachesThePinnedHostOverTLS runs the four operations
// through the adapter's own transport against a host in memory.
func TestOwnTransportReachesThePinnedHostOverTLS(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHost(c, serveFixtures(t))
	adapter := own(c, h.dial, h.roots)

	methods := []string{"getMe", "sendMessage", "getUpdates", "answerCallbackQuery"}
	for i, op := range operations() {
		c.Assert(op.call(bounded(c), adapter, auth()), qt.IsNil, qt.Commentf("%s", op.op))
		hits, dials := h.seenByHost()
		c.Assert(hits, qt.HasLen, i+1)
		got := hits[i]
		c.Assert(got.TLSVersion >= tls.VersionTLS12, qt.IsTrue)
		got.TLSVersion = 0
		c.Assert(got, qt.Equals, hit{
			Method: http.MethodPost, Path: path(auth(), methods[i]), Host: pinnedHost, ServerName: pinnedHost,
			Proto: "HTTP/1.1", ContentType: "application/json",
		})
		for _, dialed := range dials {
			c.Assert(dialed, qt.Equals, pinnedAddress)
		}
	}
	_, dials := h.seenByHost()
	c.Assert(dials, qt.HasLen, 1, qt.Commentf("the calls of one adapter share a connection"))
}

// TestOwnTransportDoesNotFollowARedirect checks on the real transport
// that a redirect ends the call: the host gets one request and nothing
// else is dialed.
func TestOwnTransportDoesNotFollowARedirect(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, op := range operations() {
			c := qt.New(t)
			h := newHost(c, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "https://example.com/elsewhere", status)
			})

			err := op.call(bounded(c), own(c, h.dial, h.roots), auth())
			c.Assert(faultOf(c, err), qt.Equals, channels.FaultError{
				Code: domain.FaultUnavailable, Op: op.op, Status: status, Ambiguous: op.op == opSend,
			})
			hits, dials := h.seenByHost()
			c.Assert(hits, qt.HasLen, 1, qt.Commentf("%s, %d", op.op, status))
			c.Assert(dials, qt.DeepEquals, []string{pinnedAddress}, qt.Commentf("%s, %d", op.op, status))
		}
	}
}

// TestOwnTransportTellsWhetherARequestLeft fails a send before and after
// the transport has a connection. Before, nothing of the request was
// written and the fault says so; after, the message may be out.
func TestOwnTransportTellsWhetherARequestLeft(t *testing.T) {
	t.Parallel()
	hangUp := func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("take the connection: %v", err)
			return
		}
		if err := conn.Close(); err != nil {
			t.Errorf("close the connection: %v", err)
		}
	}
	answer := func(status int, name string) http.HandlerFunc {
		body := fixture(t, name)
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			if _, err := w.Write([]byte(body)); err != nil {
				t.Errorf("write an answer: %v", err)
			}
		}
	}

	// setup makes the adapter and the context of a call, and returns the
	// host when the call reaches one.
	type setup func(c *qt.C) (*telegram.Adapter, context.Context, *host)
	// silentHost takes the request and ends the context of the call
	// without an answer.
	silentHost := func(c *qt.C) (*telegram.Adapter, context.Context, *host) {
		ctx, cancel := context.WithCancel(bounded(c))
		h := newHost(c, func(_ http.ResponseWriter, r *http.Request) {
			cancel()
			<-r.Context().Done()
		})
		return own(c, h.dial, h.roots), ctx, h
	}
	served := func(handler http.HandlerFunc) setup {
		return func(c *qt.C) (*telegram.Adapter, context.Context, *host) {
			h := newHost(c, handler)
			return own(c, h.dial, h.roots), bounded(c), h
		}
	}

	for _, tc := range []struct {
		name      string
		call      setup
		status    int
		ambiguous bool
		hits      int
	}{
		{name: "the dial fails", call: func(c *qt.C) (*telegram.Adapter, context.Context, *host) {
			refuse := func(context.Context, string, string) (net.Conn, error) {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
			}
			return own(c, refuse, nil), bounded(c), nil
		}},
		{name: "the context ends while the transport dials", call: func(c *qt.C) (*telegram.Adapter, context.Context, *host) {
			ctx, cancel := context.WithCancel(bounded(c))
			wait := func(dialing context.Context, _, _ string) (net.Conn, error) {
				cancel()
				<-dialing.Done()
				return nil, context.Cause(dialing)
			}
			return own(c, wait, nil), ctx, nil
		}},
		{name: "the certificate is not trusted", call: func(c *qt.C) (*telegram.Adapter, context.Context, *host) {
			h := newHost(c, serveFixtures(t))
			return own(c, h.dial, x509.NewCertPool()), bounded(c), h
		}},
		{name: "the host hangs up after the request", ambiguous: true, hits: 1, call: served(hangUp)},
		{name: "the context ends while the host is silent", ambiguous: true, hits: 1, call: silentHost},
		{
			name: "the host fails", status: 500, ambiguous: true, hits: 1,
			call: served(answer(http.StatusInternalServerError, "error_500_internal.json")),
		},
		{
			name: "the host refuses", status: 400, hits: 1,
			call: served(answer(http.StatusBadRequest, "error_400_message_too_long.json")),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			adapter, ctx, h := tc.call(c)
			valid := credentials("7000000001", "k")

			_, err := adapter.SendContent(ctx, valid, ada(), note{text: "Reminder: Buy oat milk"}, nil)
			want := channels.FaultError{Code: domain.FaultUnavailable, Op: opSend, Status: tc.status, Ambiguous: tc.ambiguous}
			if tc.status == http.StatusBadRequest {
				want.Code = domain.FaultRejected
			}
			c.Assert(faultOf(c, err), qt.Equals, want)
			for _, text := range said(err) {
				c.Assert(text, qt.Not(qt.Contains), strings.Repeat("k", 8))
				c.Assert(text, qt.Not(qt.Contains), pinnedHost)
			}
			if h != nil {
				hits, dials := h.seenByHost()
				c.Assert(hits, qt.HasLen, tc.hits)
				c.Assert(dials, qt.DeepEquals, []string{pinnedAddress})
			}
		})
	}
}
