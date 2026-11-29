// Package testlimit sizes the real-time bounds of tests for the build that
// runs them.
//
// A test bounds every wait on real time, so an operation that hangs fails
// the test instead of hanging the package, and a mutation run counts the
// mutant as killed instead of timed out. Such a limit is sized for a build
// without the race detector: far above the slowest healthy run on a loaded
// host, and short enough to fail fast. The race detector slows the same
// work by 2 to 20 times and leaves that margin too thin, so a test writes
// each limit as its base multiplied by [Scale], for example
//
//	const realLimit = 2 * time.Second * testlimit.Scale
//
// A duration that the code under test must honor is not a limit and is
// not scaled: a timeout handed to it, a time it must stay under because of
// its own timeout, a quiet period, or a short wait that must pass without
// an event. A limit that must stay below such a duration keeps that
// relation with min, and so do the limits of all the waits inside that
// duration together, not only the last one. Nor are waits on the fake
// clock of a synctest bubble scaled, since that clock does not move while
// goroutines run.
//
// Only test files import this package; an archtest rule keeps it out of
// the product graph.
package testlimit
