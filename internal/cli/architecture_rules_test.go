package cli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// repoRoot returns the repository root derived from this test file's
// location (internal/cli/architecture_rules_test.go), so relative reads
// work regardless of the test working directory.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate architecture_rules_test.go")
	}
	// <root>/internal/cli/architecture_rules_test.go -> <root>
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func repoPath(t *testing.T, rel string) string {
	t.Helper()
	return filepath.Join(repoRoot(t), rel)
}

var architectureViolationAllowlist = map[string]bool{}

func TestArchitectureViolationAllowlist(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	functions := map[string]string{
		"cli.go":         read(repoPath(t, "internal/cli/cli.go")),
		"plan.go":        read(repoPath(t, "internal/app/plan.go")),
		"transaction.go": read(repoPath(t, "internal/transaction/transaction.go")),
		"database.go":    read(repoPath(t, "internal/store/database.go")),
		"aptRepository":  read(repoPath(t, "internal/repository/apt/repository.go")),
	}
	detected := map[string]bool{}
	if strings.Contains(functions["cli.go"], "var cliContextState =") {
		detected["P3-02-1"] = true
	}
	if body := architectureFunction(functions["plan.go"], "ResolvePackage"); strings.Contains(body, "dependencyErr.Error()") && strings.Contains(body, `apperrors.New("dependency_not_found"`) {
		detected["P3-03-1"] = true
	}
	if body := architectureFunction(functions["transaction.go"], "ApplyObserved"); strings.Contains(body, `fmt.Errorf("%v; rollback failed: %w", cause, rollbackErr)`) {
		detected["P3-08-1"] = true
	}
	if body := architectureFunction(functions["database.go"], "LoadDatabase"); strings.Contains(body, "json.Unmarshal(raw, &legacy)") && strings.Contains(body, "db = EmptyDatabase()") && !strings.Contains(body, `strings.TrimSpace(string(raw)) == "null"`) {
		detected["P3-09-1"] = true
	}
	if body := architectureFunction(functions["aptRepository"], "SelectRepositoryVersionCached"); strings.Contains(body, "LoadRepositoryIndexCached(ctx, ch, opts, cache)") && (!strings.Contains(body, "sawValidIndex") || !strings.Contains(body, "lastErr")) {
		detected["P3-14-1"] = true
	}
	if err := checkArchitectureAllowlist(detected, architectureViolationAllowlist); err != nil {
		t.Fatal(err)
	}
}

func architectureFunction(source, name string) string {
	marker := "func " + name + "("
	start := strings.Index(source, marker)
	if start < 0 {
		return ""
	}
	body := source[start:]
	if end := strings.Index(body[len(marker):], "\nfunc "); end >= 0 {
		body = body[:len(marker)+end]
	}
	return body
}

func checkArchitectureAllowlist(detected, allowlist map[string]bool) error {
	for finding := range detected {
		if !allowlist[finding] {
			return fmt.Errorf("unallow-listed architecture violation: %s", finding)
		}
	}
	for finding := range allowlist {
		if !detected[finding] {
			return fmt.Errorf("stale architecture allow-list entry: %s", finding)
		}
	}
	return nil
}

func TestArchitectureAllowlistRejectsUnlistedViolation(t *testing.T) {
	if err := checkArchitectureAllowlist(map[string]bool{"new-violation": true}, map[string]bool{}); err == nil {
		t.Fatal("an unallow-listed architecture violation was accepted")
	}
}

