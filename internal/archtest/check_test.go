package archtest_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/archtest"
)

const mod = "example.com/app"

func TestCheckDirectDeny(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	graph := archtest.Graph{
		mod + "/internal/application": {mod + "/internal/storage", "fmt"},
		mod + "/internal/storage":     {"database/sql"},
	}
	rules := []archtest.Rule{{
		Name:  "app-no-storage",
		Scope: []string{mod + "/internal/application"},
		Deny:  []string{mod + "/internal/storage"},
	}}

	got := archtest.Check(mod, graph, rules)
	c.Assert(got, qt.DeepEquals, []archtest.Violation{{
		Rule: "app-no-storage", Package: mod + "/internal/application", Import: mod + "/internal/storage",
	}})
}

func TestCheckExemptAndScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	graph := archtest.Graph{
		mod + "/internal/storage":        {"database/sql"},
		mod + "/internal/storage/sqlite": {"database/sql"},
		mod + "/internal/jobs":           {"database/sql"},
		"other.org/lib":                  {"database/sql"},
	}
	rules := []archtest.Rule{{Name: "sql", Exempt: []string{mod + "/internal/storage"}, Deny: []string{"database/sql"}}}

	got := archtest.Check(mod, graph, rules)
	c.Assert(got, qt.HasLen, 1, qt.Commentf("packages outside the module and exempt subtrees are not checked: %v", got))
	c.Assert(got[0].Package, qt.Equals, mod+"/internal/jobs")
}

func TestCheckPrefixMatchesWholePathElements(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	c.Assert(archtest.Matches(mod+"/internal/storage", mod+"/internal/storage"), qt.IsTrue)
	c.Assert(archtest.Matches(mod+"/internal/storage/sqlite", mod+"/internal/storage"), qt.IsTrue)
	c.Assert(archtest.Matches(mod+"/internal/storagex", mod+"/internal/storage"), qt.IsFalse)
}

func TestCheckAllowOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	graph := archtest.Graph{
		mod + "/internal/domain": {"time", "github.com/google/uuid", "github.com/spf13/cobra", mod + "/internal/domain/task", "os"},
	}
	rules := []archtest.Rule{{
		Name:      "pure",
		Scope:     []string{mod + "/internal/domain"},
		AllowOnly: []string{mod + "/internal/domain", "github.com/google/uuid"},
		AllowStd:  true,
		Deny:      []string{"os"},
	}}

	got := archtest.Check(mod, graph, rules)
	c.Assert(imports(got), qt.DeepEquals, []string{"github.com/spf13/cobra", "os"})
}

func TestCheckEmptyAllowOnlyPermitsStandardLibraryOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	graph := archtest.Graph{mod + "/internal/invariant": {"fmt", mod + "/internal/domain"}}
	rules := []archtest.Rule{{Name: "leaf", Scope: []string{mod + "/internal/invariant"}, AllowOnly: []string{}, AllowStd: true}}

	c.Assert(imports(archtest.Check(mod, graph, rules)), qt.DeepEquals, []string{mod + "/internal/domain"})
}

func TestCheckTransitiveReportsShortestChain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	graph := archtest.Graph{
		mod + "/internal/transport/mcp": {mod + "/internal/helpers", mod + "/internal/application"},
		mod + "/internal/helpers":       {mod + "/internal/storage"},
		mod + "/internal/application":   {mod + "/internal/helpers"},
		mod + "/internal/storage":       {"database/sql"},
	}
	rules := []archtest.Rule{{
		Name:       "no-storage",
		Scope:      []string{mod + "/internal/transport"},
		Deny:       []string{mod + "/internal/storage", "database/sql"},
		Transitive: true,
	}}

	got := archtest.Check(mod, graph, rules)
	c.Assert(got, qt.HasLen, 2)
	want := "no-storage: " + mod + "/internal/transport/mcp -> " + mod + "/internal/helpers -> " +
		mod + "/internal/storage -> database/sql"
	c.Assert(got[0].String(), qt.Equals, want)
	c.Assert(got[1].Via, qt.DeepEquals, []string{mod + "/internal/helpers"})
}

