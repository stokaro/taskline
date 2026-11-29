// Package archtest enforces Taskline's package dependency rules.
//
// The rules live in [Rules] as data. [Check] evaluates them against an import
// graph; the package test loads the real graph of this module for every
// supported build configuration and fails on any violation. Keeping the rule
// engine free of loading code makes it testable with synthetic graphs.
package archtest

import (
	"cmp"
	"slices"
	"strings"
)

// Graph maps a package import path to the import paths it imports directly.
type Graph map[string][]string

// Rule restricts what a set of packages may import.
type Rule struct {
	// Name identifies the rule in failure messages.
	Name string
	// Reason explains why the rule exists.
	Reason string
	// Scope lists the package path prefixes the rule applies to. An empty
	// Scope applies the rule to every package of the module.
	Scope []string
	// Exempt lists package path prefixes excluded from Scope.
	Exempt []string
	// ExemptPackages lists packages excluded from Scope by their exact
	// path, each with its own tests (the path with "/_test"), but not the
	// packages below them.
	ExemptPackages []string
	// Deny lists import path prefixes that packages in scope must not import.
	// Deny wins over AllowOnly.
	Deny []string
	// AllowOnly, when non-nil, lists the only import path prefixes allowed
	// besides the standard library (when AllowStd is set).
	AllowOnly []string
	// AllowStd permits any standard-library import under AllowOnly.
	AllowStd bool
	// Transitive applies Deny to everything a package reaches, not only its
	// direct imports. AllowOnly is always checked on direct imports.
	Transitive bool
}

// Violation is one forbidden import found by [Check].
type Violation struct {
	Rule    string
	Package string
	Import  string
	// Via is the import chain from Package to Import for a transitive rule,
	// excluding both ends. It is empty for a direct import.
	Via []string
}

// String formats the violation for a test failure.
func (v Violation) String() string {
	steps := append(append([]string{v.Package}, v.Via...), v.Import)
	return v.Rule + ": " + strings.Join(steps, " -> ")
}

// Matches reports whether path equals prefix or lies below it.
func Matches(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func matchesAny(path string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return Matches(path, p) })
}

// IsStandard reports whether path names a standard-library package, using the
// convention that only non-standard paths have a dot in their first element.
func IsStandard(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".") && path != "C"
}

// Check evaluates rules over the packages of module in graph and returns the
// violations sorted by rule, package and import.
func Check(module string, graph Graph, rules []Rule) []Violation {
	var out []Violation
	for _, pkg := range sortedKeys(graph) {
		if !Matches(pkg, module) {
			continue
		}
		for i := range rules {
			if !rules[i].applies(pkg) {
				continue
			}
			out = append(out, rules[i].check(pkg, graph)...)
		}
	}
	slices.SortFunc(out, func(a, b Violation) int {
		return cmp.Or(cmp.Compare(a.Rule, b.Rule), cmp.Compare(a.Package, b.Package), cmp.Compare(a.Import, b.Import))
	})
	return slices.CompactFunc(out, func(a, b Violation) bool {
		return a.Rule == b.Rule && a.Package == b.Package && a.Import == b.Import
	})
}

func (r Rule) applies(pkg string) bool {
	if len(r.Scope) > 0 && !matchesAny(pkg, r.Scope) {
		return false
	}
	return !matchesAny(pkg, r.Exempt) && !slices.Contains(r.ExemptPackages, strings.TrimSuffix(pkg, "/_test"))
}

func (r Rule) check(pkg string, graph Graph) []Violation {
	var out []Violation
	for _, imp := range graph[pkg] {
		if r.forbiddenDirect(imp) {
			out = append(out, Violation{Rule: r.Name, Package: pkg, Import: imp})
		}
	}
	if r.Transitive {
		out = append(out, r.reachable(pkg, graph)...)
	}
	return out
}

func (r Rule) forbiddenDirect(imp string) bool {
	if matchesAny(imp, r.Deny) {
		return true
	}
	if r.AllowOnly == nil {
		return false
	}
	if r.AllowStd && IsStandard(imp) {
		return false
	}
	return !matchesAny(imp, r.AllowOnly)
}

// reachable finds denied packages reached through at least one intermediate
// package, using breadth-first search so each reported chain is a shortest one.
func (r Rule) reachable(start string, graph Graph) []Violation {
	parent := map[string]string{start: ""}
	queue := []string{start}
	var out []Violation
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range graph[cur] {
			if _, seen := parent[next]; seen {
				continue
			}
			parent[next] = cur
			if matchesAny(next, r.Deny) && cur != start {
				out = append(out, Violation{Rule: r.Name, Package: start, Import: next, Via: chain(parent, cur, start)})
			}
			queue = append(queue, next)
		}
	}
	return out
}

func chain(parent map[string]string, last, start string) []string {
	var via []string
	for p := last; p != start; p = parent[p] {
		via = append(via, p)
	}
	slices.Reverse(via)
	return via
}

func sortedKeys(graph Graph) []string {
	keys := make([]string, 0, len(graph))
	for k := range graph {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
