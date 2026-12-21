package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRenderProfileGenerationHidesHashesWithoutDebug(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	gen := ProfileGeneration{
		ID:        "abc123",
		CreatedAt: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
		Enabled:   []string{"hello#1.0.0"},
		Closure:   map[string]string{"hello#1.0.0": strings.Repeat("a", 64)},
		Frozen:    map[string]string{"hello#1.0.0": strings.Repeat("b", 64)},
	}
	_, out := captureOutputFile(t, &os.Stdout, func() int {
		renderProfileGeneration(gen, true, false)
		return 0
	})
	if strings.Contains(out, strings.Repeat("a", 64)) || strings.Contains(out, strings.Repeat("b", 64)) {
		t.Fatalf("expected hashes hidden without --debug, got:\n%s", out)
	}
	if !strings.Contains(out, "hello#1.0.0") {
		t.Fatalf("expected package name in output, got:\n%s", out)
	}
	_, outDebug := captureOutputFile(t, &os.Stdout, func() int {
		renderProfileGeneration(gen, true, true)
		return 0
	})
	if !strings.Contains(outDebug, strings.Repeat("a", 64)) || !strings.Contains(outDebug, strings.Repeat("b", 64)) {
		t.Fatalf("expected hashes shown with --debug, got:\n%s", outDebug)
	}
}

func TestRenderRollbackPackageChangesVerb(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	items := []PackageTransactionItem{
		{Action: "Remove", Package: InstalledPackage{Name: "demo", Version: "2.0.0"}},
	}
	var buf bytes.Buffer
	renderPackageChangesToWithRemoveVerb(&buf, items, 20*time.Millisecond, "Removed from profile")
	if !strings.Contains(buf.String(), "Removed from profile 1 package") {
		t.Fatalf("unexpected rollback output: %s", buf.String())
	}
	if strings.Contains(buf.String(), "Uninstalled") {
		t.Fatalf("rollback output should not say Uninstalled: %s", buf.String())
	}
}
