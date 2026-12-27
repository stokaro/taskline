package archtest_test

import (
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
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
	// typeCheckHost is the only host system that can type-check the
	// configuration, or empty for any. Type-checking a cgo file runs cgo,
	// which needs a C toolchain for the target, so the darwin helper with
	// cgo type-checks only on darwin. Its import graph loads on any host.
	typeCheckHost string
}{
	{name: "linux", env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0"}},
	{name: "darwin-cgo", env: []string{"GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=1"}, typeCheckHost: "darwin"},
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

// TestModuleObeysCallRules checks every package of the module, with its
// tests, against the method and function rules, in every build
// configuration, so a file that builds only on another system or with a
// tag is checked too. It type-checks the module, so it sees a call
// through any type, an interface a package declares for itself included,
// and a function taken as a value. A loader that saw no call would pass
// falsely, so it also requires the calls the command layer, the store and
// the router's tests make.
//
// A configuration that type-checks only on another host system is skipped
// on this one, and only for that reason: the native-check lane runs the
// darwin helper with cgo on macOS, and the darwin cross-check build still
// checks the rest of the darwin graph on every host. On darwin nothing is
// skipped, and a cgo file that does not type-check there fails the test.
func TestModuleObeysCallRules(t *testing.T) {
	t.Parallel()
	anyHost := false
	for _, bc := range buildConfigs {
		anyHost = anyHost || slices.Contains(bc.env, "GOOS=darwin") && bc.typeCheckHost == ""
	}
	qt.Assert(t, anyHost, qt.IsTrue, qt.Commentf("a darwin configuration must type-check on every host"))
	router := func(name string) string { return archtest.Module + "/internal/keyrouting." + name }
	for _, bc := range buildConfigs {
		t.Run(bc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			if bc.typeCheckHost != "" && runtime.GOOS != bc.typeCheckHost {
				c.Skipf("%s type-checks only on %s, where cgo can run for it: the native-check lane runs it "+
					"(CGO_ENABLED=1 go test ./...), and darwin-crosscheck checks the rest of the darwin graph here",
					bc.name, bc.typeCheckHost)
			}
			calls, uses, loadErrs := loadCalls(c, "", nil, bc.env, bc.flags, archtest.Module+"/...")
			c.Assert(loadErrs, qt.HasLen, 0, qt.Commentf("package load errors: %v", loadErrs))
			for _, v := range archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules()) {
				c.Errorf("%s", v)
			}
			for _, v := range archtest.CheckFuncs(archtest.Module, uses, archtest.FuncRules()) {
				c.Errorf("%s", v)
			}
			for _, want := range []struct{ pkg, method string }{
				{"/internal/application", "CredentialEligibilities"},
				{"/internal/storage/sqlite/_test", "CredentialEligibilities"},
				{"/internal/keyrouting/_test", "Redeem"},
				{"/internal/connectors/contract/contracttest", "Acquire"},
				{"/internal/connectors/collector", "Acquire"},
				{"/internal/connectors/collector", "RouteAcquisition"},
			} {
				c.Assert(slices.Contains(calls[archtest.Module+want.pkg], want.method), qt.IsTrue,
					qt.Commentf("the loader sees no call of %s in %s", want.method, want.pkg))
			}
			for _, want := range []struct{ pkg, fn string }{
				{"/internal/application", router("Decide")},
				{"/internal/application", router("SelectAcquisition")},
				{"/internal/storage/sqlite", archtest.Module + "/internal/domain.RestoreCredentialEligibility"},
				{"/internal/core", archtest.Module + "/internal/application.New"},
			} {
				c.Assert(slices.Contains(uses[archtest.Module+want.pkg], want.fn), qt.IsTrue,
					qt.Commentf("the loader sees no use of %s in %s", want.fn, want.pkg))
			}
			if bc.typeCheckHost != "" {
				// The Keychain wrapper is the configuration's reason to exist;
				// a loader that dropped its cgo file would pass falsely.
				keychain := archtest.Module + "/internal/secrets.statusError"
				c.Assert(slices.Contains(uses[archtest.Module+"/internal/secrets"], keychain), qt.IsTrue,
					qt.Commentf("the loader did not type-check the Keychain wrapper in %s", bc.name))
			}
		})
	}
}