func TestCheckTransitiveHandlesCycles(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	graph := archtest.Graph{
		mod + "/a": {mod + "/b"},
		mod + "/b": {mod + "/a", mod + "/secret"},
	}
	rules := []archtest.Rule{{Name: "r", Scope: []string{mod + "/a"}, Deny: []string{mod + "/secret"}, Transitive: true}}

	c.Assert(imports(archtest.Check(mod, graph, rules)), qt.DeepEquals, []string{mod + "/secret"})
}

func TestCheckKeepsOneViolationPerRule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	graph := archtest.Graph{mod + "/internal/jobs": {"os/exec"}}
	rules := []archtest.Rule{
		{Name: "a-exec", Deny: []string{"os/exec"}},
		{Name: "b-exec", Deny: []string{"os/exec"}},
	}

	got := archtest.Check(mod, graph, rules)
	c.Assert(got, qt.HasLen, 2, qt.Commentf("two rules flagging the same import must both be reported: %v", got))
	c.Assert(got[0].Rule, qt.Equals, "a-exec")
	c.Assert(got[1].Rule, qt.Equals, "b-exec")
}

func TestIsStandard(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for path, want := range map[string]bool{
		"fmt": true, "net/http": true, "database/sql": true, "uuid": true,
		"C": false, "github.com/google/uuid": false, "golang.org/x/tools/go/packages": false, mod: false,
	} {
		c.Check(archtest.IsStandard(path), qt.Equals, want, qt.Commentf("%s", path))
	}
}

// TestCheckProperties compares Check with a reference model written
// independently from the implementation, for random graphs and random rules,
// and checks that each reported chain is a real shortest path. It also checks
// two metamorphic properties: the result is sorted and free of duplicates,
// and exempting a package removes exactly the violations reported for it.
func TestCheckProperties(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(t *rapid.T) {
		names := []string{mod + "/a", mod + "/a/b", mod + "/c", mod + "/d", "ext.org/x", "fmt", "os", mod + "/a/_test"}
		subset := func(label string) []string {
			return rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[string]).Draw(t, label)
		}
		graph := archtest.Graph{}
		for _, pkg := range names {
			graph[pkg] = subset("imports of " + pkg)
		}
		var rules []archtest.Rule
		for i := range rapid.IntRange(1, 3).Draw(t, "rule count") {
			r := archtest.Rule{
				Name:   fmt.Sprintf("r%d", i),
				Scope:  subset("scope"),
				Exempt: subset("exempt"),
				// Packages of the module only, whose tests are exempt with them.
				ExemptPackages: rapid.SliceOfDistinct(rapid.SampledFrom(names[:4]), rapid.ID[string]).Draw(t, "exempt packages"),
				Deny:           subset("deny"),
				AllowStd:       rapid.Bool().Draw(t, "allow std"),
				Transitive:     rapid.Bool().Draw(t, "transitive"),
			}
			if rapid.Bool().Draw(t, "has allowlist") {
				r.AllowOnly = subset("allow only")
			}
			rules = append(rules, r)
		}

		got := archtest.Check(mod, graph, rules)

		if !slices.IsSortedFunc(got, compareViolations) {
			t.Fatalf("violations are not sorted: %v", got)
		}
		for i := 1; i < len(got); i++ {
			if compareViolations(got[i-1], got[i]) == 0 {
				t.Fatalf("duplicate violation: %v", got[i])
			}
		}
		if want := referenceCheck(graph, rules); !slices.Equal(keys(got), want) {
			t.Fatalf("Check disagrees with the reference model:\ngot  %v\nwant %v", keys(got), want)
		}
		for _, v := range got {
			checkChain(t, graph, v)
		}

		victim := rapid.SampledFrom(names[:4]).Draw(t, "exempted package")
		exempted := slices.Clone(rules)
		for i := range exempted {
			exempted[i].Exempt = append(slices.Clone(exempted[i].Exempt), victim)
		}
		want := slices.DeleteFunc(slices.Clone(got), func(v archtest.Violation) bool { return archtest.Matches(v.Package, victim) })
		if after := archtest.Check(mod, graph, exempted); !equalViolations(after, want) {
			t.Fatalf("exempting %s: got %v, want %v", victim, after, want)
		}
	})
}

