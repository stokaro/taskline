//go:build !race

package testlimit

// Scale multiplies the real-time limits of tests. A build without the race
// detector uses the limits as they are written.
const Scale = 1
