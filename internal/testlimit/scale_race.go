//go:build race

package testlimit

// Scale multiplies the real-time limits of tests. Under the race detector
// the store and MCP tests of this module run 4 to 9 times slower at the
// median, so the limits get ten times their base.
const Scale = 10