// referenceCheck states the rule semantics directly: a direct import is
// forbidden when denied, or when an allowlist exists and admits neither it
// nor (with AllowStd) the standard library; a transitive rule also forbids
// every denied package reachable from the package that is not a direct import.
func referenceCheck(graph archtest.Graph, rules []archtest.Rule) []string {
	var out []string
	for pkg := range graph {
		if !under(pkg, []string{mod}) {
			continue
		}
		for i := range rules {
			r := &rules[i]
			if (len(r.Scope) > 0 && !under(pkg, r.Scope)) || under(pkg, r.Exempt) ||
				slices.Contains(r.ExemptPackages, strings.TrimSuffix(pkg, "/_test")) {
				continue
			}
			out = append(out, referenceViolations(graph, pkg, r)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func referenceViolations(graph archtest.Graph, pkg string, r *archtest.Rule) []string {
	var out []string
	direct := graph[pkg]
	for _, imp := range direct {
		allowed := r.AllowOnly == nil || under(imp, r.AllowOnly) || (r.AllowStd && archtest.IsStandard(imp))
		if under(imp, r.Deny) || !allowed {
			out = append(out, r.Name+" "+pkg+" "+imp)
		}
	}
	if !r.Transitive {
		return out
	}
	for node := range distances(graph, pkg) {
		if node != pkg && !slices.Contains(direct, node) && under(node, r.Deny) {
			out = append(out, r.Name+" "+pkg+" "+node)
		}
	}
	return out
}

// under reports whether path equals one of prefixes or lies below it.
func under(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// distances returns the breadth-first distance from start to every reachable node.
func distances(graph archtest.Graph, start string) map[string]int {
	dist := map[string]int{start: 0}
	queue := []string{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range graph[cur] {
			if _, ok := dist[next]; !ok {
				dist[next] = dist[cur] + 1
				queue = append(queue, next)
			}
		}
	}
	return dist
}

// checkChain verifies that a violation's chain is a path in the graph and,
// for a transitive violation, a shortest one.
func checkChain(t *rapid.T, graph archtest.Graph, v archtest.Violation) {
	steps := append(append([]string{v.Package}, v.Via...), v.Import)
	for i := 1; i < len(steps); i++ {
		if !slices.Contains(graph[steps[i-1]], steps[i]) {
			t.Fatalf("chain of %v uses a missing edge %s -> %s", v, steps[i-1], steps[i])
		}
	}
	if len(v.Via) > 0 && distances(graph, v.Package)[v.Import] != len(steps)-1 {
		t.Fatalf("chain of %v is not a shortest path", v)
	}
}

func keys(vs []archtest.Violation) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Rule+" "+v.Package+" "+v.Import)
	}
	return out
}

func compareViolations(a, b archtest.Violation) int {
	return strings.Compare(a.Rule+"\x00"+a.Package+"\x00"+a.Import, b.Rule+"\x00"+b.Package+"\x00"+b.Import)
}

func equalViolations(a, b []archtest.Violation) bool {
	return slices.EqualFunc(a, b, func(x, y archtest.Violation) bool { return x.String() == y.String() })
}

func imports(vs []archtest.Violation) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Import)
	}
	slices.Sort(out)
	return out
}

