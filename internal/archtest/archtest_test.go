package archtest_test

import (
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"golang.org/x/tools/go/packages"

	"github.com/stokaro/taskline/internal/archtest"
)

// buildConfigs are the build configurations whose package graphs must obey
// the rules: Linux CI, the shipped darwin helper with cgo, and the darwin
// cross-check build that CI type-checks without cgo (ADR 0001).
var buildConfigs = []struct {
	name  string
	env   []string
	flags []string
}{
	{name: "linux", env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0"}},
	{name: "darwin-cgo", env: []string{"GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=1"}},
	{name: "darwin-crosscheck", env: []string{"GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=0"}, flags: []string{"-tags=crosscheck"}},
}

// TestModuleObeysDependencyRules checks the product graph of every build
// configuration against every rule, and separately the graph that includes
// test files, where the test libraries are allowed as well and the
// product-only rules do not apply.
func TestModuleObeysDependencyRules(t *testing.T) {
	t.Parallel()

	for _, bc := range buildConfigs {
		for _, tests := range []bool{false, true} {
			name, rules := bc.name, slices.Concat(archtest.Rules(), archtest.ProductRules())
			if tests {
				name, rules = bc.name+"-tests", archtest.ForTests(archtest.Rules())
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				c := qt.New(t)

				graph := loadGraph(c, "", archtest.Module, bc.env, bc.flags, tests)
				for _, v := range archtest.Check(archtest.Module, graph, rules) {
					c.Errorf("%s", v)
				}
			})
		}
	}
}

// TestModuleObeysMethodRules checks every package of the module, with its
// tests, against the method rules. It type-checks the module, so it sees
// a call through any type, an interface a package declares for itself
// included. A loader that saw no call would pass falsely, so it also
// requires the calls the command layer and the store make.
func TestModuleObeysMethodRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	calls := loadCalls(c, archtest.Module)
	for _, v := range archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules()) {
		c.Errorf("%s", v)
	}
	for _, pkg := range []string{"/internal/application", "/internal/storage/sqlite/_test"} {
		c.Assert(slices.Contains(calls[archtest.Module+pkg], "CredentialEligibilities"), qt.IsTrue,
			qt.Commentf("the loader sees no call of CredentialEligibilities in %s", pkg))
	}
}

// loadCalls loads every package of module with its tests and returns the
// methods each graph node ([graphNode]) calls or takes as a method value.
func loadCalls(c *qt.C, module string) archtest.Calls {
	c.Helper()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax,
		Env:   os.Environ(),
		Tests: true,
	}
	pkgs, err := packages.Load(cfg, module+"/...")
	c.Assert(err, qt.IsNil)
	sets := map[string]map[string]bool{}
	var loadErrs []string
	for _, p := range pkgs {
		for _, e := range p.Errors {
			loadErrs = append(loadErrs, e.Error())
		}
		node, ok := graphNode(p)
		if !ok || p.TypesInfo == nil {
			continue
		}
		if sets[node] == nil {
			sets[node] = map[string]bool{}
		}
		for _, sel := range p.TypesInfo.Selections {
			if sel.Kind() == types.MethodVal || sel.Kind() == types.MethodExpr {
				sets[node][sel.Obj().Name()] = true
			}
		}
	}
	c.Assert(loadErrs, qt.HasLen, 0, qt.Commentf("package load errors: %v", loadErrs))
	calls := archtest.Calls{}
	for node, set := range sets {
		for name := range set {
			calls[node] = append(calls[node], name)
		}
		slices.Sort(calls[node])
	}
	return calls
}

