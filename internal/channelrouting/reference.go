package channelrouting

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"time"
	"uuid"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// A reference is how an action travels through a provider and back: an
// opaque, bounded, authenticated token that names what the action acts
// on, never the task's text or a secret (docs/notifications.md). Its
// bytes are
//
//	version (1) | action (1) | occurrence or task ID (16) |
//	generation or revision (4) | pairing generation (4) |
//	expiry in minutes since the epoch (4) | tag (16)
//
// with every number big-endian, written as unpadded URL-safe base64: 62
// characters, within the 64 bytes a Telegram callback button carries. The
// tag is the first 16 bytes of the HMAC-SHA-256, under the channel's own
// key, of a fixed label, the channel ID and the bytes before the tag. A
// reference therefore verifies only for the channel it was made for, and
// removing the channel's key ends every reference it made.
const (
	referenceVersion = 1
	referenceBody    = 1 + 1 + 16 + 4 + 4 + 4
	referenceTag     = 16
	// ReferenceLength is the length of a sealed reference in bytes.
	ReferenceLength = (referenceBody+referenceTag)*4/3 + 1
	// MinReferenceKey is the shortest key that seals references, in
	// bytes.
	MinReferenceKey = 32
	referenceLabel  = "taskline-channel-reference-v1\x00"
)

// Reference failures. Neither says more to the sender than that the
// action cannot be used.
var (
	// ErrForgedReference reports a reference that does not verify: it
	// was not made with the channel's key, for the channel, or it was
	// changed or cut.
	ErrForgedReference = errx.NewSentinel("forged reference")
	// ErrExpiredReference reports a reference that verifies but whose
	// action expired.
	ErrExpiredReference = errx.NewSentinel("expired reference")
	// ErrStaleReference reports a reference that verifies but was made
	// under another pairing of the channel than the current one: it is
	// not the current peer's.
	ErrStaleReference = errx.NewSentinel("stale reference")
)

// Reference is a verified reference: the action and what it acts on, as
// the message that offered it said, and the pairing generation the
// message was made under.
type Reference struct {
	Action Action
	// Pairing is the channel's pairing generation when the message was
	// made. A reference from an earlier pairing is not the current
	// peer's.
	Pairing int64
}

// Seal returns the reference of an action of a message for the channel,
// made under the pairing generation, sealed with the channel's key. It
// fails for a key shorter than [MinReferenceKey], an action it does not
// know or a number a reference has no room for; none of them happens for
// an action a decision made.
func Seal(key []byte, channel domain.ChannelID, pairing int64, a Action) (string, error) {
	code := actionCode(a.Kind)
	subject, number := a.Occurrence.UUID(), a.Generation
	if !a.Kind.Alert() {
		subject, number = a.Task.UUID(), int64(a.Revision)
	}
	minutes := a.Expires.Unix() / 60
	switch {
	case len(key) < MinReferenceKey:
		return "", errors.New("the reference key is shorter than 32 bytes")
	case code == 0 || subject == uuid.Nil():
		return "", errors.New("the action names nothing a reference can carry")
	case number < 1 || number > math.MaxUint32 || pairing < 0 || pairing > math.MaxUint32 || minutes < 0 || minutes > math.MaxUint32:
		return "", errors.New("a number of the action does not fit a reference")
	}
	raw := make([]byte, 0, referenceBody+referenceTag)
	raw = append(raw, referenceVersion, code)
	raw = append(raw, subject[:]...)
	raw = binary.BigEndian.AppendUint32(raw, uint32(number))
	raw = binary.BigEndian.AppendUint32(raw, uint32(pairing))
	raw = binary.BigEndian.AppendUint32(raw, uint32(minutes))
	raw = append(raw, referenceMAC(key, channel, raw)...)
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// actionCode returns the code of an action in a reference: its place in
// [ActionKinds], from 1, or 0 for an action that has none.
func actionCode(kind ActionKind) byte {
	var code byte
	for _, k := range ActionKinds() {
		code++
		if k == kind {
			return code
		}
	}
	return 0
}

// referenceMAC returns the tag of the body of a reference of the channel.
func referenceMAC(key []byte, channel domain.ChannelID, body []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(referenceLabel))
	id := channel.UUID()
	mac.Write(id[:])
	mac.Write(body)
	return mac.Sum(nil)[:referenceTag]
}

// Open verifies a reference that came back to the channel, whose current
// pairing generation is pairing, and returns what it names. A reference
// that does not verify under the channel's key is [ErrForgedReference],
// whatever is wrong with it; one that verifies but was made under another
// pairing is [ErrStaleReference]; and one that verifies after its expiry
// is [ErrExpiredReference]. The tag is checked first and in constant
// time, so nothing of a forged reference is interpreted. A reference has
// one spelling: exactly [ReferenceLength] characters of the URL-safe
// alphabet with no unused bits set, so no variant of a sealed reference
// verifies. The label of the returned action is empty: a reference does
// not carry it.
func Open(key []byte, channel domain.ChannelID, pairing int64, sealed string, now time.Time) (Reference, error) {
	forged := errx.Classify(errors.New("the reference does not verify"), ErrForgedReference)
	// The decoder skips line breaks, and without Strict it accepts set
	// padding bits: both would give one reference several spellings.
	if len(sealed) != ReferenceLength || strings.ContainsAny(sealed, "\r\n") {
		return Reference{}, forged
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(sealed)
	if err != nil || len(raw) != referenceBody+referenceTag || len(key) < MinReferenceKey {
		return Reference{}, forged
	}
	body, tag := raw[:referenceBody], raw[referenceBody:]
	if !hmac.Equal(tag, referenceMAC(key, channel, body)) {
		return Reference{}, forged
	}
	kinds := ActionKinds()
	code := int(body[1])
	if body[0] != referenceVersion || code < 1 || code > len(kinds) {
		return Reference{}, forged
	}
	var subject uuid.UUID
	copy(subject[:], body[2:18])
	a := Action{Kind: kinds[code-1], Expires: time.Unix(int64(binary.BigEndian.Uint32(body[26:30]))*60, 0).UTC()}
	number := int64(binary.BigEndian.Uint32(body[18:22]))
	if a.Kind.Alert() {
		a.Generation = number
		a.Occurrence, err = domain.OccurrenceIDFrom(subject)
	} else {
		a.Revision = domain.Revision(number)
		a.Task, err = domain.TaskIDFrom(subject)
	}
	if err != nil {
		return Reference{}, forged
	}
	made := int64(binary.BigEndian.Uint32(body[22:26]))
	if made != pairing {
		return Reference{}, errx.Classify(errors.New("the reference was made under another pairing"), ErrStaleReference)
	}
	if !now.Before(a.Expires) {
		return Reference{}, errx.Classify(errors.New("the action of the reference expired"), ErrExpiredReference)
	}
	return Reference{Action: a, Pairing: made}, nil
}