// TestRulesKeepInferenceOnTheKeyRouter checks, on a synthetic graph of
// the module, the two rules that keep key choice in internal/keyrouting:
// an inference adapter may use the router but not reach storage, the
// secret store or the wiring, directly or through a helper of its own;
// and the router itself stays pure.
func TestRulesKeepInferenceOnTheKeyRouter(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p := func(rel string) string { return archtest.Module + "/internal/" + rel }
	cmd := func(rel string) string { return archtest.Module + "/cmd/" + rel }
	graph := archtest.Graph{
		p("ai/provider/viaapp"):  {p("application"), p("domain")},
		p("connectors/llm"):      {p("storage/sqlite"), p("domain")},
		p("transport/local"):     {p("application"), p("domain")},
		p("application"):         {p("domain"), p("keyrouting")},
		p("ai/provider/claude"):  {p("keyrouting"), p("domain"), "net/http"},
		p("ai/provider/rogue"):   {p("ai/cache")},
		p("ai/cache"):            {p("storage/sqlite")},
		p("ai/provider/secrets"): {p("secrets")},
		p("ai/provider/wired"):   {p("core")},
		p("keyrouting"):          {p("domain"), "context", "github.com/go-extras/errx"},
		p("keyrouting/cache"):    {p("storage/sqlite"), "os"},
		p("storage/sqlite"):      {"database/sql"},
		p("core"):                {p("storage/sqlite")},
		p("secrets"):             {},
		p("domain"):              {"errors"},
		p("ai/provider/mirror"):  {p("keyrouting"), "reflect", "text/template"},
		p("ai/provider/page"):    {p("keyrouting"), "html/template"},
		p("ai/provider/render"):  {p("platform/render")},
		p("platform/render"):     {"text/template"},
		"text/template":          {"reflect"},
		cmd("keytool"):           {p("storage/sqlite")},
		cmd("taskline"):          {p("core"), p("storage/sqlite")},
	}
	got := map[string][]string{}
	for _, v := range archtest.Check(archtest.Module, graph, archtest.Rules()) {
		switch v.Rule {
		case "inference-keys-through-keyrouting", "keyrouting-is-pure", "credentials-stay-in-the-core",
			"inference-adapters-do-not-reflect", "inference-adapters-use-no-templates":
			got[v.Rule] = append(got[v.Rule], v.String())
		}
	}
	c.Assert(got["inference-adapters-do-not-reflect"], qt.DeepEquals, []string{
		"inference-adapters-do-not-reflect: " + p("ai/provider/mirror") + " -> reflect",
	}, qt.Commentf("reflect counts only when imported directly"))
	const templates = "inference-adapters-use-no-templates: "
	c.Assert(got["inference-adapters-use-no-templates"], qt.DeepEquals, []string{
		templates + p("ai/provider/mirror") + " -> text/template",
		templates + p("ai/provider/page") + " -> html/template",
		templates + p("ai/provider/render") + " -> " + p("platform/render") + " -> text/template",
	}, qt.Commentf("a template counts through a helper too"))
	const inference = "inference-keys-through-keyrouting: "
	c.Assert(got["inference-keys-through-keyrouting"], qt.DeepEquals, []string{
		inference + p("ai/cache") + " -> " + p("storage/sqlite") + " -> database/sql",
		inference + p("ai/cache") + " -> " + p("storage/sqlite"),
		inference + p("ai/provider/rogue") + " -> " + p("ai/cache") + " -> " + p("storage/sqlite") + " -> database/sql",
		inference + p("ai/provider/rogue") + " -> " + p("ai/cache") + " -> " + p("storage/sqlite"),
		inference + p("ai/provider/secrets") + " -> " + p("secrets"),
		inference + p("ai/provider/viaapp") + " -> " + p("application"),
		inference + p("ai/provider/wired") + " -> " + p("core") + " -> " + p("storage/sqlite") + " -> database/sql",
		inference + p("ai/provider/wired") + " -> " + p("core"),
		inference + p("ai/provider/wired") + " -> " + p("core") + " -> " + p("storage/sqlite"),
	}, qt.Commentf("the adapter that takes only the router's grant is not reported"))
	c.Assert(got["keyrouting-is-pure"], qt.DeepEquals, []string{
		"keyrouting-is-pure: " + p("keyrouting/cache") + " -> " + p("storage/sqlite"),
		"keyrouting-is-pure: " + p("keyrouting/cache") + " -> os",
	})
	const core = "credentials-stay-in-the-core: "
	c.Assert(got["credentials-stay-in-the-core"], qt.DeepEquals, []string{
		core + cmd("keytool") + " -> " + p("storage/sqlite") + " -> database/sql",
		core + cmd("keytool") + " -> " + p("storage/sqlite"),
		core + p("ai/cache") + " -> " + p("storage/sqlite") + " -> database/sql",
		core + p("ai/cache") + " -> " + p("storage/sqlite"),
		core + p("ai/provider/rogue") + " -> " + p("ai/cache") + " -> " + p("storage/sqlite") + " -> database/sql",
		core + p("ai/provider/rogue") + " -> " + p("ai/cache") + " -> " + p("storage/sqlite"),
		core + p("ai/provider/secrets") + " -> " + p("secrets"),
		core + p("ai/provider/wired") + " -> " + p("core") + " -> " + p("storage/sqlite") + " -> database/sql",
		core + p("ai/provider/wired") + " -> " + p("core"),
		core + p("ai/provider/wired") + " -> " + p("core") + " -> " + p("storage/sqlite"),
		core + p("connectors/llm") + " -> " + p("storage/sqlite") + " -> database/sql",
		core + p("connectors/llm") + " -> " + p("storage/sqlite"),
	}, qt.Commentf("a connector outside internal/ai and a command other than cmd/taskline are caught too; "+
		"the transport that uses the command layer is not"))
}