func TestArchitectureASTInvariants(t *testing.T) {
	fset := token.NewFileSet()
	root := repoRoot(t)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "cmd" || d.Name() == "releases") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if pkg.Name == "regexp" && (sel.Sel.Name == "MustCompile" || sel.Sel.Name == "Compile") {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: regexp.%s must be precompiled at package level", path, pos.Line, sel.Sel.Name)
				}
				if pkg.Name == "exec" && sel.Sel.Name == "Command" {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: exec.Command must use exec.CommandContext", path, pos.Line)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// architectureLayerRanks assigns every internal package an intended
// layer. Keys are import-path suffixes after the module's "/internal/".
// An edge is upward when the imported package's rank exceeds the
// importer's rank. Same-rank and downward edges are not upward, so
// legitimate new downward edges need no test change (a full-edge
// snapshot would be brittle); an unlisted internal package is treated
// as upward (deny-by-default) so a new package cannot bypass the rule.
var architectureLayerRanks = map[string]int{
	"domain":         0, // leaf: pure types
	"errors":         0, // leaf: structured error type
	"platform":       0, // leaf: OS/host primitives
	"toml":           0, // leaf: codec
	"debuglog":       0, // leaf: debug-logger context plumbing (QUAL-09)
	"console":        0, // leaf: stdlib-only tree output primitives
	"version":        1, // depends only on errors
	"transaction":    1, // generic journal; leaf deps only (ARCH-04 hooks)
	"archive/deb":    2,
	"archive/spkg":   2,
	"profilefiles":   2,
	"settingsformat": 2, // low-level settings codec
	"store":          2,
	"repository/apt": 3, // network/repository client
	"config":         3, // high-level orchestration over low packages
	"app":            4, // application services
	"cli":            5, // presentation; imports everything below
}

// architectureUpwardEdgeAllowlist ratchets the upward edges that exist
// at the time ARCH-10 was enforced. It is a subset check, not an exact
// match: removing an edge (e.g. ARCH-03) must keep passing, so stale
// entries are not an error. Every entry needs a justification; remove
// the entry when the edge is removed.
var architectureUpwardEdgeAllowlist = map[string]bool{
	// No upward edges are currently allowlisted: ARCH-03 moved
	// MaxPackagePayloadSize/DefaultChannel/ValidToken/
	// ValidDebianArchitecture to domain, removing the last two.
	// Add an entry (with justification) only when a deliberate
	// upward edge is introduced.
}

// architectureUpwardEdge reports whether importer -> imported crosses
// upward through the layer ranks, returning the canonical edge key.
// Non-internal imports (and the root import, already forbidden
// verbatim by TestArchitectureLayerBoundaries) are not upward edges.
func architectureUpwardEdge(importerPath, importedPath string) (string, bool) {
	const internalPrefix = "github.com/oversonv/snowman/internal/"
	importerKey, importerOK := strings.CutPrefix(importerPath, internalPrefix)
	importedKey, importedOK := strings.CutPrefix(importedPath, internalPrefix)
	if !importerOK || !importedOK {
		return "", false
	}
	edge := importerPath + " -> " + importedPath
	importerRank, importerKnown := architectureLayerRanks[importerKey]
	importedRank, importedKnown := architectureLayerRanks[importedKey]
	if !importerKnown || !importedKnown {
		return edge, true // unknown layer: deny-by-default
	}
	if importedRank > importerRank {
		return edge, true
	}
	return "", false
}

// checkArchitectureUpwardEdges fails on any detected upward edge not
// allow-listed. Deliberately no stale-entry check (unlike
// checkArchitectureAllowlist): this is a ratchet, so deleting an
// allow-listed edge later still passes.
func checkArchitectureUpwardEdges(detected, allowlist map[string]bool) error {
	edges := make([]string, 0, len(detected))
	for edge := range detected {
		edges = append(edges, edge)
	}
	sort.Strings(edges) // deterministic failure message
	for _, edge := range edges {
		if !allowlist[edge] {
			return fmt.Errorf("unallow-listed upward architecture edge: %s (remove the edge, or allow-list it here with a justification/ticket)", edge)
		}
	}
	return nil
}

func TestArchitectureUpwardEdgeClassification(t *testing.T) {
	const prefix = "github.com/oversonv/snowman/internal/"
	cases := []struct {
		importer, imported string
		upward             bool
	}{
		{"transaction", "store", true}, // ARCH-04 regression shape
		{"transaction", "settingsformat", true},
		{"domain", "version", true},                // leaf -> anything internal
		{"store", "repository/apt", true},          // allow-listed, still upward
		{"settingsformat", "repository/apt", true}, // allow-listed, still upward
		{"store", "domain", false},                 // downward
		{"store", "profilefiles", false},           // same rank (2)
		{"config", "repository/apt", false},        // same rank (3)
		{"repository/apt", "archive/deb", false},
		{"app", "config", false},
		{"app", "cli", true},
		{"cli", "app", false},
		{"store", "made-up-package", true}, // unknown layer: deny-by-default
	}
	for _, tc := range cases {
		_, upward := architectureUpwardEdge(prefix+tc.importer, prefix+tc.imported)
		if upward != tc.upward {
			t.Errorf("%s -> %s upward=%v, want %v", tc.importer, tc.imported, upward, tc.upward)
		}
	}
	if _, upward := architectureUpwardEdge(prefix+"store", "fmt"); upward {
		t.Error("non-internal import reported as upward")
	}
}

func TestArchitectureUpwardEdgesRejectUnlistedAndAllowRemoval(t *testing.T) {
	const prefix = "github.com/oversonv/snowman/internal/"
	newEdge := prefix + "transaction -> " + prefix + "store"
	if err := checkArchitectureUpwardEdges(map[string]bool{newEdge: true}, architectureUpwardEdgeAllowlist); err == nil {
		t.Fatal("a new unallow-listed upward edge was accepted")
	}
	// Ratchet: an allow-listed edge that has been removed (detected is a
	// strict subset of the allowlist) must still pass. Uses a synthetic
	// allowlist so the test does not depend on which edges production
	// currently allowlists (the real allowlist is now empty post-ARCH-03).
	syntheticAllowlist := map[string]bool{prefix + "store -> " + prefix + "repository/apt": true}
	subset := map[string]bool{prefix + "store -> " + prefix + "repository/apt": true}
	if err := checkArchitectureUpwardEdges(subset, syntheticAllowlist); err != nil {
		t.Fatalf("removing an allow-listed upward edge failed (must be a ratchet): %v", err)
	}
	if err := checkArchitectureUpwardEdges(map[string]bool{}, syntheticAllowlist); err != nil {
		t.Fatalf("removing all allow-listed upward edges failed (must be a ratchet): %v", err)
	}
}

func TestArchitectureLayerBoundaries(t *testing.T) {
	fset := token.NewFileSet()
	root := repoRoot(t)
	upwardEdges := map[string]bool{}
	// Internal packages must never import the root CLI package or the CLI package.
	err := filepath.WalkDir(repoPath(t, "internal"), func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		relDir, relErr := filepath.Rel(root, filepath.Dir(path))
		if relErr != nil {
			t.Fatal(relErr)
		}
		importerPath := "github.com/oversonv/snowman/" + filepath.ToSlash(relDir)
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if importPath == "github.com/oversonv/snowman" || importPath == "github.com/oversonv/snowman/internal/cli" {
				t.Errorf("%s: internal package must not import root/CLI package %q", path, importPath)
			}
			if edge, upward := architectureUpwardEdge(importerPath, importPath); upward {
				upwardEdges[edge] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkArchitectureUpwardEdges(upwardEdges, architectureUpwardEdgeAllowlist); err != nil {
		t.Error(err)
	}

	// Domain and maintenance files must not read currentPlanControl or print directly to stdout.
	domainFiles := []string{
		"internal/app/plan.go",
		"internal/app/install.go",
		"internal/app/remove.go",
		"internal/app/update.go",
		"internal/config/settings.go",
		"internal/config/profile_config.go",
		"internal/config/channels.go",
		"internal/config/legacy.go",
		"internal/config/profiles.go",
		"internal/app/inspect.go",
		"internal/app/maintenance.go",
		"internal/store/database.go",
		"internal/transaction/transaction.go",
		"internal/app/launchers.go",
	}
	for _, path := range domainFiles {
		raw, readErr := os.ReadFile(repoPath(t, path))
		if readErr != nil {
			t.Fatal(readErr)
		}
		src := string(raw)
		if strings.Contains(src, "currentPlanControl(") {
			t.Errorf("%s: domain/service file must not call currentPlanControl()", path)
		}
		if strings.Contains(src, "fmt.Print") || strings.Contains(src, "os.Stdout") || strings.Contains(src, "os.Stdin") {
			t.Errorf("%s: domain/service file must not write to stdout or read stdin directly", path)
		}
	}
}