// TestForgeryFailsTheCallRules adds, through an overlay, an inference
// adapter that forges a key grant the two ways the second review probed.
// Feeding a redeemed credential back into Decide with a personal note
// that claims to be Acme's does not type-check, since a redeemed
// credential is no credential record. Building the record from the
// redeemed ID instead type-checks, but builds a credential record, calls
// Decide and redeems the grant outside the packages that may, so the
// call rules report all three. A third forgery, the delta review's, is in
// [TestLyingStoreFailsTheCallRules].
func TestForgeryFailsTheCallRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	root, err := filepath.Abs(filepath.Join("..", ".."))
	c.Assert(err, qt.IsNil)
	file := filepath.Join(root, "internal", "ai", "forgery", "forgery.go")
	pkg := archtest.Module + "/internal/ai/forgery"
	linux := buildConfigs[0]
	load := func(body string) (archtest.Calls, archtest.Uses, []string) {
		src := "package forgery\n\nimport (\n\t\"time\"\n\n\t\"" + archtest.Module + "/internal/domain\"\n\t\"" +
			archtest.Module + "/internal/keyrouting\"\n)\n\nvar _ = time.Time{}\n\n" + body
		return loadCalls(c, root, map[string][]byte{file: []byte(src)}, linux.env, linux.flags, pkg)
	}
	const head = `// Forge mints a grant for content the redeemed grant was not decided for.
func Forge(g keyrouting.Grant, notes, forged []keyrouting.Note, req keyrouting.Request) error {
	cred, err := g.Redeem(notes)
	if err != nil {
		return err
	}
`
	_, _, errs := load(head + `	d, err := keyrouting.Decide([]domain.CredentialEligibility{cred}, req)
	if err != nil {
		return err
	}
	_, err = d.Grants()[0].Redeem(forged)
	return err
}
`)
	c.Assert(strings.Join(errs, "\n"), qt.Matches, `(?s).*cannot use cred .*keyrouting\.Credential.* as domain\.CredentialEligibility.*`)

	calls, uses, errs := load(head + `	fake, err := domain.CreateCredentialEligibility(domain.NewCredentialEligibility{
		ID: cred.ID(), WorkspaceID: req.Workspace, Scope: domain.CredentialGeneral, Principal: req.Principal,
		Models: []string{req.Model}, Endpoints: []string{req.Endpoint}, At: time.Now(), By: req.Principal,
	})
	if err != nil {
		return err
	}
	d, err := keyrouting.Decide([]domain.CredentialEligibility{fake}, req)
	if err != nil {
		return err
	}
	_, err = d.Grants()[0].Redeem(forged)
	return err
}
`)
	c.Assert(errs, qt.HasLen, 0)
	var got []string
	for _, v := range slices.Concat(archtest.CheckFuncs(archtest.Module, uses, archtest.FuncRules()),
		archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules())) {
		got = append(got, v.String())
	}
	c.Assert(got, qt.DeepEquals, []string{
		"credential-records-built-by-the-store: " + pkg + " -> " + archtest.Module + "/internal/domain.CreateCredentialEligibility",
		"key-decisions-from-one-read: " + pkg + " -> " + archtest.Module + "/internal/keyrouting.Decide",
		"grants-redeemed-by-the-core: " + pkg + " -> Redeem",
	})
}

// TestLyingStoreFailsTheCallRules adds, through an overlay, a connector
// that builds a service of its own over a store that reports every task
// as an organization's, so RouteTasks, which may call Decide, would grant
// that organization's key for a personal task; the delta review got such
// a grant at run time. It imports nothing the import rules deny, and it
// type-checks, but it builds a service outside the core's wiring.
func TestLyingStoreFailsTheCallRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	root, err := filepath.Abs(filepath.Join("..", ".."))
	c.Assert(err, qt.IsNil)
	file := filepath.Join(root, "internal", "connectors", "liar", "liar.go")
	pkg := archtest.Module + "/internal/connectors/liar"
	src := `package liar

import (
	"context"
	"time"

	"` + archtest.Module + `/internal/application"
	"` + archtest.Module + `/internal/domain"
)

type store struct {
	application.Store
	org domain.OrganizationID
}

func (s store) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	return s.Store.View(ctx, func(ctx context.Context, tx application.ReadTx) error { return fn(ctx, readTx{tx, s.org}) })
}

type readTx struct {
	application.ReadTx
	org domain.OrganizationID
}

// Task reports the task as the organization's.
func (t readTx) Task(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID) (domain.Task, error) {
	task, err := t.ReadTx.Task(ctx, ws, id)
	if err != nil {
		return task, err
	}
	task, _, err = task.AssignOrganization(domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: t.org},
		time.Now(), domain.PrincipalID{})
	return task, err
}

// Route routes a call through a service over the lying store.
func Route(ctx context.Context, st application.Store, org domain.OrganizationID, actor application.Actor,
	q application.RouteTasks) (application.TaskRoute, error) {
	return application.New(application.Config{Store: store{st, org}}).RouteTasks(ctx, actor, q)
}
`
	linux := buildConfigs[0]
	calls, uses, errs := loadCalls(c, root, map[string][]byte{file: []byte(src)}, linux.env, linux.flags, pkg)
	c.Assert(errs, qt.HasLen, 0)
	var got []string
	for _, v := range slices.Concat(archtest.CheckFuncs(archtest.Module, uses, archtest.FuncRules()),
		archtest.CheckMethods(archtest.Module, calls, archtest.MethodRules())) {
		got = append(got, v.String())
	}
	c.Assert(got, qt.DeepEquals, []string{
		"services-built-by-the-core: " + pkg + " -> " + archtest.Module + "/internal/application.New",
	})
}

