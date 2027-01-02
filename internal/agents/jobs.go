package agents

import (
	"context"
	"time"
)

// Assignment carries a routed page request. Only domain source fields
// cross the wire. The execution profile stays on the machine that owns it.
type Assignment struct {
	// Check is a server-local admission check. It never leaves this process.
	Check      func(context.Context) error
	Host       string
	Grant      Grant
	Run        string
	Generation int64
	Revision   int64
	Until      time.Time
	Input      []byte
}

// Dispatcher invokes publish once, under the authenticated session fence,
// after assembling and verifying the complete result. Permitted is true if
// execution cannot be ruled out, including on loss of contact.
type Dispatcher interface {
	Dispatch(ctx context.Context, job Assignment, publish func(context.Context, []byte) error) (permitted bool, err error)
}

// Budget pins an installed CLI model account independently of worker input.
// Its credential identifies the quota ledger only.
type Budget struct {
	Engine     string `json:"engine"`
	Credential string `json:"credential_id"`
}
