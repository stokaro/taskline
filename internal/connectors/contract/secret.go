package contract

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// SecretStore is what a connector needs of the core's secret store: the
// source credential of a connection, such as a token, under a reference.
// The core's wiring adapts its store to it, so no connector imports the
// secret store's package and none reads another connector's or an
// inference credential's secret through a type it shares with them.
//
// A reference is 1 to 128 bytes of ASCII letters, digits, '/', '.', '_'
// and '-' ([SecretRef] builds one). A value is at most 16 KiB. Delete of
// a reference without a value is not an error.
type SecretStore interface {
	// Put stores the value under the reference, in place of any it held.
	Put(ctx context.Context, ref string, value []byte) error
	// Get returns the value, or an error classified [ErrSecretNotFound]
	// when the reference holds none and [ErrSecretUnavailable] when the
	// store cannot be read now, as a locked keychain.
	Get(ctx context.Context, ref string) ([]byte, error)
	// Delete removes the value.
	Delete(ctx context.Context, ref string) error
}

// The classes of a [SecretStore]'s errors.
var (
	// ErrSecretNotFound is a reference that holds no value.
	ErrSecretNotFound = errx.NewSentinel("secret not found")
	// ErrSecretUnavailable is a store that cannot be read now.
	ErrSecretUnavailable = errx.NewSentinel("secret store unavailable")
)

// secretRefPrefix starts the reference of every connector secret.
const secretRefPrefix = "connector/"

// SecretRef returns the reference of a secret of the source connection:
// connector/<connection ID>, or connector/<connection ID>/<part> for a
// connection that keeps more than one, such as a refresh token next to a
// client secret. A part is 1 to 32 lowercase ASCII letters, digits and
// underscores.
func SecretRef(id domain.SourceConnectionID, part string) (string, error) {
	if id.IsZero() {
		return "", errors.New("a connector secret needs its source connection")
	}
	ref := secretRefPrefix + id.String()
	if part == "" {
		return ref, nil
	}
	if !validName(part) || len(part) > maxSecretPart {
		return "", errors.New("the part of a connector secret is 1 to 32 lowercase ASCII letters, digits and underscores")
	}
	return ref + "/" + part, nil
}

const maxSecretPart = 32

// Secret is a secret value that does not print: every formatting verb,
// the structured log and a JSON encoding show a placeholder, so a secret
// that reaches an error message or a log line by mistake stays out of
// it. Only [Secret.Reveal] returns the value.
//
// The value sits behind a pointer. A Secret held in an unexported field
// of another struct is printed by fmt and slog through reflection,
// without its methods; they then show the pointer's address, never the
// value.
type Secret struct{ p *secretBytes }

type secretBytes struct{ value []byte }

// redacted is what a [Secret] shows in place of its value.
const redacted = "[secret]"

// NewSecret wraps a secret value. It keeps the slice; the caller hands it
// over.
func NewSecret(value []byte) Secret {
	if len(value) == 0 {
		return Secret{}
	}
	return Secret{p: &secretBytes{value: value}}
}

// Reveal returns the secret value. The caller sends it to the source and
// nowhere else.
func (s Secret) Reveal() []byte {
	if s.p == nil {
		return nil
	}
	return s.p.value
}

// IsZero reports whether the secret holds no value.
func (s Secret) IsZero() bool { return s.p == nil || len(s.p.value) == 0 }

// String returns the placeholder.
func (Secret) String() string { return redacted }

// Format writes the placeholder for every verb, the Go-syntax one
// included, which would otherwise print the bytes.
func (Secret) Format(f fmt.State, _ rune) {
	// A formatter has nowhere to report a failed write; the writer of
	// the surrounding call does.
	if _, err := io.WriteString(f, redacted); err != nil {
		return
	}
}

// LogValue returns the placeholder for a structured log.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText returns the placeholder for JSON and every other text
// encoding.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LoadSecret reads a connector secret and classifies a failure for the
// collector, the same way for every adapter: a reference without a value
// is a credential the person must provide ([ClassNeedsUserAction]), and
// a store that cannot be read now, or fails in any other way, is
// [ClassUnavailable], which the collector retries. The error never holds
// the value.
func LoadSecret(ctx context.Context, store SecretStore, ref string) (Secret, error) {
	value, err := store.Get(ctx, ref)
	if err == nil && len(value) == 0 {
		err = errx.Classify(errors.New("the secret "+ref+" is empty"), ErrSecretNotFound)
	}
	if err == nil {
		return NewSecret(value), nil
	}
	if errors.Is(err, context.Canceled) {
		return Secret{}, err
	}
	if errors.Is(err, ErrSecretNotFound) {
		return Secret{}, Fail(ClassNeedsUserAction, errx.Wrap("the source credential is missing", err))
	}
	return Secret{}, Fail(ClassUnavailable, errx.Wrap("read the source credential", err))
}