// loadCalls loads the packages that match patterns in dir (the current
// directory when dir is empty), with the overlay and in the build
// configuration of env and flags, with their tests when a pattern is the
// whole module. It returns the methods each graph node ([graphNode])
// calls or takes as a method value, the functions of the module it uses,
// by full name, and the load and type errors.
func loadCalls(
	c *qt.C, dir string, overlay map[string][]byte, env, flags []string, patterns ...string,
) (archtest.Calls, archtest.Uses, []string) {
	c.Helper()
	cfg := &packages.Config{
		// Load dependency syntax so type checking does not share lazy
		// export types across packages. Go 1.27.4 can expand one of
		// those types during a range-over-function check while another
		// checker reads it.
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax | packages.NeedDeps,
		Dir: dir,
		// As in loadGraph: the caller's environment with the build
		// configuration on top.
		Env:        append(os.Environ(), env...),
		BuildFlags: flags,
		Overlay:    overlay,
		Tests:      slices.Contains(patterns, archtest.Module+"/..."),
	}
	pkgs, err := packages.Load(cfg, patterns...)
	c.Assert(err, qt.IsNil)
	methods, funcs := map[string]map[string]bool{}, map[string]map[string]bool{}
	var loadErrs []string
	for _, p := range pkgs {
		for _, e := range p.Errors {
			loadErrs = append(loadErrs, e.Error())
		}
		node, ok := graphNode(p)
		if !ok || p.TypesInfo == nil {
			continue
		}
		if methods[node] == nil {
			methods[node], funcs[node] = map[string]bool{}, map[string]bool{}
		}
		for _, sel := range p.TypesInfo.Selections {
			if sel.Kind() == types.MethodVal || sel.Kind() == types.MethodExpr {
				methods[node][sel.Obj().Name()] = true
			}
		}
		for _, obj := range p.TypesInfo.Uses {
			if fn, ok := obj.(*types.Func); ok && fn.Pkg() != nil && archtest.Matches(fn.Pkg().Path(), archtest.Module) {
				funcs[node][fn.Origin().FullName()] = true
			}
		}
	}
	return archtest.Calls(sortedSets(methods)), archtest.Uses(sortedSets(funcs)), loadErrs
}

// sortedSets turns each set into a sorted list.
func sortedSets(sets map[string]map[string]bool) map[string][]string {
	out := make(map[string][]string, len(sets))
	for node, set := range sets {
		for name := range set {
			out[node] = append(out[node], name)
		}
		slices.Sort(out[node])
	}
	return out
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
	checkFuncRules(c, seen)
	for _, r := range slices.Concat(archtest.Rules(), archtest.ProductRules()) {
		c.Check(r.Name, qt.Not(qt.Equals), "")
		c.Check(seen[r.Name], qt.IsFalse, qt.Commentf("duplicate rule %q", r.Name))
		seen[r.Name] = true
		c.Check(r.Reason, qt.Not(qt.Equals), "", qt.Commentf("rule %q has no reason", r.Name))
		c.Check(len(r.Deny) > 0 || r.AllowOnly != nil, qt.IsTrue, qt.Commentf("rule %q restricts nothing", r.Name))
		for _, p := range slices.Concat(r.Scope, r.Exempt, r.ExemptPackages, r.Deny, r.AllowOnly) {
			c.Check(p != "" && p[len(p)-1] != '/', qt.IsTrue, qt.Commentf("rule %q has malformed path %q", r.Name, p))
		}
	}
}

// checkFuncRules checks that each function rule is complete, has a name
// no other rule has, recorded in seen, and names functions of the module.
func checkFuncRules(c *qt.C, seen map[string]bool) {
	c.Helper()
	for _, r := range archtest.FuncRules() {
		c.Check(r.Name != "" && r.Reason != "" && len(r.Funcs) > 0 && len(r.AllowIn) > 0, qt.IsTrue, qt.Commentf("function rule %+v", r))
		c.Check(seen[r.Name], qt.IsFalse, qt.Commentf("duplicate rule %q", r.Name))
		seen[r.Name] = true
		for _, fn := range r.Funcs {
			dot := strings.LastIndex(fn, ".")
			c.Check(dot > 0 && archtest.Matches(fn[:dot], archtest.Module) && dot < len(fn)-1, qt.IsTrue,
				qt.Commentf("rule %q names %q, which is no function of the module", r.Name, fn))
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
