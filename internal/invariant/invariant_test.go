package invariant_test

import (
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/invariant"
)

func TestUnreachablePanicsWithViolationError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		invariant.Unreachable("closed enum gained a value")
	}()

	violation, ok := recovered.(invariant.ViolationError)
	c.Assert(ok, qt.IsTrue, qt.Commentf("recovered %T, want invariant.ViolationError", recovered))
	c.Assert(violation.Message, qt.Equals, "closed enum gained a value")
	c.Assert(violation.Error(), qt.Equals, "invariant violated: closed enum gained a value")
}

func TestViolationErrorIsAnError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var err error = invariant.ViolationError{Message: "x"}
	var target invariant.ViolationError
	c.Assert(errors.As(err, &target), qt.IsTrue)
	c.Assert(target.Message, qt.Equals, "x")
}
