package archtest

import (
	"cmp"
	"slices"
	"strings"
)

// Uses maps a package import path to the full names of the functions of
// the module that its code uses, by a call or as a function value, as
// go/types prints them ([go/types.Func.FullName]), such as
// "github.com/stokaro/taskline/internal/keyrouting.Decide".
type Uses map[string][]string

// FuncRule restricts which packages may use a function. It names one
// function of one package, so it suits a package-level function, which no
// type of another package can stand in for; a method, which an interface
// can, takes a [MethodRule].
type FuncRule struct {
	// Name identifies the rule in failure messages.
	Name string
	// Reason explains why the rule exists.
	Reason string
	// Funcs lists the full names of the functions.
	Funcs []string
	// AllowIn lists the package path prefixes that may use them.
	AllowIn []string
	// AllowTests lets the tests of every package use them: the graph node
	// of a package's tests, which ends in "/_test", is no part of the
	// product and no other package can import it.
	AllowTests bool
}

// CheckFuncs evaluates rules over the packages of module in uses and
// returns the violations sorted by rule, package and function. The Import
// of a violation names the function.
func CheckFuncs(module string, uses Uses, rules []FuncRule) []Violation {
	var out []Violation
	for _, pkg := range sortedKeys(Graph(uses)) {
		if !Matches(pkg, module) {
			continue
		}
		for i := range rules {
			r := &rules[i]
			if matchesAny(pkg, r.AllowIn) || r.AllowTests && strings.HasSuffix(pkg, "/_test") {
				continue
			}
			for _, fn := range r.Funcs {
				if slices.Contains(uses[pkg], fn) {
					out = append(out, Violation{Rule: r.Name, Package: pkg, Import: fn})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Violation) int {
		return cmp.Or(cmp.Compare(a.Rule, b.Rule), cmp.Compare(a.Package, b.Package), cmp.Compare(a.Import, b.Import))
	})
	return out
}
