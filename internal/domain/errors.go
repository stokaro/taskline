// Package domain holds Taskline's entities and the rules that keep them
// valid: identifiers, text limits and the task lifecycle. It is pure: it
// imports only the standard library, uuid and errx (internal/archtest), takes
// time and identifiers as arguments and performs no I/O.
package domain

import (
	"errors"
	"time"

	"github.com/go-extras/errx"
)

// ErrValidation classifies input that breaks a domain rule. Errors with this
// classification carry a [*FieldError].
var ErrValidation = errx.NewSentinel("validation failed")

// Reasons name the rule a [FieldError] reports. They are part of the wire
// contract, so clients can react without parsing messages.
const (
	ReasonRequired          = "required"
	ReasonTooLong           = "too_long"
	ReasonInvalidText       = "invalid_text"
	ReasonInvalidID         = "invalid_id"
	ReasonInvalidValue      = "invalid_value"
	ReasonInvalidTransition = "invalid_transition"
	ReasonDuplicate         = "duplicate"
	// ReasonDeleted refuses a change to a deleted task; only the owner can
	// restore it.
	ReasonDeleted = "deleted"
	// ReasonAmbiguousTime refuses a local time that a clock change repeats;
	// the candidates are the instants it names.
	ReasonAmbiguousTime = "ambiguous_time"
	// ReasonNonexistentTime refuses a local time that a clock change skips;
	// the candidate is the first instant after the gap.
	ReasonNonexistentTime = "nonexistent_time"
	// ReasonInUse refuses deleting a record that others still refer to;
	// the message says how many do.
	ReasonInUse = "in_use"
)

// FieldError reports the input field that broke a rule.
type FieldError struct {
	// Field is the wire name of the field, such as "title".
	Field string
	// Reason is one of the Reason constants.
	Reason string
	// Message is a short explanation that is safe to show to a person.
	Message string
	// Candidates are the instants a person may choose instead, for
	// [ReasonAmbiguousTime] and [ReasonNonexistentTime]; they are in the
	// zone of the field.
	Candidates []time.Time
}

// Error returns the field and the message.
func (e *FieldError) Error() string { return e.Field + ": " + e.Message }

// Invalid returns a [*FieldError] classified as [ErrValidation].
func Invalid(field, reason, message string) error {
	return errx.Classify(&FieldError{Field: field, Reason: reason, Message: message}, ErrValidation)
}

// JoinInvalid joins the errors found in the members of one request, so a
// client learns every invalid member at once. The first error that is not
// classified as [ErrValidation] is returned alone instead: a failure such
// as a missing zone database is not invalid input, and joined with field
// errors it would be reported as one. Nil errors are skipped.
func JoinInvalid(errs ...error) error {
	for _, err := range errs {
		if err != nil && !errors.Is(err, ErrValidation) {
			return err
		}
	}
	return errors.Join(errs...)
}
