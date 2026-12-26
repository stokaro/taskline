package archtest

import "slices"

// Module is the import path of the Taskline Go module.
const Module = "github.com/stokaro/taskline"

// Import paths named by more than one rule.
const (
	pkgSQL    = "database/sql"
	pkgSQLite = "modernc.org/sqlite"
	pkgExec   = "os/exec"
	pkgUnsafe = "unsafe"
	pkgErrx   = "github.com/go-extras/errx"
)

// impure returns the imports a pure package may not have: a database, the
// network, the file system, processes, system calls, unsafe memory and the
// global logger.
func impure() []string {
	return []string{pkgSQL, "net", "os", pkgExec, "syscall", pkgUnsafe, "log"}
}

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
	return append([]Rule{
		{
			Name:      "domain-is-pure",
			Reason:    "domain rules must be deterministic and testable without I/O",
			Scope:     []string{m("internal/domain")},
			AllowOnly: []string{m("internal/domain"), m("internal/invariant"), pkgErrx},
			AllowStd:  true,
			Deny:      impure(),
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
			Deny:   []string{"C", "runtime/cgo", pkgUnsafe},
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
	}, slices.Concat(keyRoutingRules(), channelRules(), connectorRules())...)
}

// channelRules keep the choice of what leaves through a notification
// channel in internal/channelrouting (docs/security-and-policy.md §1): the
// router stays pure, so property tests check it without a store, an
// adapter only carries what it is handed, and [FuncRules] keeps the
// router's decisions in the command layer.
func channelRules() []Rule {
	return []Rule{
		{
			Name: "channelrouting-is-pure",
			Reason: "channel routing decides only from the channel, the task and the origins it is given, so property " +
				"tests check it without a store, and it builds every message a channel sends",
			Scope:     []string{m("internal/channelrouting")},
			AllowOnly: []string{m("internal/channelrouting"), m("internal/domain"), m("internal/invariant"), pkgErrx},
			AllowStd:  true,
			Deny:      impure(),
		},
		{
			Name: "channel-adapters-only-carry",
			Reason: "a channel adapter takes its credentials and its messages as arguments of each call; it reaches " +
				"neither the command layer nor the store, the secret store or the core's wiring, so it cannot read a " +
				"task or a secret it was not handed",
			Scope: []string{m("internal/channels/telegram")},
			Deny: []string{
				m("internal/application"), m("internal/storage"), m("internal/secrets"), m("internal/core"), pkgSQL, pkgSQLite,
			},
			Transitive: true,
		},
	}
}

// connectorRules keep the connector contract (docs/connectors-and-agents.md
// §2) a set of rules without state: what an adapter must return, how a
// page is checked and deduplicated and how the position moves are decided
// from values alone, so the collector, the contract test suite and the
// property tests all run the same code. [MethodRules] keeps the reading
// of a source inside the connector packages.
func connectorRules() []Rule {
	return []Rule{{
		Name: "connector-contract-is-pure",
		Reason: "the connector contract decides only from the values it is given, so the collector, the contract " +
			"suite and the property tests share its rules without a store, a network or a clock",
		Scope:     []string{m("internal/connectors/contract")},
		Exempt:    []string{m("internal/connectors/contract/contracttest")},
		AllowOnly: []string{m("internal/connectors/contract"), m("internal/domain"), m("internal/invariant"), pkgErrx},
		AllowStd:  true,
		Deny:      []string{pkgSQL, "net/http", "os", pkgExec, "syscall", pkgUnsafe},
	}, {
		Name: "source-schedule-is-pure",
		Reason: "when a scan is due, how missed slots coalesce and how retries back off are decided from values " +
			"alone, so the scheduler, the store and the property tests share the rules without a clock",
		Scope:     []string{m("internal/connectors/schedule")},
		AllowOnly: []string{m("internal/connectors/schedule")},
		AllowStd:  true,
		Deny:      impure(),
	}}
}