// TestSecretStoreExemptsOnlyItsOwnTests checks, on a synthetic graph of
// the module, that credentials-stay-in-the-core lets the secret store's
// own tests import it, and still reports a package below it, another
// internal package and that package's tests.
func TestSecretStoreExemptsOnlyItsOwnTests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p := func(rel string) string { return archtest.Module + "/internal/" + rel }
	graph := archtest.Graph{
		p("secrets"):                {"context"},
		p("secrets/_test"):          {p("secrets"), "testing"},
		p("secrets/keyring"):        {p("secrets")},
		p("connectors/token"):       {p("secrets")},
		p("connectors/token/_test"): {p("secrets"), "testing"},
	}
	var got []string
	for _, v := range archtest.Check(archtest.Module, graph, archtest.Rules()) {
		if v.Rule == "credentials-stay-in-the-core" {
			got = append(got, v.String())
		}
	}
	const core = "credentials-stay-in-the-core: "
	c.Assert(got, qt.DeepEquals, []string{
		core + p("connectors/token") + " -> " + p("secrets"),
		core + p("connectors/token/_test") + " -> " + p("secrets"),
		core + p("secrets/keyring") + " -> " + p("secrets"),
	})
}

// TestChannelRules checks the channel rules on synthetic graphs: a router
// that reaches the store or the file system is reported, and so are an
// adapter that reaches the command layer through the runner, and an
// adapter or the runner that makes a message by calling a decision; the
// command layer and the router's own tests are not.
func TestChannelRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := func(rel string) string { return archtest.Module + "/internal/" + rel }
	decision := func(name string) string { return p("channelrouting") + "." + name }

	graph := archtest.Graph{
		p("channelrouting"):       {p("domain"), "crypto/hmac", "github.com/go-extras/errx"},
		p("channelrouting/cache"): {p("storage/sqlite"), "os"},
		p("channelrouting/_test"): {p("channelrouting"), p("domain"), "pgregory.net/rapid"},
		p("channels"):             {p("channelrouting"), p("domain")},
		p("channels/runner"):      {p("application"), p("channels"), p("domain")},
		p("channels/telegram"):    {p("channels"), p("channelrouting"), p("domain"), "net/http"},
		p("channels/telegram/x"):  {p("channels/runner")},
		p("application"):          {p("domain"), p("channelrouting")},
		p("storage/sqlite"):       {"database/sql"},
		p("domain"):               {"errors"},
	}
	got := map[string][]string{}
	for _, v := range archtest.Check(archtest.Module, graph, archtest.ForTests(archtest.Rules())) {
		if v.Rule == "channelrouting-is-pure" || v.Rule == "channel-adapters-only-carry" {
			got[v.Rule] = append(got[v.Rule], v.String())
		}
	}
	c.Assert(got["channelrouting-is-pure"], qt.DeepEquals, []string{
		"channelrouting-is-pure: " + p("channelrouting/cache") + " -> " + p("storage/sqlite"),
		"channelrouting-is-pure: " + p("channelrouting/cache") + " -> os",
	})
	c.Assert(got["channel-adapters-only-carry"], qt.DeepEquals, []string{
		"channel-adapters-only-carry: " + p("channels/telegram/x") + " -> " + p("channels/runner") + " -> " + p("application"),
	}, qt.Commentf("an adapter uses the ports; through the runner it would reach the command layer"))

	uses := archtest.Uses{
		p("application"):             {decision("Reminder"), decision("DecideDigest"), decision("Captured")},
		p("channelrouting/_test"):    {decision("Reminder"), decision("Test")},
		p("channels"):                {decision("Answered"), decision("Seal"), decision("Open")},
		p("channels/telegram"):       {decision("Test")},
		p("channels/telegram/_test"): {decision("Paired")},
		p("transport/local"):         {decision("Opened")},
	}
	var calls []string
	for _, v := range archtest.CheckFuncs(archtest.Module, uses, archtest.FuncRules()) {
		calls = append(calls, v.String())
	}
	const rule = "channel-messages-from-one-read: "
	c.Assert(calls, qt.DeepEquals, []string{
		rule + p("channels") + " -> " + decision("Answered"),
		rule + p("channels/telegram") + " -> " + decision("Test"),
		rule + p("transport/local") + " -> " + decision("Opened"),
	}, qt.Commentf("sealing and opening a reference is the runtime's, which holds the key"))
}

