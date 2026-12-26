package contract

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"
)

// Class says what a failed acquisition means for the collector. An
// adapter classifies every error it returns with one of the sentinels
// below ([Fail], [RateLimited]); [ClassOf] reads the class back.
type Class string

// Failure classes.
const (
	// ClassTransient is a failure that may pass on its own: a network
	// error, a timeout, a server error. The collector retries with
	// backoff from the cursor it holds.
	ClassTransient Class = "transient"
	// ClassRateLimited is a refusal by the source's rate limit. The
	// collector waits for the hint of the error ([RetryAfter]), or backs
	// off without one.
	ClassRateLimited Class = "rate_limited"
	// ClassNeedsUserAction is a credential that is missing, invalid or
	// revoked, or a login that needs the person. The collector stops the
	// connection until the person acts; it never retries in a loop.
	ClassNeedsUserAction Class = "needs_user_action"
	// ClassAccessDenied is a resource the identity may no longer read.
	// The collector stops that resource and keeps the others.
	ClassAccessDenied Class = "access_denied"
	// ClassCursorExpired is a cursor the source no longer honors. The
	// collector drops it and rebuilds from a bounded window
	// ([Progress.Expire]).
	ClassCursorExpired Class = "cursor_expired"
	// ClassUnavailable is a source, a host or the secret store that
	// cannot be reached now. The scan is blocked, not empty; the
	// collector retries later.
	ClassUnavailable Class = "unavailable"
	// ClassMalformed is an answer the adapter could not read, as after a
	// change of the source's schema. The collector retries with backoff
	// and reports the source as needing attention when it persists.
	ClassMalformed Class = "malformed"
	// ClassCanceled is an acquisition the core canceled, as at shutdown.
	// It is not a failure of the source.
	ClassCanceled Class = "canceled"
)

// Classes returns every failure class.
func Classes() []Class {
	return []Class{
		ClassTransient, ClassRateLimited, ClassNeedsUserAction, ClassAccessDenied, ClassCursorExpired, ClassUnavailable,
		ClassMalformed, ClassCanceled,
	}
}

// Retryable reports whether the collector tries the same acquisition
// again on its own after a failure of the class.
func (c Class) Retryable() bool {
	return c == ClassTransient || c == ClassRateLimited || c == ClassUnavailable || c == ClassMalformed
}

// The sentinels that classify an adapter's errors.
var (
	ErrTransient       = errx.NewSentinel("transient source failure")
	ErrRateLimited     = errx.NewSentinel("rate limited by the source")
	ErrNeedsUserAction = errx.NewSentinel("the source needs the user's action")
	ErrAccessDenied    = errx.NewSentinel("access to the resource denied")
	ErrCursorExpired   = errx.NewSentinel("cursor expired")
	ErrUnavailable     = errx.NewSentinel("source unavailable")
	ErrMalformed       = errx.NewSentinel("malformed source answer")
)

// MaxRetryAfter is the longest wait a source's rate-limit hint can ask
// for. A longer hint is cut to it, so no answer of a source parks a
// connection for good.
const MaxRetryAfter = 24 * time.Hour

// RetrySeconds reads a Retry-After header given in seconds: the wait it
// asks for, at most [MaxRetryAfter], or 0 when it gives none.
func RetrySeconds(value string) time.Duration {
	seconds, err := strconv.ParseInt(value, 10, 32)
	if err != nil {
		return 0
	}
	return min(time.Duration(max(seconds, 0))*time.Second, MaxRetryAfter)
}

// Fail classifies cause as a failure of the class. A nil cause gets a
// message that names the class. [ClassRateLimited] carries no hint this
// way; use [RateLimited] for one. [ClassCanceled] needs no call: a
// canceled context classifies itself.
func Fail(class Class, cause error) error {
	if cause == nil {
		cause = errors.New("the acquisition failed: " + string(class))
	}
	// Statements rather than the cases of a switch, so that the mutation
	// ratchet sees each condition as covered.
	if class == ClassRateLimited {
		return errx.Classify(cause, ErrRateLimited)
	}
	if class == ClassNeedsUserAction {
		return errx.Classify(cause, ErrNeedsUserAction)
	}
	if class == ClassAccessDenied {
		return errx.Classify(cause, ErrAccessDenied)
	}
	if class == ClassCursorExpired {
		return errx.Classify(cause, ErrCursorExpired)
	}
	if class == ClassUnavailable {
		return errx.Classify(cause, ErrUnavailable)
	}
	if class == ClassMalformed {
		return errx.Classify(cause, ErrMalformed)
	}
	if class == ClassCanceled {
		return canceledError{cause: cause}
	}
	return errx.Classify(cause, ErrTransient)
}

// canceledError is a cause that is also a canceled context.
type canceledError struct{ cause error }

func (e canceledError) Error() string { return e.cause.Error() }

func (e canceledError) Unwrap() []error { return []error{e.cause, context.Canceled} }

// RateLimitError is a refusal by a source's rate limit with the wait the
// source asked for.
type RateLimitError struct {
	// RetryAfter is how long the source asked to wait, from 0 to
	// [MaxRetryAfter]; 0 means it gave no hint.
	RetryAfter time.Duration
	// Err is the cause.
	Err error
}

// Error describes the refusal.
func (e *RateLimitError) Error() string {
	msg := "rate limited by the source"
	if e.RetryAfter > 0 {
		msg += "; retry after " + e.RetryAfter.String()
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap returns the cause.
func (e *RateLimitError) Unwrap() error { return e.Err }

// RateLimited is a failure of [ClassRateLimited] with the wait the source
// asked for. A negative wait counts as none, and one over
// [MaxRetryAfter] is cut to it.
func RateLimited(retryAfter time.Duration, cause error) error {
	return errx.Classify(&RateLimitError{RetryAfter: min(max(retryAfter, 0), MaxRetryAfter), Err: cause}, ErrRateLimited)
}

// RetryAfter returns the wait a rate-limited source asked for, and
// whether err carries one.
func RetryAfter(err error) (time.Duration, bool) {
	e, ok := errors.AsType[*RateLimitError](err)
	if !ok || e.RetryAfter <= 0 {
		return 0, false
	}
	return min(e.RetryAfter, MaxRetryAfter), true
}

// ClassOf returns the class of an acquisition error. When an error
// carries several classes the one that stops the most wins: a credential
// the person must fix, then a denied resource, an expired cursor, a rate
// limit, an unavailable source and a malformed answer. A canceled context
// is [ClassCanceled] whatever else the error says. An error without a
// class, a deadline that passed included, is [ClassTransient]: the
// collector retries it with backoff and counts it, so an adapter that
// forgets to classify cannot stop a connection for good or hide a
// failure. A nil error has no class.
func ClassOf(err error) Class {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return ClassCanceled
	}
	for _, c := range []struct {
		sentinel error
		class    Class
	}{
		{ErrNeedsUserAction, ClassNeedsUserAction},
		{ErrAccessDenied, ClassAccessDenied},
		{ErrCursorExpired, ClassCursorExpired},
		{ErrRateLimited, ClassRateLimited},
		{ErrUnavailable, ClassUnavailable},
		{ErrMalformed, ClassMalformed},
	} {
		if errors.Is(err, c.sentinel) {
			return c.class
		}
	}
	return ClassTransient
}
