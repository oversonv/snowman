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

func TestArchitectureLayerBoundaries(t *testing.T) {
	fset := token.NewFileSet()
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
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if importPath == "github.com/oversonv/snowman" || importPath == "github.com/oversonv/snowman/internal/cli" {
				t.Errorf("%s: internal package must not import root/CLI package %q", path, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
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
