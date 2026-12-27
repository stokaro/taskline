//go:build darwin && !cgo && crosscheck

package secrets

import (
	"context"
	"errors"
)

// errCrosscheck is what every operation of the crosscheck stub returns.
var errCrosscheck = errors.New("secrets: this build is the crosscheck stub, which has no keychain")

// Keychain is the stub that the darwin cross-check build type-checks
// against (ADR 0001): it refuses every operation. A helper built for use
// carries cgo and the real keychain store.
type Keychain struct{}

var _ Store = (*Keychain)(nil)

// OpenKeychain returns the stub.
func OpenKeychain(string) (*Keychain, error) { return nil, errCrosscheck }

// CreateKeychainFile refuses to create a keychain file.
func CreateKeychainFile(string, string) (*Keychain, func() error, error) {
	return nil, nil, errCrosscheck
}

// Put refuses.
func (*Keychain) Put(context.Context, Ref, Value) error { return errCrosscheck }

// Get refuses.
func (*Keychain) Get(context.Context, Ref) (Value, error) { return Value{}, errCrosscheck }

// Delete refuses.
func (*Keychain) Delete(context.Context, Ref) error { return errCrosscheck }

// List refuses.
func (*Keychain) List(context.Context, string) ([]Ref, error) { return nil, errCrosscheck }
