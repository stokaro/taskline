package archtest_test

import (
	"fmt"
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
		names := []string{mod + "/a", mod + "/a/b", mod + "/c", mod + "/d", "ext.org/x", "fmt", "os"}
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
				Name:       fmt.Sprintf("r%d", i),
				Scope:      subset("scope"),
				Exempt:     subset("exempt"),
				Deny:       subset("deny"),
				AllowStd:   rapid.Bool().Draw(t, "allow std"),
				Transitive: rapid.Bool().Draw(t, "transitive"),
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
			if (len(r.Scope) > 0 && !under(pkg, r.Scope)) || under(pkg, r.Exempt) {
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
	}
	got := map[string][]string{}
	for _, v := range archtest.Check(archtest.Module, graph, archtest.Rules()) {
		switch v.Rule {
		case "inference-keys-through-keyrouting", "keyrouting-is-pure", "credentials-stay-in-the-core":
			got[v.Rule] = append(got[v.Rule], v.String())
		}
	}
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
	}, qt.Commentf("a connector outside internal/ai is caught too; the transport that uses the command layer is not"))
}

// TestCredentialMethodRule checks the method rule on a synthetic set of
// calls: an adapter that declares its own port with the method, or holds
// a read transaction, is reported; the command layer, the store and their
// tests are not, and a package that only declares the method calls
// nothing.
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
		"example.com/other/module": {"CredentialEligibilities"},
	}
	var got []string
	for _, v := range archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules()) {
		got = append(got, v.String())
	}
	const rule = "credential-records-through-the-router: "
	c.Assert(got, qt.DeepEquals, []string{
		rule + p("ai/provider/viaport") + " -> CredentialEligibilities",
		rule + p("connectors/llm") + " -> CredentialEligibilities",
	})
}
