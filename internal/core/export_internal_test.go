package core

import "github.com/stokaro/taskline/internal/application"

// WrapStore makes the command layer of a core started with opts use the
// store that wrap returns around the core's own, so a test can watch what
// the command layer writes, or hold a write as a command that never ends
// would. Only test builds have it.
func WrapStore(opts *Options, wrap func(application.Store) application.Store) {
	opts.wrapStore = wrap
}
