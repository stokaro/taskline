// Package invariant reports violated internal invariants.
//
// A violated invariant is a programming error that no caller can handle, for
// example the default branch of a switch that already covers every value of a
// closed enum. Unreachable is the only sanctioned way to panic in Taskline
// code; the linter forbids the panic built-in everywhere else.
package invariant

// ViolationError is the value Unreachable panics with. Recovery code at a process
// boundary can recognize it and report it as an internal error.
type ViolationError struct {
	// Message describes the state that should have been impossible.
	Message string
}

// Error implements the error interface so a recovered ViolationError can be logged
// and wrapped like any other error.
func (v ViolationError) Error() string {
	return "invariant violated: " + v.Message
}

// Unreachable panics with a ViolationError carrying msg. It never returns.
func Unreachable(msg string) {
	panic(ViolationError{Message: msg})
}
