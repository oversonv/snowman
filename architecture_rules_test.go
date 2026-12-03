package snowman

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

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
		"cli.go":         read("cli.go"),
		"operations.go":  read("operations.go"),
		"transaction.go": read("transaction.go"),
		"database.go":    read("database.go"),
		"repository.go":  read("repository.go"),
	}
	detected := map[string]bool{}
	if strings.Contains(functions["cli.go"], "var cliContextState =") && !strings.Contains(functions["cli.go"], "var cliInvocationMu sync.Mutex") {
		detected["P3-02-1"] = true
	}
	if body := architectureFunction(functions["operations.go"], "resolvePackage"); strings.Contains(body, "dependencyErr.Error()") && strings.Contains(body, `appError("dependency_not_found"`) {
		detected["P3-03-1"] = true
	}
	if body := architectureFunction(functions["transaction.go"], "applyTransactionObserved"); strings.Contains(body, `fmt.Errorf("%v; rollback failed: %w", cause, rollbackErr)`) {
		detected["P3-08-1"] = true
	}
	if body := architectureFunction(functions["database.go"], "loadDatabase"); strings.Contains(body, "json.Unmarshal(raw, &legacy)") && strings.Contains(body, "db = emptyDatabase()") && !strings.Contains(body, `strings.TrimSpace(string(raw)) == "null"`) {
		detected["P3-09-1"] = true
	}
	if body := architectureFunction(functions["repository.go"], "selectRepositoryVersionCached"); strings.Contains(body, "loadRepositoryIndexCached(ch, cache)") && (!strings.Contains(body, "sawValidIndex") || !strings.Contains(body, "lastErr")) {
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
