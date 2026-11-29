package telegram

import (
	"context"
	"crypto/x509"
	"net"
	"net/http"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/domain"
)

// This file is in the package because the black-box tests need two things
// no exported name gives them.
//
// A message: only internal/channelrouting builds a channelrouting.Message,
// and its decisions are the command layer's alone to call
// (internal/archtest, channel-messages-from-one-read), so a test of this
// package can hand Send the zero message and no other. SendContent takes
// what Send reads of a message, through the path of Send.
//
// The adapter's own transport without the network: NewOwn swaps where it
// dials and which roots it trusts, and leaves the rest as the product has
// it.

// Content is what Send reads of a message.
type Content = content

// SendContent is Send for a message a test made.
func (a *Adapter) SendContent(
	ctx context.Context, auth channels.Credentials, to domain.ChannelPeer, msg Content, references []string,
) (channels.Receipt, error) {
	return a.deliver(ctx, auth, to, msg, references)
}

// NewOwn returns an adapter over the adapter's own transport, which dials
// through dial and trusts roots, and the function that closes its idle
// connections.
func NewOwn(dial func(ctx context.Context, network, addr string) (net.Conn, error), roots *x509.CertPool) (*Adapter, func()) {
	transport := newTransport()
	transport.DialContext = dial
	transport.TLSClientConfig.RootCAs = roots
	return &Adapter{transport: transport, traced: true}, transport.CloseIdleConnections
}

// OwnTransport returns the transport of an adapter that was given none.
func OwnTransport() *http.Transport { return newTransport() }

// UsesOwnTransport reports whether the adapter runs on a transport of its
// own.
func (a *Adapter) UsesOwnTransport() bool {
	_, own := a.transport.(*http.Transport)
	return own && a.traced
}
