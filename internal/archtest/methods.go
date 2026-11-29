package archtest

import (
	"cmp"
	"slices"
)

// Calls maps a package import path to the names of the methods its code
// calls or takes as method values, on any type.
type Calls map[string][]string

// MethodRule restricts which packages may call a method. An import rule
// cannot state this when the method belongs to a port that many packages
// import for other reasons. The rule names the method alone, so it holds
// for every type with a method of that name, an interface that a package
// declares for itself included.
type MethodRule struct {
	// Name identifies the rule in failure messages.
	Name string
	// Reason explains why the rule exists.
	Reason string
	// Method is the name of the method.
	Method string
	// AllowIn lists the package path prefixes that may call the method.
	AllowIn []string
	// Requires, when set, names a method that an allowed package must
	// also call when it calls Method, such as the routing decision that
	// selects what the call may use. A package under one of the prefixes
	// of RequiresExempt need not, such as a test suite that calls Method
	// on fixtures without a store.
	Requires       string
	RequiresExempt []string
}

// CheckMethods evaluates rules over the packages of module in calls and
// returns the violations sorted by rule and package. The Import of a
// violation names the method, and the method it was required with when
// the package calls Method without it.
func CheckMethods(module string, calls Calls, rules []MethodRule) []Violation {
	var out []Violation
	for _, pkg := range sortedKeys(Graph(calls)) {
		if !Matches(pkg, module) {
			continue
		}
		for i := range rules {
			r := &rules[i]
			if !slices.Contains(calls[pkg], r.Method) {
				continue
			}
			if !matchesAny(pkg, r.AllowIn) {
				out = append(out, Violation{Rule: r.Name, Package: pkg, Import: r.Method})
				continue
			}
			if r.Requires != "" && !matchesAny(pkg, r.RequiresExempt) && !slices.Contains(calls[pkg], r.Requires) {
				out = append(out, Violation{Rule: r.Name, Package: pkg, Import: r.Method + " without " + r.Requires})
			}
		}
	}
	slices.SortFunc(out, func(a, b Violation) int {
		return cmp.Or(cmp.Compare(a.Rule, b.Rule), cmp.Compare(a.Package, b.Package))
	})
	return out
}
