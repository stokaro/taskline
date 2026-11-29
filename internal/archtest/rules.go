package archtest

import "slices"

// Module is the import path of the Taskline Go module.
const Module = "github.com/stokaro/taskline"

// Import paths named by more than one rule.
const (
	pkgSQL    = "database/sql"
	pkgSQLite = "modernc.org/sqlite"
	pkgExec   = "os/exec"
)

func m(rel string) string { return Module + "/" + rel }

// TestLibraries returns the imports that test files may use in every package,
// in addition to what their package's rules allow.
func TestLibraries() []string {
	return []string{"github.com/frankban/quicktest", "pgregory.net/rapid"}
}

// ForTests returns rules for the graph that includes test files: each
// allowlist also admits the rule's own scope (such as the package under test)
// and [TestLibraries]; denials are unchanged, so a test file may not import
// what its package may not.
func ForTests(rules []Rule) []Rule {
	out := make([]Rule, len(rules))
	for i := range rules {
		out[i] = rules[i]
		if rules[i].AllowOnly != nil {
			// A test may also import the packages its rule covers, such as the
			// package under test.
			out[i].AllowOnly = slices.Concat(rules[i].AllowOnly, rules[i].Scope, TestLibraries())
		}
	}
	return out
}

// Rules returns Taskline's dependency rules. Rules name packages that may not
// exist yet; a rule over a missing package simply has nothing to check, so the
// layering is fixed before the code arrives. The layers are described in
// docs/architecture.md.
func Rules() []Rule {
	return []Rule{
		{
			Name:      "domain-is-pure",
			Reason:    "domain rules must be deterministic and testable without I/O",
			Scope:     []string{m("internal/domain")},
			AllowOnly: []string{m("internal/domain"), m("internal/invariant"), "github.com/go-extras/errx"},
			AllowStd:  true,
			Deny:      []string{pkgSQL, "net", "os", pkgExec, "syscall", "unsafe", "log"},
		},
		{
			Name:   "application-has-no-drivers",
			Reason: "the command layer depends on ports, not on storage or transport implementations",
			Scope:  []string{m("internal/application")},
			Deny:   []string{m("internal/storage"), m("internal/transport"), m("internal/secrets"), pkgSQL, pkgSQLite, "net/http", pkgExec},
		},
		{
			Name:       "transport-does-not-reach-storage",
			Reason:     "UI, CLI and MCP adapters go through the command layer",
			Scope:      []string{m("internal/transport")},
			Deny:       []string{m("internal/storage"), pkgSQL, pkgSQLite},
			Transitive: true,
		},
		{
			Name:       "cli-is-a-socket-client",
			Reason:     "CLI commands talk to the running core and never open the database; main supplies the serve path",
			Scope:      []string{m("internal/cli")},
			Deny:       []string{m("internal/core"), m("internal/storage"), m("internal/secrets"), pkgSQL, pkgSQLite},
			Transitive: true,
		},
		{
			Name: "mcp-is-a-socket-client",
			Reason: "the MCP bridge reaches tasks only through the core's socket, as the client the agent registered, " +
				"so the core applies the client's scopes to every call",
			Scope:      []string{m("internal/transport/mcp")},
			Deny:       []string{m("internal/core"), m("internal/storage"), m("internal/secrets"), pkgSQL, pkgSQLite},
			Transitive: true,
		},
		{
			Name:   "sql-only-in-storage",
			Reason: "the Go core is the only writer of canonical state, through internal/storage",
			Exempt: []string{m("internal/storage")},
			Deny:   []string{pkgSQL, pkgSQLite},
		},
		{
			Name:   "exec-only-in-procexec",
			Reason: "child processes need argv without a shell, process groups and bounded output",
			Exempt: []string{m("internal/platform/procexec")},
			// execabs wraps os/exec.
			Deny: []string{pkgExec, "golang.org/x/sys/execabs"},
		},
		{
			Name:   "secrets-imported-by-wiring-only",
			Reason: "only the helper's serve path may hold the secret store",
			Exempt: []string{m("internal/secrets"), m("internal/core"), m("cmd/taskline")},
			Deny:   []string{m("internal/secrets")},
		},
		{
			Name:       "secrets-unreachable-from-surfaces",
			Reason:     "no command, transport or domain path may reach stored secrets",
			Scope:      []string{m("internal/domain"), m("internal/application"), m("internal/transport")},
			Deny:       []string{m("internal/secrets")},
			Transitive: true,
		},
		{
			Name:   "cgo-only-in-secrets",
			Reason: "cgo is limited to the Keychain wrapper (ADR 0001)",
			Exempt: []string{m("internal/secrets")},
			Deny:   []string{"C", "runtime/cgo", "unsafe"},
		},
		{
			Name:   "internal-does-not-import-cmd",
			Reason: "commands wire packages together; packages do not depend on commands",
			Scope:  []string{m("internal")},
			Deny:   []string{m("cmd")},
		},
		{
			Name:       "platform-is-a-leaf",
			Reason:     "platform adapters serve the core and must not depend on it",
			Scope:      []string{m("internal/platform")},
			Deny:       []string{m("internal/domain"), m("internal/application"), m("internal/storage"), m("internal/transport")},
			Transitive: true,
		},
		{
			Name:      "invariant-is-a-leaf",
			Reason:    "every package may use invariant, so it may use nothing else",
			Scope:     []string{m("internal/invariant")},
			AllowOnly: []string{},
			AllowStd:  true,
		},
		{
			Name:   "no-analysis-tooling-in-product",
			Reason: "golang.org/x/tools is a test dependency of archtest only",
			Exempt: []string{m("internal/archtest")},
			Deny:   []string{"golang.org/x/tools"},
		},
	}
}

// ProductRules returns the rules that hold for the product graph only. The
// graph that includes test files keeps the denials of [Rules] ([ForTests]),
// so a rule that test files are exempt from cannot be one of them.
func ProductRules() []Rule {
	return []Rule{{
		Name:   "testlimit-only-in-tests",
		Reason: "testlimit sizes test waits for the race detector; a production timeout must not depend on the build",
		Exempt: []string{m("internal/testlimit")},
		Deny:   []string{m("internal/testlimit")},
	}}
}
