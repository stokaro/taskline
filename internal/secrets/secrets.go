// Package secrets keeps secret values, such as inference keys, outside the
// database (docs/security-and-policy.md §4). A database row holds only a
// [Ref]; the value lives in a [Store]: on macOS the Keychain
// ([OpenKeychain]), in tests [Memory].
//
// A [Value] never prints, logs or encodes its bytes, so a value that
// reaches a log line, an error or a JSON document shows as "[redacted]".
// Only the core's wiring imports this package (the
// secrets-imported-by-wiring-only archtest rule).
package secrets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// Errors a [Store] returns.
var (
	// ErrNotFound reports that no value is stored under the reference.
	ErrNotFound = errors.New("secrets: no value under the reference")
	// ErrUnavailable reports that the store cannot be read or written now,
	// for example because the keychain is locked.
	ErrUnavailable = errors.New("secrets: the store is unavailable")
	// ErrInvalidRef reports a reference that [Ref.Valid] refuses.
	ErrInvalidRef = errors.New("secrets: invalid reference")
	// ErrNotEncodable reports an attempt to encode a [Value].
	ErrNotEncodable = errors.New("secrets: a secret value is not encodable")
)

// MaxRefLength is the longest reference, in bytes.
const MaxRefLength = 128

// MaxValueLength is the largest value a store keeps, in bytes.
const MaxValueLength = 16 << 10

// Ref names a stored value. It is opaque to the store's users and safe to
// keep in a database row or a log: it says where a value is, not what it
// is.
type Ref string

// Valid reports whether r is 1 to [MaxRefLength] bytes of ASCII letters,
// digits and the characters "/", ".", "_" and "-".
func (r Ref) Valid() bool {
	if r == "" || len(r) > MaxRefLength {
		return false
	}
	for i := range len(r) {
		switch c := r[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '/' || c == '.' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

func checkRef(r Ref) error {
	if !r.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidRef, string(r))
	}
	return nil
}

// Value is a secret value. Its zero value is empty. It formats as
// "[redacted]" with every fmt verb, logs as "[redacted]" and refuses to be
// encoded as JSON or text; [Value.Reveal] is the only way to its bytes.
//
// The bytes sit behind a pointer. A Value held in an unexported field of
// another struct is printed by fmt and slog through reflection, without
// its methods; they then show the pointer's address, never the bytes.
type Value struct {
	p *valueBytes
}

type valueBytes struct{ b []byte }

const redacted = "[redacted]"

// NewValue returns a value that holds a copy of b.
func NewValue(b []byte) Value {
	if len(b) == 0 {
		return Value{}
	}
	return Value{p: &valueBytes{b: append([]byte(nil), b...)}}
}

// Reveal returns a copy of the value's bytes.
func (v Value) Reveal() []byte {
	if v.p == nil {
		return nil
	}
	return append([]byte(nil), v.p.b...)
}

// IsZero reports whether the value is empty.
func (v Value) IsZero() bool { return v.p == nil || len(v.p.b) == 0 }

func (v Value) size() int {
	if v.p == nil {
		return 0
	}
	return len(v.p.b)
}

// String returns "[redacted]".
func (Value) String() string { return redacted }

// GoString returns "[redacted]", for the %#v verb.
func (Value) GoString() string { return redacted }

// Format writes "[redacted]" for every verb. A write to fmt's buffer
// does not fail, and Format has no way to report it.
func (Value) Format(f fmt.State, _ rune) {
	if _, err := io.WriteString(f, redacted); err != nil {
		return
	}
}

// LogValue returns "[redacted]".
func (Value) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalJSON refuses to encode the value.
func (Value) MarshalJSON() ([]byte, error) { return nil, ErrNotEncodable }

// MarshalText refuses to encode the value.
func (Value) MarshalText() ([]byte, error) { return nil, ErrNotEncodable }

// Store keeps secret values under references. Put creates or replaces the
// value of a reference, Get returns it or [ErrNotFound], and Delete removes
// it; deleting a reference that holds no value is no error. An operation
// on a reference that is not [Ref.Valid] returns [ErrInvalidRef], and
// Put refuses an empty value or one above [MaxValueLength]. List returns
// the references that hold a value and begin with prefix, sorted, without
// their values; it is how an owner finds the values it no longer names.
type Store interface {
	Put(ctx context.Context, ref Ref, v Value) error
	Get(ctx context.Context, ref Ref) (Value, error)
	Delete(ctx context.Context, ref Ref) error
	List(ctx context.Context, prefix string) ([]Ref, error)
}

func checkPut(ref Ref, v Value) error {
	if err := checkRef(ref); err != nil {
		return err
	}
	if v.IsZero() || v.size() > MaxValueLength {
		return fmt.Errorf("secrets: a value holds 1 to %d bytes", MaxValueLength)
	}
	return nil
}
