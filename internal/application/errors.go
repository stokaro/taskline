package application

import (
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// Classifications of command failures. Validation failures use
// [domain.ErrValidation].
var (
	// ErrNotFound reports an entity that does not exist or that the actor
	// may not see; the two are not distinguished.
	ErrNotFound = errx.NewSentinel("not found")
	// ErrRevisionConflict reports an expected revision that is no longer
	// current. Errors from commands carry a [*RevisionConflictError].
	ErrRevisionConflict = errx.NewSentinel("revision conflict")
	// ErrIdempotencyConflict reports an idempotency key that was already
	// used for a different request.
	ErrIdempotencyConflict = errx.NewSentinel("idempotency conflict")
	// ErrDuplicate is what a store reports when an inserted ID is taken.
	ErrDuplicate = errx.NewSentinel("duplicate")
	// ErrPurged is what a store reports when an inserted ID belonged to a
	// task that was deleted and purged ([Service.PurgeDeleted]); the
	// deleted-ID ledger keeps such IDs from ever naming a task again.
	ErrPurged = errx.NewSentinel("purged", ErrDuplicate)
	// ErrUnauthenticated reports an MCP client whose name or token is not
	// valid: unknown, revoked, or replaced by a rotation.
	ErrUnauthenticated = errx.NewSentinel("unauthenticated")
	// ErrForbidden reports a command the actor's scopes do not allow.
	ErrForbidden = errx.NewSentinel("forbidden")
	// ErrTokenFile reports an MCP token file that could not be written or
	// removed. Its message says what took effect and how to repair it, and
	// never contains a token.
	ErrTokenFile = errx.NewSentinel("token file")
)

func errUnauthenticated() error {
	return errx.Classify(errors.New("the MCP client is not registered, or its token was rotated or revoked"), ErrUnauthenticated)
}

func errForbidden(message string) error { return errx.Classify(errors.New(message), ErrForbidden) }

func errNotFound(what string) error {
	return errx.Classify(errors.New("the "+what+" does not exist"), ErrNotFound)
}

// RevisionConflictError carries the current state of the entity whose
// expected revision did not match, so the caller can decide what to do
// instead of retrying blindly (docs/api-and-mcp.md).
type RevisionConflictError struct {
	Expected domain.Revision
	// Current is the entity as it is now, of the kind the command names.
	Current Entity
	// ConflictingFields are the fields the command sets that an explicit
	// edit after the expected revision changed, by name; empty when none
	// is known to have changed. Only a task command reports them.
	ConflictingFields []string
}

// Error describes the conflict; without Current it names no entity.
func (e *RevisionConflictError) Error() string {
	if e.Current == nil {
		return "expected revision " + e.Expected.String() + ", but the entity is at another revision"
	}
	ref := e.Current.ref()
	return "expected revision " + e.Expected.String() + ", but the " + ref.Kind + " is at revision " + ref.Revision.String()
}

func revisionConflict(expected domain.Revision, current Entity) error {
	return errx.Classify(&RevisionConflictError{Expected: expected, Current: current}, ErrRevisionConflict)
}