// TestEveryChannelDecisionIsRuled reads the source of
// internal/channelrouting and requires each exported function that
// returns a decision or a message to be named by the call rule, so a new
// way to make a message cannot be added without restricting who calls it.
func TestEveryChannelDecisionIsRuled(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var ruled []string
	for _, r := range archtest.FuncRules() {
		if r.Name == "channel-messages-from-one-read" {
			ruled = r.Funcs
		}
	}
	names, err := filepath.Glob("../channelrouting/*.go")
	c.Assert(err, qt.IsNil)
	var makers []string
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		c.Assert(err, qt.IsNil)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.IsExported() && makesMessage(fn) {
				makers = append(makers, archtest.Module+"/internal/channelrouting."+fn.Name.Name)
			}
		}
	}
	slices.Sort(makers)
	want := slices.Clone(ruled)
	slices.Sort(want)
	c.Assert(len(makers) >= 7, qt.IsTrue, qt.Commentf("the parser found %v", makers))
	c.Assert(makers, qt.DeepEquals, want)
}

// makesMessage reports whether a function of internal/channelrouting
// returns a decision or a message.
func makesMessage(fn *ast.FuncDecl) bool {
	if fn.Type.Results == nil {
		return false
	}
	for _, res := range fn.Type.Results.List {
		if id, ok := res.Type.(*ast.Ident); ok && slices.Contains([]string{"Decision", "DigestDecision", "Message"}, id.Name) {
			return true
		}
	}
	return false
}

// TestCredentialMethodRule checks the method rules on a synthetic set of
// calls: an adapter that declares its own port with a credential method,
// or holds a read transaction, is reported, and so is one that redeems a
// grant; the command layer, the store and their tests are not, nor the
// core's wiring and the router's tests that redeem, and a package that
// only declares a method calls nothing.
func TestCredentialMethodRule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := func(rel string) string { return archtest.Module + "/internal/" + rel }
	calls := archtest.Calls{
		p("ai/provider/viaport"):   {"Complete", "CredentialEligibilities"},
		p("connectors/llm"):        {"CredentialEligibilities"},
		p("application"):           {"CredentialEligibilities", "View"},
		p("application/_test"):     {"CredentialEligibilities"},
		p("storage/sqlite"):        {"CredentialEligibilities"},
		p("storage/sqlite/_test"):  {"CredentialEligibilities"},
		p("transport/local"):       {"RouteTasks"},
		"example.com/other/module": {"CredentialEligibilities", "Redeem"},
		p("ai/provider/dispatch"):  {"Complete", "Redeem"},
		p("application/_test"):     {"CredentialEligibilities", "Redeem"},
		p("core"):                  {"Redeem"},
		p("keyrouting/_test"):      {"Redeem"},
	}
	var got []string
	for _, v := range archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules()) {
		got = append(got, v.String())
	}
	const rule, redeem = "credential-records-through-the-router: ", "grants-redeemed-by-the-core: "
	c.Assert(got, qt.DeepEquals, []string{
		rule + p("ai/provider/viaport") + " -> CredentialEligibilities",
		rule + p("connectors/llm") + " -> CredentialEligibilities",
		redeem + p("ai/provider/dispatch") + " -> Redeem",
		redeem + p("application/_test") + " -> Redeem",
	})
}

