package domain

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/go-extras/errx"
)

// PairingStatus says whether a channel knows whom it talks to.
type PairingStatus string

// Pairing statuses.
const (
	// PairingNone is a channel without a peer and without a challenge.
	PairingNone PairingStatus = "unpaired"
	// PairingPending is a channel that waits for its challenge to be
	// answered.
	PairingPending PairingStatus = "pending"
	// PairingDone is a channel bound to one peer.
	PairingDone PairingStatus = "paired"
)

// PairingStatuses returns every pairing status.
func PairingStatuses() []PairingStatus {
	return []PairingStatus{PairingNone, PairingPending, PairingDone}
}

// PairingTTL is how long a pairing challenge can be answered.
const PairingTTL = 10 * time.Minute

// Length and alphabet of a pairing code: 10 of 32 symbols, 50 bits, no
// letter or digit that reads like another. A code fits a Telegram deep
// link, which allows letters, digits, '_' and '-' up to 64 characters.
const (
	pairingCodeLength   = 10
	pairingCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

// PairingCode is the challenge a person passes to a channel's peer to bind
// it, such as the argument of a bot's /start command. The core shows it
// once and keeps only its hash.
type PairingCode struct{ s string }

// NewPairingCode draws a pairing code from random.
func NewPairingCode(random io.Reader) (PairingCode, error) {
	var raw [pairingCodeLength]byte
	if _, err := io.ReadFull(random, raw[:]); err != nil {
		return PairingCode{}, errx.Wrap("generate a pairing code", err)
	}
	for i, b := range raw {
		// 256 is a multiple of the alphabet's 32 symbols, so the
		// remainder is uniform.
		raw[i] = pairingCodeAlphabet[int(b)%len(pairingCodeAlphabet)]
	}
	return PairingCode{s: string(raw[:])}, nil
}

// ParsePairingCode accepts a code as a peer sent it: its letters in
// either case. Anything else is the zero code, which matches no hash.
func ParsePairingCode(s string) PairingCode {
	if len(s) != pairingCodeLength {
		return PairingCode{}
	}
	out := []byte(s)
	for i, b := range out {
		if b >= 'a' && b <= 'z' {
			b -= 'a' - 'A'
		}
		if !containsByte(pairingCodeAlphabet, b) {
			return PairingCode{}
		}
		out[i] = b
	}
	return PairingCode{s: string(out)}
}

func containsByte(s string, b byte) bool {
	for i := range len(s) {
		if s[i] == b {
			return true
		}
	}
	return false
}

// Reveal returns the code, for the one answer that shows it.
func (c PairingCode) Reveal() string { return c.s }

// String never shows the code.
func (PairingCode) String() string { return "[pairing code]" }

// GoString never shows the code.
func (c PairingCode) GoString() string { return c.String() }

// IsZero reports whether c is no code.
func (c PairingCode) IsZero() bool { return c.s == "" }

// Hash returns the hash the store keeps of the code.
func (c PairingCode) Hash() PairingCodeHash { return PairingCodeHash{h: sha256.Sum256([]byte(c.s))} }

// PairingCodeHash is the SHA-256 hash of a pairing code.
type PairingCodeHash struct{ h [sha256.Size]byte }

// ParsePairingCodeHash parses the hex form of a hash.
func ParsePairingCodeHash(s string) (PairingCodeHash, error) {
	var h PairingCodeHash
	// The length is checked first: hex.Decode writes past a destination
	// that is too short.
	if len(s) != hex.EncodedLen(sha256.Size) {
		return PairingCodeHash{}, errors.New("a pairing code hash is 64 hex digits")
	}
	if _, err := hex.Decode(h.h[:], []byte(s)); err != nil {
		return PairingCodeHash{}, errors.New("a pairing code hash is 64 hex digits")
	}
	return h, nil
}

// String returns the hex form of the hash.
func (h PairingCodeHash) String() string { return hex.EncodeToString(h.h[:]) }

// IsZero reports whether h is no hash.
func (h PairingCodeHash) IsZero() bool { return h == PairingCodeHash{} }

// Matches reports whether c is the code with this hash, in constant
// time. The zero code and the zero hash match nothing.
func (h PairingCodeHash) Matches(c PairingCode) bool {
	if h.IsZero() || c.IsZero() {
		return false
	}
	other := c.Hash()
	return subtle.ConstantTimeCompare(h.h[:], other.h[:]) == 1
}

// MaxPeerLength is the longest identifier of a conversation or a sender,
// in bytes.
const MaxPeerLength = 128

// ChannelPeer is whom a channel talks to, as its adapter names them: the
// conversation and the sender in it, such as a Telegram chat ID and user
// ID. Both are checked on every update, so a message from the right
// conversation by another sender, or by the right sender elsewhere, is
// not the peer's.
type ChannelPeer struct {
	Conversation string
	Sender       string
}

// IsZero reports whether p names nobody.
func (p ChannelPeer) IsZero() bool { return p == ChannelPeer{} }

// check refuses a peer without a conversation or a sender, or with one
// that is too long or not printable ASCII.
func (p ChannelPeer) check() error {
	for _, s := range []string{p.Conversation, p.Sender} {
		if s == "" || len(s) > MaxPeerLength || !printableASCII(s) {
			return errors.New("a peer names a conversation and a sender in 1 to " + strconv.Itoa(MaxPeerLength) +
				" printable ASCII characters each")
		}
	}
	return nil
}

func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// ChannelPairing is the pairing of a channel: none, a pending challenge
// or a peer.
type ChannelPairing struct {
	Status PairingStatus
	// CodeHash and ExpiresAt are the challenge of a pending pairing.
	CodeHash  PairingCodeHash
	ExpiresAt time.Time
	// Peer and PairedAt are set once the channel is paired.
	Peer     ChannelPeer
	PairedAt time.Time
	// Generation counts the changes of the pairing, from 0 for a channel
	// that was never paired. A reference a message carries names the
	// generation it was made under, so one made for an earlier peer is
	// refused.
	Generation int64
}

// check reports a pairing no channel can have.
func (p ChannelPairing) check() error {
	if p.Generation < 0 {
		return errors.New("the pairing generation is negative")
	}
	pending := !p.CodeHash.IsZero() || !p.ExpiresAt.IsZero()
	paired := !p.Peer.IsZero() || !p.PairedAt.IsZero()
	switch p.Status {
	case PairingNone:
		if pending || paired {
			return errors.New("an unpaired channel has neither a challenge nor a peer")
		}
	case PairingPending:
		if p.CodeHash.IsZero() || p.ExpiresAt.IsZero() || paired {
			return errors.New("a pending pairing has a challenge with its expiry, and no peer")
		}
	case PairingDone:
		if pending || p.PairedAt.IsZero() {
			return errors.New("a paired channel has a peer with its pairing time, and no challenge")
		}
		return p.Peer.check()
	default:
		return errors.New("unknown pairing status " + strconv.Quote(string(p.Status)))
	}
	return nil
}

// Begin returns the pairing with a new challenge that can be answered
// until [PairingTTL] after now. It replaces a pending challenge and a
// peer alike: pairing again unbinds the peer first.
func (p ChannelPairing) Begin(code PairingCode, now time.Time) ChannelPairing {
	return ChannelPairing{
		Status: PairingPending, CodeHash: code.Hash(), ExpiresAt: Instant(now).Add(PairingTTL), Generation: p.Generation + 1,
	}
}

// Clear returns the pairing without a challenge and without a peer, and
// whether that changed it.
func (p ChannelPairing) Clear() (ChannelPairing, bool) {
	if p.Status == PairingNone {
		return p, false
	}
	return ChannelPairing{Status: PairingNone, Generation: p.Generation + 1}, true
}

// Answer binds the peer when code answers the pending challenge before it
// expired, and reports whether it did. A wrong or late answer leaves the
// pairing as it is: the challenge stays open until it expires, so nobody
// who guesses can close it for its owner.
func (p ChannelPairing) Answer(code PairingCode, peer ChannelPeer, now time.Time) (ChannelPairing, bool) {
	if p.Status != PairingPending || !now.Before(p.ExpiresAt) || !p.CodeHash.Matches(code) || peer.check() != nil {
		return p, false
	}
	return ChannelPairing{Status: PairingDone, Peer: peer, PairedAt: Instant(now), Generation: p.Generation + 1}, true
}

// Expire returns the pairing without its challenge when that expired by
// now, and whether it did.
func (p ChannelPairing) Expire(now time.Time) (ChannelPairing, bool) {
	if p.Status != PairingPending || now.Before(p.ExpiresAt) {
		return p, false
	}
	return p.Clear()
}

// Is reports whether the channel is paired with exactly this peer.
func (p ChannelPairing) Is(peer ChannelPeer) bool {
	return p.Status == PairingDone && !peer.IsZero() && p.Peer == peer
}

// ChannelFault is the machine code of why a channel's adapter call failed,
// as a person sees it in the channel's health.
type ChannelFault string

// Channel faults.
const (
	// FaultUnauthorized: the provider refused the token; it was revoked
	// or replaced.
	FaultUnauthorized ChannelFault = "unauthorized"
	// FaultBlocked: the peer blocked the bot or left the conversation.
	FaultBlocked ChannelFault = "blocked"
	// FaultRateLimited: the provider asked to slow down.
	FaultRateLimited ChannelFault = "rate_limited"
	// FaultConflict: another consumer takes the channel's updates.
	FaultConflict ChannelFault = "conflict"
	// FaultRejected: the provider refused the request itself.
	FaultRejected ChannelFault = "rejected"
	// FaultUnavailable: the provider failed or could not be reached.
	FaultUnavailable ChannelFault = "unavailable"
	// FaultSecretMissing: the secret store holds no secret of the
	// channel.
	FaultSecretMissing ChannelFault = "secret_missing"
	// FaultSecretUnavailable: the secret store could not be read, as
	// while the keychain is locked.
	FaultSecretUnavailable ChannelFault = "secret_unavailable"
)

// ChannelFaults returns every fault.
func ChannelFaults() []ChannelFault {
	return []ChannelFault{
		FaultUnauthorized, FaultBlocked, FaultRateLimited, FaultConflict, FaultRejected, FaultUnavailable,
		FaultSecretMissing, FaultSecretUnavailable,
	}
}

// Retryable reports whether the same call can succeed later without a
// change by the owner: not after a refused token, a block or a refused
// request, and not while the secret is missing.
func (f ChannelFault) Retryable() bool {
	switch f {
	case FaultRateLimited, FaultConflict, FaultUnavailable, FaultSecretUnavailable:
		return true
	case FaultUnauthorized, FaultBlocked, FaultRejected, FaultSecretMissing:
		return false
	}
	return false
}

// ChannelHealth is what the last calls of one direction of a channel
// did.
type ChannelHealth struct {
	LastOKAt    time.Time
	LastFaultAt time.Time
	// Fault is the fault of the last failed call since the last success,
	// or "" when the last call succeeded or none was made.
	Fault ChannelFault
	// Failures counts the failed calls since the last success.
	Failures int
	// RetryAt is the earliest time of the next call after a fault, from
	// the provider's hint or the backoff; zero when the next call may
	// run at once.
	RetryAt time.Time
}

// OK returns the health after a call that succeeded at now.
func (ChannelHealth) OK(now time.Time) ChannelHealth { return ChannelHealth{LastOKAt: Instant(now)} }

// Failed returns the health after a call that failed at now with the
// fault, and may be repeated at retryAt.
func (h ChannelHealth) Failed(fault ChannelFault, now, retryAt time.Time) ChannelHealth {
	h.LastFaultAt, h.Fault, h.Failures, h.RetryAt = Instant(now), fault, h.Failures+1, optionalInstant(retryAt)
	return h
}

// check reports a health no channel can have.
func (h ChannelHealth) check() error {
	if h.Fault != "" && !slices.Contains(ChannelFaults(), h.Fault) {
		return errors.New("unknown channel fault " + strconv.Quote(string(h.Fault)))
	}
	if h.Failures < 0 || (h.Failures == 0) != (h.Fault == "") || (h.Fault != "") && h.LastFaultAt.IsZero() {
		return errors.New("a channel has a fault exactly while it counts failures since its last success")
	}
	return nil
}

// UpdateRefusal is the machine code of why an update a channel received
// was refused. A refused update changes nothing and is counted.
type UpdateRefusal string

// Update refusals.
const (
	// RefusalUnpaired: the channel has no peer, and the update does not
	// answer its challenge.
	RefusalUnpaired UpdateRefusal = "unpaired"
	// RefusalSpoofed: the update is not from the channel's peer: another
	// conversation or another sender.
	RefusalSpoofed UpdateRefusal = "spoofed"
	// RefusalStale: the update is older than the pairing or than the
	// channel accepts, or its reference expired or names another pairing.
	RefusalStale UpdateRefusal = "stale"
	// RefusalDuplicate: the channel took the update before.
	RefusalDuplicate UpdateRefusal = "duplicate"
	// RefusalDirection: the channel does not take updates of this kind
	// in its direction.
	RefusalDirection UpdateRefusal = "direction"
	// RefusalForged: the reference of an action does not verify.
	RefusalForged UpdateRefusal = "forged"
	// RefusalMalformed: the update has nothing a channel can use.
	RefusalMalformed UpdateRefusal = "malformed"
	// RefusalPaused: the channel is paused.
	RefusalPaused UpdateRefusal = "paused"
)

// UpdateRefusals returns every refusal.
func UpdateRefusals() []UpdateRefusal {
	return []UpdateRefusal{
		RefusalUnpaired, RefusalSpoofed, RefusalStale, RefusalDuplicate, RefusalDirection, RefusalForged, RefusalMalformed,
		RefusalPaused,
	}
}

// Limits of the consumer lease of a channel.
const (
	// MaxLeaseOwner is the longest name of a lease owner, in bytes.
	MaxLeaseOwner = 200
)

// ChannelLease names the one consumer that takes a channel's updates, and
// until when. The authority that owns the store decides its expiry by its
// own clock.
type ChannelLease struct {
	Owner string
	Until time.Time
}

// HeldBy reports whether owner holds the lease at now.
func (l ChannelLease) HeldBy(owner string, now time.Time) bool {
	return l.Owner != "" && l.Owner == owner && now.Before(l.Until)
}

// Free reports whether nobody holds the lease at now.
func (l ChannelLease) Free(now time.Time) bool { return l.Owner == "" || !now.Before(l.Until) }

func (l ChannelLease) check() error {
	if (l.Owner == "") != l.Until.IsZero() || len(l.Owner) > MaxLeaseOwner || !utf8.ValidString(l.Owner) {
		return errors.New("a lease has an owner of at most " + strconv.Itoa(MaxLeaseOwner) + " bytes exactly when it has an end")
	}
	return nil
}

// ChannelState is what a channel learns while it runs: its pairing, the
// update it took last, who consumes its updates and how its calls went.
// It has no revision: a delivery receipt or a new offset never conflicts
// with an edit of the channel's settings.
type ChannelState struct {
	Pairing ChannelPairing
	// Offset is the provider's ID of the last update the channel took, or
	// 0 before the first. An update at or below it is a duplicate.
	Offset int64
	Lease  ChannelLease
	// Receive and Send are the health of taking updates and of sending.
	Receive ChannelHealth
	Send    ChannelHealth
}

// NewChannelState is the state of a new channel: unpaired, with nothing
// taken and no call made.
func NewChannelState() ChannelState {
	return ChannelState{Pairing: ChannelPairing{Status: PairingNone}}
}

// Check reports a state no channel can have, classified
// [ErrCorruptRecord]: a store reads its states through it.
func (s ChannelState) Check() error {
	var err error
	switch {
	case s.Offset < 0:
		err = errors.New("the update offset is negative")
	default:
		err = errors.Join(s.Pairing.check(), s.Lease.check(), s.Receive.check(), s.Send.check())
	}
	if err != nil {
		return errx.ClassifyNew("channel state: "+err.Error(), ErrCorruptRecord)
	}
	return nil
}

// Takes reports whether a consumer should take the channel's updates: it
// is not paused, and either its direction is inbound or a challenge waits
// for its answer, which arrives as an update whatever the direction.
func (c Channel) Takes(s ChannelState, now time.Time) bool {
	if c.r.Paused {
		return false
	}
	pending := s.Pairing.Status == PairingPending && now.Before(s.Pairing.ExpiresAt)
	return pending || c.r.Direction.Inbound() && s.Pairing.Status == PairingDone
}

// DeliveryState is the state of a delivery attempt record
// (docs/data-model.md §7). The list is the one native and channel
// delivery share.
type DeliveryState string

// Delivery states.
const (
	// DeliveryScheduled waits for its time: the grace, the end of quiet
	// hours or the pause before a retry.
	DeliveryScheduled DeliveryState = "scheduled"
	// DeliveryQueued is handed to a system queue that sends it later.
	DeliveryQueued DeliveryState = "queued"
	// DeliveryAttempted is in flight: the provider is being called.
	DeliveryAttempted DeliveryState = "attempted"
	// DeliveryAccepted was accepted by the provider, which is no
	// evidence that a person saw it.
	DeliveryAccepted DeliveryState = "provider_accepted"
	// DeliveryFailed was not sent and will not be.
	DeliveryFailed DeliveryState = "failed"
	// DeliveryUnknown may have been accepted: the answer was lost.
	DeliveryUnknown DeliveryState = "unknown"
	// DeliveryCanceled was not sent because it no longer applied when it
	// was decided: the occurrence was closed or moved, or the channel
	// does not carry it.
	DeliveryCanceled DeliveryState = "canceled"
)

// DeliveryStates returns every delivery state.
func DeliveryStates() []DeliveryState {
	return []DeliveryState{
		DeliveryScheduled, DeliveryQueued, DeliveryAttempted, DeliveryAccepted, DeliveryFailed, DeliveryUnknown, DeliveryCanceled,
	}
}

// Valid reports whether s is one of the defined states.
func (s DeliveryState) Valid() bool { return slices.Contains(DeliveryStates(), s) }

// UpdateKind says what an update a channel received is.
type UpdateKind string

// Update kinds.
const (
	// UpdateMessage is text a person sent, which becomes a task.
	UpdateMessage UpdateKind = "message"
	// UpdatePairing is an answer to a pairing challenge, such as a bot's
	// /start command with the code.
	UpdatePairing UpdateKind = "pairing"
	// UpdateAction is a pressed action of a message the channel sent.
	UpdateAction UpdateKind = "action"
	// UpdateOther is anything a channel has no use for, such as an edit,
	// a sticker or a command it does not know.
	UpdateOther UpdateKind = "other"
)

// UpdateKinds returns every update kind.
func UpdateKinds() []UpdateKind {
	return []UpdateKind{UpdateMessage, UpdatePairing, UpdateAction, UpdateOther}
}

// MaxUpdateText is the most code points of text an update carries. An
// adapter cuts longer text before it hands the update on.
const MaxUpdateText = 4096

// ChannelUpdate is one update a channel's adapter received from its
// provider, in the adapter-neutral form the command layer judges. Every
// member comes from outside and proves nothing by itself: the command
// layer checks the peer against the pairing, the ID against the offset and
// an action's reference against the channel's key.
type ChannelUpdate struct {
	// ID is the provider's sequence number of the update, which grows
	// within a channel. An update at or below the channel's offset is a
	// duplicate.
	ID   int64
	Kind UpdateKind
	// Peer is the conversation the update came from and its sender.
	Peer ChannelPeer
	// Private reports that the conversation holds only the sender and
	// the channel, such as a private chat with a bot. A channel pairs
	// with, and takes updates from, no other kind of conversation.
	Private bool
	// SentAt is when the provider says a message was sent; zero when it
	// does not say, as for an action.
	SentAt time.Time
	// Text is the text of an [UpdateMessage].
	Text string
	// Code is the code of an [UpdatePairing], as the peer sent it.
	Code string
	// Reference is the sealed reference of an [UpdateAction], and
	// ActionID the provider's handle for answering it. An [UpdateOther]
	// that came from a pressed button the channel has no use for carries
	// the handle too, so the peer's client can be told to stop waiting.
	Reference string
	ActionID  string
}