// TestLoadedGraphIsNotEmpty guards against a false pass: a loader that finds
// no packages, or drops test files, would report no violations.
func TestLoadedGraphIsNotEmpty(t *testing.T) {
	t.Parallel()

	self := archtest.Module + "/internal/archtest"
	for _, bc := range buildConfigs {
		t.Run(bc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			product := loadGraph(c, "", archtest.Module, bc.env, bc.flags, false)
			c.Assert(slices.Contains(product[self], "slices"), qt.IsTrue, qt.Commentf("direct imports of archtest were not loaded"))
			c.Assert(slices.Contains(product[self], "golang.org/x/tools/go/packages"), qt.IsFalse,
				qt.Commentf("the product graph must not include test imports"))
			_, ok := product[archtest.Module+"/internal/invariant"]
			c.Assert(ok, qt.IsTrue)

			withTests := loadGraph(c, "", archtest.Module, bc.env, bc.flags, true)
			c.Assert(slices.Contains(withTests[self+"/_test"], "golang.org/x/tools/go/packages"), qt.IsTrue,
				qt.Commentf("test imports of archtest were not loaded"))
			c.Assert(slices.Contains(withTests[self], "golang.org/x/tools/go/packages"), qt.IsFalse,
				qt.Commentf("test imports must stay on the test node"))
		})
	}
}

// TestLoaderSeesCgoImport covers a gap of go/packages: it leaves the
// pseudo-package "C" out of Imports, so the cgo rule would never fire if the
// loader did not read the files' import declarations itself.
func TestLoaderSeesCgoImport(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	dir := c.TempDir()
	write := func(name, content string) {
		c.Assert(os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600), qt.IsNil)
	}
	write("go.mod", "module example.com/cgoprobe\n\ngo 1.27\n")
	write("probe.go", "package cgoprobe\n\n// int one(void) { return 1; }\nimport \"C\"\n\n"+
		"// One calls C.\nfunc One() int { return int(C.one()) }\n")

	graph := loadGraph(c, dir, "example.com/cgoprobe", []string{"CGO_ENABLED=1"}, nil, false)
	c.Assert(graph["example.com/cgoprobe"], qt.Contains, "C")

	got := archtest.Check("example.com/cgoprobe", graph, []archtest.Rule{{Name: "no-cgo", Reason: "probe", Deny: []string{"C"}}})
	c.Assert(got, qt.HasLen, 1)
}

// TestTestImportsDoNotLeak covers a common pattern: a helper package tested
// against a real store, imported by a package that must not reach the store.
// The helper's test is linked into no binary and into no other package's
// tests, so it must not count as a path; a direct import in a test still does.
func TestTestImportsDoNotLeak(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	dir := c.TempDir()
	write := func(name, content string) {
		c.Assert(os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700), qt.IsNil)
		c.Assert(os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600), qt.IsNil)
	}
	write("go.mod", "module example.com/tg\n\ngo 1.27\n")
	write("storage/storage.go", "package storage\n\n// Open is a stand-in.\nfunc Open() {}\n")
	write("helpers/helpers.go", "package helpers\n\n// Help is a stand-in.\nfunc Help() {}\n")
	write("helpers/helpers_test.go", "package helpers_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/tg/storage\"\n)\n\n"+
		"func TestHelp(t *testing.T) { storage.Open() }\n")
	write("cli/cli.go", "package cli\n\nimport \"example.com/tg/helpers\"\n\n// Run is a stand-in.\nfunc Run() { helpers.Help() }\n")
	rule := archtest.Rule{
		Name: "cli-does-not-reach-storage", Reason: "probe", Scope: []string{"example.com/tg/cli"},
		Deny: []string{"example.com/tg/storage"}, Transitive: true,
	}

	graph := loadGraph(c, dir, "example.com/tg", nil, nil, true)
	c.Assert(archtest.Check("example.com/tg", graph, []archtest.Rule{rule}), qt.HasLen, 0)

	write("cli/cli_test.go", "package cli_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/tg/storage\"\n)\n\n"+
		"func TestRun(t *testing.T) { storage.Open() }\n")
	graph = loadGraph(c, dir, "example.com/tg", nil, nil, true)
	got := archtest.Check("example.com/tg", graph, []archtest.Rule{rule})
	c.Assert(got, qt.HasLen, 1)
	c.Assert(got[0].Package, qt.Equals, "example.com/tg/cli/_test")
}