// TestFuncRules checks the function rules on a synthetic set of uses: a
// forging adapter and a connector that call the router's decisions or
// build credential records are reported, and so is a package whose path
// only begins like the router's, the router's own code that builds a
// record and a test of another package that restores one; the command
// layer, the store and the router's tests are not. A connector and a
// command that build a service are reported; the core, cmd/taskline and
// the tests of any package are not.
func TestFuncRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := func(rel string) string { return archtest.Module + "/internal/" + rel }
	router := func(name string) string { return p("keyrouting") + "." + name }
	dom := func(name string) string { return p("domain") + "." + name }
	create, restore := dom("CreateCredentialEligibility"), dom("RestoreCredentialEligibility")
	newService := p("application") + ".New"
	newKey := p("ai/inference") + ".NewKey"
	cmd := func(rel string) string { return archtest.Module + "/cmd/" + rel }
	uses := archtest.Uses{
		p("connectors/liar"):       {newService},
		cmd("keytool"):             {newService},
		cmd("taskline"):            {newService},
		cmd("taskline/_test"):      {newService},
		p("core"):                  {newService},
		p("core/_test"):            {newService},
		p("storage/sqlite/_test"):  {newService},
		p("ai/provider/forger"):    {create, router("Decide")},
		p("connectors/scan"):       {router("SelectAcquisition"), router("SelectProfile")},
		p("application"):           {router("Decide"), router("SelectAcquisition")},
		p("application/_test"):     {create},
		p("storage/sqlite"):        {restore},
		p("domain/_test"):          {create, restore},
		p("keyrouting"):            {create, router("SelectProfile")},
		p("keyrouting/_test"):      {create, router("Decide"), router("SelectProfile")},
		p("keyroutingx"):           {router("Decide")},
		p("transport/local/_test"): {restore},
		"example.com/other/module": {router("Decide")},
		p("connectors/llm"):        {newKey},
		p("core/dispatch"):         {newKey},
		p("ai/inference/openai"):   {newKey},
	}
	var got []string
	for _, v := range archtest.CheckFuncs(archtest.Module, uses, archtest.FuncRules()) {
		got = append(got, v.String())
	}
	c.Assert(got, qt.DeepEquals, []string{
		"acquisition-decisions-from-one-read: " + p("connectors/scan") + " -> " + router("SelectAcquisition"),
		"acquisition-state-from-the-store: " + p("connectors/scan") + " -> " + router("SelectProfile"),
		"credential-records-built-by-the-store: " + p("ai/provider/forger") + " -> " + create,
		"credential-records-built-by-the-store: " + p("keyrouting") + " -> " + create,
		"credential-records-built-by-the-store: " + p("transport/local/_test") + " -> " + restore,
		"inference-keys-built-by-the-core: " + p("connectors/llm") + " -> " + newKey,
		"key-decisions-from-one-read: " + p("ai/provider/forger") + " -> " + router("Decide"),
		"key-decisions-from-one-read: " + p("keyroutingx") + " -> " + router("Decide"),
		"services-built-by-the-core: " + cmd("keytool") + " -> " + newService,
		"services-built-by-the-core: " + p("connectors/liar") + " -> " + newService,
	})
}

// Only the collector reads a source outside the test suites, and only a
// package that also asks acquisition routing for the profile; an adapter
// that reads another adapter is refused like any other reader.
func TestSourceReadMethodRule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := func(rel string) string { return archtest.Module + "/internal/" + rel }
	calls := archtest.Calls{
		p("connectors/collector"):                   {"Acquire", "RouteAcquisition"},
		p("connectors/collector/_test"):             {"Scan"},
		p("connectors/contract/contracttest"):       {"Acquire"},
		p("connectors/contract/contracttest/_test"): {"Acquire"},
		p("connectors/fake/_test"):                  {"Acquire"},
		p("connectors/github"):                      {"Acquire"},
		p("connectors/github/_test"):                {"Acquire"},
		p("application/_test"):                      {"Acquire", "RouteAcquisition"},
		p("core"):                                   {"RouteAcquisition"},
	}
	var got []string
	for _, v := range archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules()) {
		got = append(got, v.String())
	}
	const rule = "sources-read-by-the-collector: "
	c.Assert(got, qt.DeepEquals, []string{
		rule + p("application/_test") + " -> Acquire",
		rule + p("connectors/github") + " -> Acquire",
	})

	// The collector without the routing decision is refused.
	calls[p("connectors/collector")] = []string{"Acquire"}
	got = got[:0]
	for _, v := range archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules()) {
		got = append(got, v.String())
	}
	c.Assert(got, qt.Contains, rule+p("connectors/collector")+" -> Acquire without RouteAcquisition")
}
