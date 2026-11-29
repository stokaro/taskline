package domain_test

import (
	"runtime/debug"
	"testing"
)

// TestMain caps the stack of every goroutine at 64 MB instead of Go's
// default of 1 GB. The deepest legitimate recursion in the package is
// midpoint's: 129 calls, for the key of 128 z's with nothing after it in
// TestKeyBetweenRefuses, which runs within a 1 MB cap. A fault that makes
// midpoint call itself with the same arguments then overflows the stack
// at once, instead of growing each parallel test goroutine toward 1 GB.
func TestMain(m *testing.M) {
	debug.SetMaxStack(64 << 20)
	// The test binary exits with m.Run's code when TestMain returns. The
	// package's tests may not import os (internal/archtest).
	m.Run()
}
