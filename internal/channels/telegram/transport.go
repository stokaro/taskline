package telegram

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// Times and sizes of the adapter's own transport.
const (
	dialTimeout      = 10 * time.Second
	keepAlive        = 30 * time.Second
	handshakeTimeout = 10 * time.Second
	// The bound of the wait for the head of an answer. It is longer than
	// any call lasts, a wait for updates included, so the deadline of the
	// call ends a slow exchange first.
	headerTimeout = maxWait + 2*receiveGrace
	// A connection that carried nothing for this long is closed, before
	// the far end closes it: a request written to a connection the far
	// end already closed fails after it left.
	idleTimeout = 30 * time.Second
	// The most connections kept for the next call. The connections in
	// use have no bound: a wait for updates holds one for as long as it
	// lasts, and a bound would queue a send behind it.
	maxIdleConns = 8
	// The bound of the head of an answer, in bytes.
	maxHeaderBytes = 64 << 10
)

// newTransport returns the transport of an adapter that was given none.
// It takes nothing from the environment: no proxy and no extra roots. It
// speaks HTTP/1.1 over TLS 1.2 or later, so every exchange has a
// connection of its own while it lasts.
func newTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: keepAlive}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    handshakeTimeout,
		ResponseHeaderTimeout:  headerTimeout,
		IdleConnTimeout:        idleTimeout,
		MaxIdleConns:           maxIdleConns,
		MaxIdleConnsPerHost:    maxIdleConns,
		MaxResponseHeaderBytes: maxHeaderBytes,
		Protocols:              protocols,
	}
}
