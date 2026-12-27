package contract_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

func TestFailClassifies(t *testing.T) {
	t.Parallel()
	cause := errors.New("the wire broke")
	for _, class := range contract.Classes() {
		err := contract.Fail(class, cause)
		qt.Assert(t, contract.ClassOf(err), qt.Equals, class)
		qt.Assert(t, errors.Is(err, cause), qt.IsTrue, qt.Commentf("class %s", class))
		// Without a cause the error names the class.
		bare := contract.Fail(class, nil)
		qt.Assert(t, contract.ClassOf(bare), qt.Equals, class)
		qt.Assert(t, bare, qt.ErrorMatches, "the acquisition failed: "+string(class)+".*")
	}
	// A class the contract does not know is transient, like an error
	// without one.
	qt.Assert(t, contract.ClassOf(contract.Fail("made_up", cause)), qt.Equals, contract.ClassTransient)
	qt.Assert(t, contract.Classes(), qt.HasLen, 8)
}

func TestFailUsesTheSentinels(t *testing.T) {
	t.Parallel()
	for class, sentinel := range map[contract.Class]error{
		contract.ClassTransient: contract.ErrTransient, contract.ClassRateLimited: contract.ErrRateLimited,
		contract.ClassNeedsUserAction: contract.ErrNeedsUserAction, contract.ClassAccessDenied: contract.ErrAccessDenied,
		contract.ClassCursorExpired: contract.ErrCursorExpired, contract.ClassUnavailable: contract.ErrUnavailable,
		contract.ClassMalformed: contract.ErrMalformed, contract.ClassCanceled: context.Canceled,
	} {
		qt.Assert(t, errors.Is(contract.Fail(class, errors.New("x")), sentinel), qt.IsTrue, qt.Commentf("class %s", class))
	}
}

func TestClassOf(t *testing.T) {
	t.Parallel()
	qt.Assert(t, contract.ClassOf(nil), qt.Equals, contract.Class(""))
	// An adapter that forgets to classify is retried, not stopped.
	qt.Assert(t, contract.ClassOf(errors.New("unclassified")), qt.Equals, contract.ClassTransient)
	qt.Assert(t, contract.ClassOf(context.DeadlineExceeded), qt.Equals, contract.ClassTransient)
	qt.Assert(t, contract.ClassOf(fmt.Errorf("fetch: %w", context.Canceled)), qt.Equals, contract.ClassCanceled)
	// A canceled context wins over whatever the adapter said on its way
	// out.
	qt.Assert(t, contract.ClassOf(errors.Join(contract.Fail(contract.ClassNeedsUserAction, nil), context.Canceled)), qt.Equals,
		contract.ClassCanceled)
}

// When an error carries several classes, the one that stops the most
// wins.
func TestClassOfPrefersTheClassThatStopsTheMost(t *testing.T) {
	t.Parallel()
	order := []contract.Class{
		contract.ClassNeedsUserAction, contract.ClassAccessDenied, contract.ClassCursorExpired, contract.ClassRateLimited,
		contract.ClassUnavailable, contract.ClassMalformed, contract.ClassTransient,
	}
	for i, strong := range order {
		for _, weak := range order[i+1:] {
			both := errors.Join(contract.Fail(weak, nil), contract.Fail(strong, nil))
			qt.Assert(t, contract.ClassOf(both), qt.Equals, strong, qt.Commentf("%s with %s", strong, weak))
			both = errors.Join(contract.Fail(strong, nil), contract.Fail(weak, nil))
			qt.Assert(t, contract.ClassOf(both), qt.Equals, strong, qt.Commentf("%s with %s", strong, weak))
		}
	}
}

func TestRetryable(t *testing.T) {
	t.Parallel()
	want := map[contract.Class]bool{
		contract.ClassTransient: true, contract.ClassRateLimited: true, contract.ClassUnavailable: true, contract.ClassMalformed: true,
		contract.ClassNeedsUserAction: false, contract.ClassAccessDenied: false, contract.ClassCursorExpired: false,
		contract.ClassCanceled: false,
	}
	for _, class := range contract.Classes() {
		qt.Assert(t, class.Retryable(), qt.Equals, want[class], qt.Commentf("class %s", class))
	}
}

func TestRateLimited(t *testing.T) {
	t.Parallel()
	cause := errors.New("429")
	for name, tc := range map[string]struct {
		in   time.Duration
		want time.Duration
		ok   bool
	}{
		"a hint":            {90 * time.Second, 90 * time.Second, true},
		"no hint":           {0, 0, false},
		"a negative hint":   {-time.Second, 0, false},
		"the longest hint":  {contract.MaxRetryAfter, contract.MaxRetryAfter, true},
		"a hint over a day": {contract.MaxRetryAfter + time.Nanosecond, contract.MaxRetryAfter, true},
		"the shortest hint": {time.Nanosecond, time.Nanosecond, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := contract.RateLimited(tc.in, cause)
			qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassRateLimited)
			qt.Assert(t, errors.Is(err, cause), qt.IsTrue)
			got, ok := contract.RetryAfter(fmt.Errorf("page 2: %w", err))
			qt.Assert(t, ok, qt.Equals, tc.ok)
			qt.Assert(t, got, qt.Equals, tc.want)
		})
	}
	_, ok := contract.RetryAfter(contract.Fail(contract.ClassRateLimited, cause))
	qt.Assert(t, ok, qt.IsFalse)
	_, ok = contract.RetryAfter(nil)
	qt.Assert(t, ok, qt.IsFalse)
	// A hint built by hand past the limit is cut when it is read.
	got, ok := contract.RetryAfter(&contract.RateLimitError{RetryAfter: 48 * time.Hour})
	qt.Assert(t, ok, qt.IsTrue)
	qt.Assert(t, got, qt.Equals, contract.MaxRetryAfter)
}

func TestRateLimitErrorText(t *testing.T) {
	t.Parallel()
	qt.Assert(t, (&contract.RateLimitError{}).Error(), qt.Equals, "rate limited by the source")
	qt.Assert(t, (&contract.RateLimitError{RetryAfter: time.Minute}).Error(), qt.Equals, "rate limited by the source; retry after 1m0s")
	qt.Assert(t, (&contract.RateLimitError{RetryAfter: time.Minute, Err: errors.New("429")}).Error(), qt.Equals,
		"rate limited by the source; retry after 1m0s: 429")
	qt.Assert(t, (&contract.RateLimitError{Err: errors.New("429")}).Error(), qt.Equals, "rate limited by the source: 429")
	qt.Assert(t, (&contract.RateLimitError{}).Unwrap(), qt.IsNil)
}

func TestRetrySeconds(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]time.Duration{
		"": 0, "soon": 0, "0": 0, "-5": 0, "1": time.Second, "90": 90 * time.Second,
		"86400": contract.MaxRetryAfter, "86401": contract.MaxRetryAfter, "99999999999": 0,
		"Sun, 29 Nov 2026 14:00:00 GMT": 0,
	} {
		qt.Check(t, contract.RetrySeconds(value), qt.Equals, want, qt.Commentf("Retry-After: %q", value))
	}
}
