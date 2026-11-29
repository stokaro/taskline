package domain_test

import (
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func TestJoinInvalid(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	title := domain.Invalid("title", domain.ReasonRequired, "the title is required")
	urgency := domain.Invalid("urgency", domain.ReasonInvalidValue, "the urgency must be low, normal, high or urgent")

	c.Assert(domain.JoinInvalid(), qt.IsNil)
	c.Assert(domain.JoinInvalid(nil, nil), qt.IsNil)
	joined := domain.JoinInvalid(nil, title, nil, urgency)
	c.Assert(joined, qt.ErrorIs, domain.ErrValidation)
	c.Assert(joined.Error(), qt.Equals, "title: the title is required\nurgency: the urgency must be low, normal, high or urgent")

	// A failure that is not invalid input is returned alone, wherever it
	// stands, so it is not reported as a field error.
	broken := errors.New("no time zone database is configured")
	c.Assert(domain.JoinInvalid(title, broken, urgency), qt.Equals, broken)
	c.Assert(domain.JoinInvalid(nil, broken), qt.Equals, broken)
}