// keyRoutingRules keep the choice of an inference credential in
// internal/keyrouting (docs/security-and-policy.md §1): the router stays
// pure, an inference adapter reaches neither the command layer nor
// storage, reflects on nothing and executes no template, and no package
// outside the core reaches the store or the secret store. [MethodRules]
// and [FuncRules] keep the credential records and the router's decisions
// in the command layer, the store and the core.
func keyRoutingRules() []Rule {
	return []Rule{
		{
			Name: "keyrouting-is-pure",
			Reason: "key and acquisition routing decide only from the records and origins they are given or read " +
				"through their own ports, so property tests check them without a store",
			Scope:     []string{m("internal/keyrouting")},
			AllowOnly: []string{m("internal/keyrouting"), m("internal/domain"), m("internal/invariant"), pkgErrx},
			AllowStd:  true,
			Deny:      impure(),
		},
		{
			Name: "inference-keys-through-keyrouting",
			Reason: "an inference adapter uses only the credential of a grant the key router built; it never reads " +
				"credentials or secrets from the command layer, storage, the secret store or the core's wiring",
			Scope: []string{m("internal/ai")},
			Deny: []string{
				m("internal/application"), m("internal/storage"), m("internal/secrets"), m("internal/core"), pkgSQL, pkgSQLite,
			},
			Transitive: true,
		},
		{
			Name: "inference-adapters-do-not-reflect",
			Reason: "reflection could read the unexported fields of a grant or a redeemed credential, or call Redeem " +
				"by name, out of reach of the method rule; an inference adapter uses only the methods of the values it " +
				"holds. Only direct imports count, since fmt and most of the standard library import reflect",
			Scope: []string{m("internal/ai")},
			Deny:  []string{"reflect"},
		},
		{
			Name: "inference-adapters-use-no-templates",
			Reason: "a template calls methods by name, so {{.Grant.Redeem .Notes}} would redeem a grant out of reach of " +
				"the method rule, also through a helper package that executes a template it is handed; nothing an " +
				"adapter needs, the router, net/http and encoding/json included, imports one",
			Scope:      []string{m("internal/ai")},
			Deny:       []string{"text/template", "html/template"},
			Transitive: true,
		},
		{
			Name: "credentials-stay-in-the-core",
			Reason: "only the core's wiring, the store, the command layer and the router hold credential records or " +
				"secrets, so a package elsewhere, such as a connector or another command, cannot pick a key around the router",
			Scope: []string{m("internal"), m("cmd")},
			Exempt: []string{
				m("internal/keyrouting"), m("internal/storage"), m("internal/core"), m("internal/application"), m("cmd/taskline"),
			},
			// The secret store's own tests import it. A package below it
			// is not exempt: it would be one more holder of secrets.
			ExemptPackages: []string{m("internal/secrets")},
			Deny:           []string{m("internal/storage"), m("internal/secrets"), m("internal/core"), pkgSQL, pkgSQLite},
			Transitive:     true,
		},
	}
}

// MethodRules returns the rules on method calls. The credential
// eligibilities are read only by the command layer, which routes them
// through internal/keyrouting in the same transaction as the notes'
// origins (application.Service.RouteTasks), and by the store that
// implements the read. A package that holds a store or a read transaction
// for another reason, or declares an interface with the method, still
// cannot list the keys.
//
// A grant is redeemed only by the core's wiring, where secret resolution
// (P1-14, P1-15) takes the grant and the notes a dispatch sends. The rule
// names the method alone, so a package cannot redeem through an
// interface of its own either. The router's package and its tests are
// allowed as well.
//
// A source is read only by the collector, which calls an adapter with the
// profile that acquisition routing granted, by the contract suite that
// tests adapters and by the fake adapter's own tests. The collector must
// also ask for the routing decision; the two test packages read fixtures
// without a store and are exempt. A new adapter that wraps another, or a
// new reader of a source, is a reviewed change to this rule.
func MethodRules() []MethodRule {
	return []MethodRule{
		{
			Name: "credential-records-through-the-router",
			Reason: "the credentials of a workspace reach an inference call only as a grant of internal/keyrouting, " +
				"decided from one read with the notes' origins",
			Method:  "CredentialEligibilities",
			AllowIn: []string{m("internal/application"), m("internal/storage")},
		},
		{
			Name: "sources-read-by-the-collector",
			Reason: "an adapter reads a source, and an installed CLI runs a model to do it; only the collector calls " +
				"one, after acquisition routing selected the access profile (application.Service.RouteAcquisition), " +
				"so no command, transport, inference adapter or other adapter reaches a source around that decision",
			Method: "Acquire",
			AllowIn: []string{
				m("internal/connectors/collector"), m("internal/connectors/contract/contracttest"), m("internal/connectors/fake"),
				m("internal/connectors/github/_test"),
			},
			Requires: "RouteAcquisition",
			RequiresExempt: []string{
				m("internal/connectors/contract/contracttest"), m("internal/connectors/fake"), m("internal/connectors/github/_test"),
			},
		},
		{
			Name: "channel-updates-from-the-runner",
			Reason: "ReceiveChannelUpdate runs commands as the owner of a channel and trusts that the update came from " +
				"the channel's adapter and that its reference was opened with the channel's key; only the channel runner " +
				"hands it one",
			Method:  "ReceiveChannelUpdate",
			AllowIn: []string{m("internal/application"), m("internal/channels/runner"), m("internal/storage/sqlite/_test")},
		},
		{
			Name: "channel-deliveries-sent-by-the-runner",
			Reason: "a claimed delivery is marked attempted and must be sent and finished; only the channel runner, " +
				"which holds the adapters and the secrets, claims and finishes one",
			Method:  "ClaimChannelDelivery",
			AllowIn: []string{m("internal/application"), m("internal/channels/runner")},
		},
		{
			Name: "grants-redeemed-by-the-core",
			Reason: "redeeming a grant yields the credential a dispatch uses; only the core's wiring redeems, with the " +
				"notes the dispatch sends, before it resolves the secret",
			Method:  "Redeem",
			AllowIn: []string{m("internal/core"), m("internal/keyrouting")},
		},
	}
}

