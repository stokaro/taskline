package ipc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// Patch is a member of an update (docs/architecture.md, "Command path"):
// an absent member leaves the field unchanged, null clears it and a value
// sets it. A struct member of this type that a request may leave out is
// tagged omitzero, so that the zero Patch encodes as an absent member; one
// without the tag is required and takes null or a value.
type Patch[T any] struct {
	present bool
	null    bool
	value   T
}

// Set returns a patch that sets v.
func Set[T any](v T) Patch[T] { return Patch[T]{present: true, value: v} }

// Null returns a patch that clears its field.
func Null[T any]() Patch[T] { return Patch[T]{present: true, null: true} }

// IsZero reports whether the member is absent.
func (p Patch[T]) IsZero() bool { return !p.present }

// IsNull reports whether the member is null.
func (p Patch[T]) IsNull() bool { return p.null }

// Value returns the value the member sets, and false when it is absent or
// null.
func (p Patch[T]) Value() (T, bool) { return p.value, p.present && !p.null }

// MarshalJSONTo writes null or the value. An absent member is left out by
// omitzero before this runs.
func (p Patch[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if p.null {
		return enc.WriteToken(jsontext.Null)
	}
	return json.MarshalEncode(enc, p.value)
}

// UnmarshalJSONFrom reads null or a value; the decoder's options, such as
// rejecting unknown members of an object value, apply to the value.
func (p *Patch[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() == 'n' {
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		*p = Null[T]()
		return nil
	}
	var v T
	if err := json.UnmarshalDecode(dec, &v); err != nil {
		return err
	}
	*p = Set(v)
	return nil
}