func TestRulesAreWellFormed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	seen := map[string]bool{}
	for _, r := range archtest.MethodRules() {
		c.Check(r.Name != "" && r.Reason != "" && r.Method != "" && len(r.AllowIn) > 0, qt.IsTrue, qt.Commentf("method rule %+v", r))
		c.Check(seen[r.Name], qt.IsFalse, qt.Commentf("duplicate rule %q", r.Name))
		seen[r.Name] = true
	}
	for _, r := range slices.Concat(archtest.Rules(), archtest.ProductRules()) {
		c.Check(r.Name, qt.Not(qt.Equals), "")
		c.Check(seen[r.Name], qt.IsFalse, qt.Commentf("duplicate rule %q", r.Name))
		seen[r.Name] = true
		c.Check(r.Reason, qt.Not(qt.Equals), "", qt.Commentf("rule %q has no reason", r.Name))
		c.Check(len(r.Deny) > 0 || r.AllowOnly != nil, qt.IsTrue, qt.Commentf("rule %q restricts nothing", r.Name))
		for _, p := range slices.Concat(r.Scope, r.Exempt, r.Deny, r.AllowOnly) {
			c.Check(p != "" && p[len(p)-1] != '/', qt.IsTrue, qt.Commentf("rule %q has malformed path %q", r.Name, p))
		}
	}
}

// loadGraph loads every package of module found in dir (the current
// directory when dir is empty). With tests, the test code of package P (its
// in-package test variant and its external _test package) becomes a separate
// node P/_test whose edges point at product nodes. No node imports a test
// node, so one package's test imports never leak into the transitive checks
// of the packages that import it. Rule scopes still match, because P/_test
// lies below P. Product packages recompiled for another package's tests and
// the generated test main packages are skipped.
func loadGraph(c *qt.C, dir, module string, env, flags []string, tests bool) archtest.Graph {
	c.Helper()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedDeps,
		Dir:  dir,
		// The loader needs the caller's environment (PATH, GOPATH, GOCACHE)
		// with the build configuration on top.
		Env:        append(os.Environ(), env...),
		BuildFlags: flags,
		Tests:      tests,
	}
	pkgs, err := packages.Load(cfg, module+"/...")
	c.Assert(err, qt.IsNil)

	edges := map[string]map[string]bool{}
	var loadErrs []string
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			loadErrs = append(loadErrs, e.Error())
		}
		node, ok := graphNode(p)
		if !ok {
			return
		}
		if edges[node] == nil {
			edges[node] = map[string]bool{}
		}
		for path := range p.Imports {
			edges[node][path] = true
		}
		if archtest.Matches(node, module) {
			for _, path := range fileImports(c, p.GoFiles) {
				edges[node][path] = true
			}
		}
	})
	c.Assert(loadErrs, qt.HasLen, 0, qt.Commentf("package load errors: %v", loadErrs))

	graph := archtest.Graph{}
	for node, set := range edges {
		imports := make([]string, 0, len(set))
		for path := range set {
			imports = append(imports, path)
		}
		slices.Sort(imports)
		graph[node] = imports
	}
	return graph
}

// graphNode maps a loaded package to its graph node, or reports false for a
// package that is not a node of its own.
func graphNode(p *packages.Package) (string, bool) {
	switch {
	case p.Name == "main" && strings.HasSuffix(p.ID, ".test"):
		return "", false // generated test main
	case strings.HasSuffix(p.Name, "_test"):
		return strings.TrimSuffix(p.PkgPath, "_test") + "/_test", true // external test package
	case p.ID == p.PkgPath+" ["+p.PkgPath+".test]":
		return p.PkgPath + "/_test", true // the package compiled with its own _test.go files
	case strings.Contains(p.ID, " ["):
		return "", false // recompiled for another package's tests; loaded on its own as well
	default:
		return p.PkgPath, true
	}
}

// fileImports reads the import declarations of files directly. It is the only
// way to see `import "C"`, which go/packages does not report as an import.
func fileImports(c *qt.C, files []string) []string {
	c.Helper()
	var out []string
	fset := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		c.Assert(err, qt.IsNil)
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			c.Assert(err, qt.IsNil)
			out = append(out, path)
		}
	}
	return out
}
