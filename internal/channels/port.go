// Package channels holds the ports a notification channel needs outside
// the store (docs/notifications.md): an adapter to its provider and the
// secret store. The adapters, such as internal/channels/telegram,
// implement the first; the core wires the second; and
// internal/channels/runner moves messages between the command layer and
// the adapters.
//
// The command layer decides everything about a channel: what is sent,
// which update is accepted and what it does. An adapter only carries: it
// takes the credentials of a channel and a message
// internal/channelrouting built as the arguments of a call, and returns
// the updates its provider had. It depends on this package and never on
// the command layer, the store or the runner (internal/archtest).
package channels

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/channelrouting"
	"github.com/stokaro/taskline/internal/domain"
)

// SecretStore keeps the secrets of channels by reference. The core wires
// the macOS Keychain behind it; tests use an in-memory one. A reference is
// 1 to 128 bytes of letters, digits, '/', '.', '_' and '-', and a value
// at most 16 KiB.
type SecretStore interface {
	// Put stores value under ref, replacing what was there.
	Put(ctx context.Context, ref string, value []byte) error
	// Get returns the value under ref, or an error classified
	// [ErrSecretNotFound] when there is none.
	Get(ctx context.Context, ref string) ([]byte, error)
	// Delete removes the value under ref. Removing what is not there is
	// not an error.
	Delete(ctx context.Context, ref string) error
}

// Secret store failures. Any other error of a [SecretStore] is treated as
// [ErrSecretUnavailable].
var (
	// ErrSecretNotFound reports a reference that holds no secret.
	ErrSecretNotFound = errx.NewSentinel("secret not found")
	// ErrSecretUnavailable reports a secret store that cannot be read or
	// written now, as while the keychain is locked. The call can be
	// repeated later.
	ErrSecretUnavailable = errx.NewSentinel("secret store unavailable")
)

// Limits of a secret store, which every implementation shares.
const (
	MaxSecretRef   = 128
	MaxSecretValue = 16 << 10
)

// TokenRef is the reference of the provider token of a channel.
func TokenRef(kind domain.ChannelKind, id domain.ChannelID) string {
	return "channel/" + string(kind) + "/" + id.String() + "/token"
}

// KeyRef is the reference of the key that seals the action references of
// a channel's messages ([channelrouting.Seal]).
func KeyRef(kind domain.ChannelKind, id domain.ChannelID) string {
	return "channel/" + string(kind) + "/" + id.String() + "/key"
}

// Credentials are the secrets an adapter call needs. They exist only for
// the duration of the call.
type Credentials struct {
	// Token authenticates the channel to its provider.
	Token []byte
}

// String never shows the credentials.
func (Credentials) String() string { return "[channel credentials]" }

// GoString never shows the credentials.
func (c Credentials) GoString() string { return c.String() }

// Identity is who a provider says a channel's credentials belong to, such
// as a bot's ID, display name and user name.
type Identity struct {
	ID     string
	Name   string
	Handle string
}

// Outgoing is one message for an adapter to send: a message
// internal/channelrouting built, and the sealed reference of each of its
// actions, in the order of [channelrouting.Message.Actions].
type Outgoing struct {
	// Channel is the channel whose credentials and peer the call uses.
	Channel    domain.ChannelID
	Message    channelrouting.Message
	References []string
}

// Check refuses what no adapter may send: a zero message, a message made
// for another channel than the one the call is for, and references that
// do not match the message's actions one to one. Every adapter calls it
// before it sends, so a message cannot leave through a channel it was not
// decided for.
func (o Outgoing) Check() error {
	switch {
	case o.Message.IsZero():
		return errors.New("the message is empty")
	case o.Channel.IsZero() || o.Message.Channel() != o.Channel:
		return errors.New("the message was made for another channel")
	case len(o.References) != len(o.Message.Actions()):
		return errors.New("the message has " + strconv.Itoa(len(o.Message.Actions())) + " actions and " +
			strconv.Itoa(len(o.References)) + " references")
	}
	for _, ref := range o.References {
		if len(ref) != channelrouting.ReferenceLength {
			return errors.New("a reference is not a sealed reference")
		}
	}
	return nil
}

// Receipt is what a provider returned for an accepted message. Acceptance
// is not evidence that a person saw it.
type Receipt struct {
	// MessageID is the provider's ID of the message.
	MessageID string
}

// Adapter carries the messages of the channels of one kind to and from
// their provider. One adapter serves every channel of its kind: each call
// names the credentials of the channel it is for, and the adapter keeps
// none. An adapter never logs, stores or returns a credential, and no
// error it returns contains one, also not inside a wrapped transport
// error. Every failure is a [*FaultError].
type Adapter interface {
	// Kind is the kind of channel the adapter serves.
	Kind() domain.ChannelKind
	// Identify asks the provider whom the credentials belong to. It is
	// the test of a token.
	Identify(ctx context.Context, auth Credentials) (Identity, error)
	// Send sends one message to the peer. A failure after which the
	// provider may have accepted the message has [FaultError.Ambiguous] set.
	Send(ctx context.Context, auth Credentials, to domain.ChannelPeer, out Outgoing) (Receipt, error)
	// Receive returns the updates with an ID after the offset, in ID
	// order, waiting up to wait for the first. It returns none when the
	// wait passes. Asking again with the ID of the last update taken
	// confirms the ones before it to the provider.
	Receive(ctx context.Context, auth Credentials, after int64, wait time.Duration) ([]domain.ChannelUpdate, error)
	// Answer tells the provider that the action with the ID was handled,
	// so the peer's client stops waiting. The text, when not empty, is
	// shown to the peer as a brief notice.
	Answer(ctx context.Context, auth Credentials, actionID, text string) error
}

// FaultError is the failure of an adapter call, classified for a channel's
// health. Its message holds the code, the operation and a provider status
// and never a credential, a URL or text of a task.
type FaultError struct {
	// Code classifies the failure.
	Code domain.ChannelFault
	// Op names the adapter operation that failed, such as "send".
	Op string
	// Status is the provider's status code, or 0 when the call did not
	// get one.
	Status int
	// RetryAfter is how long the provider asked to wait, or 0.
	RetryAfter time.Duration
	// Ambiguous reports that the provider may have done what was asked:
	// the request was sent and its answer was lost.
	Ambiguous bool
}

// Error describes the fault without any secret.
func (f *FaultError) Error() string {
	msg := "channel " + f.Op + ": " + string(f.Code)
	if f.Status != 0 {
		msg += " (status " + strconv.Itoa(f.Status) + ")"
	}
	if f.Ambiguous {
		msg += ", outcome unknown"
	}
	return msg
}