// FuncRules returns the rules on function uses. The router's decisions
// trust the candidates, the sources and the origins they are given, and a
// credential record built in memory can carry any scope, so only the
// command layer, which reads them from the store in one read transaction,
// calls the decisions, and only the domain, the command layer and the
// store build credential records. The router's package and its tests are
// allowed as well; its tests build candidates of their own.
//
// The decisions of internal/channelrouting trust their inputs in the same
// way, and they alone make the messages a channel adapter sends, so only
// the command layer calls them, after it read the channel, the task and
// its origins in one transaction.
//
// An inference key is built only by the core's wiring, from the secret of
// the credential a grant redeemed to, and by the inference packages
// themselves, whose live probe takes a key from its configuration. The
// adapters refuse a call without a key before they send a byte, so a
// package that cannot build one cannot send note content to a model. A
// rule on the adapters' method would name Complete, which the command
// layer calls on tasks, so the key is the gate.
//
// The command layer in turn trusts its store, so only the core's wiring
// and the command that starts it build a service: a package that built
// one over a store of its own could report a personal task as Acme's and
// be granted Acme's key. Tests build services over test stores.
func FuncRules() []FuncRule {
	router := func(name string) string { return m("internal/keyrouting") + "." + name }
	dom := func(name string) string { return m("internal/domain") + "." + name }
	channel := func(name string) string { return m("internal/channelrouting") + "." + name }
	return []FuncRule{
		{
			Name: "channel-messages-from-one-read",
			Reason: "a channel decision trusts the channel, the task and the origins it is given, and only it makes a " +
				"message an adapter sends; only the command layer reads all three in one transaction",
			Funcs: []string{
				channel("Reminder"), channel("DecideDigest"), channel("Captured"), channel("Opened"), channel("Answered"),
				channel("Paired"), channel("Test"),
			},
			AllowIn: []string{m("internal/application"), m("internal/channelrouting")},
			// An adapter's and the runner's tests need a message to
			// carry, and a test node is no part of the product.
			AllowTests: true,
		},
		{
			Name: "services-built-by-the-core",
			Reason: "the command layer routes keys and sources from what its store reports; only the core's wiring, " +
				"which opens the store, builds a service",
			Funcs:      []string{m("internal/application") + ".New"},
			AllowIn:    []string{m("internal/core"), m("cmd/taskline")},
			AllowTests: true,
		},
		{
			Name: "key-decisions-from-one-read",
			Reason: "Decide trusts the candidates and the notes' origins it is given; only the command layer reads both " +
				"in one read transaction (Service.RouteTasks)",
			Funcs:   []string{router("Decide")},
			AllowIn: []string{m("internal/application"), m("internal/keyrouting")},
		},
		{
			Name: "acquisition-decisions-from-one-read",
			Reason: "SelectAcquisition trusts the origins of the content it is given; only the command layer reads them " +
				"with the sources in one read transaction (Service.RouteAcquisition)",
			Funcs:   []string{router("SelectAcquisition")},
			AllowIn: []string{m("internal/application"), m("internal/keyrouting")},
		},
		{
			Name: "acquisition-state-from-the-store",
			Reason: "SelectProfile trusts the connection, the profiles and the settings it is given; only " +
				"SelectAcquisition, which reads them, calls it",
			Funcs:   []string{router("SelectProfile")},
			AllowIn: []string{m("internal/keyrouting")},
		},
		{
			Name: "credential-records-built-by-the-store",
			Reason: "a credential record built anywhere else could carry any scope and be routed as a candidate; " +
				"only the domain, the command layer and the store build them",
			Funcs:   []string{dom("CreateCredentialEligibility"), dom("RestoreCredentialEligibility")},
			AllowIn: []string{m("internal/domain"), m("internal/application"), m("internal/storage"), m("internal/keyrouting/_test")},
		},
		{
			Name: "inference-keys-built-by-the-core",
			Reason: "an inference key is the secret of a redeemed grant's credential; only the core's wiring reads it " +
				"from the secret store, so an adapter, which refuses a call without a key before it sends anything, " +
				"reaches a model only through key routing",
			Funcs:      []string{m("internal/ai/inference") + ".NewKey"},
			AllowIn:    []string{m("internal/core"), m("internal/ai/inference")},
			AllowTests: true,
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
