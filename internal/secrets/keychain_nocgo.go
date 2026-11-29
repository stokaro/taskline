//go:build darwin && !cgo && !crosscheck

package secrets

// A darwin build without cgo would have no keychain store. ADR 0001 makes
// it fail to compile instead of falling back to a store that keeps no
// secret: build with CGO_ENABLED=1, or with -tags=crosscheck to type-check
// darwin code without a C toolchain.
var _ = darwinBuildsNeedCGOEnabled1OrTheCrosscheckTag
