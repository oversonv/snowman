package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
)

// env catalogs is the single catalog-creation mechanism: manual runs,
// first install (install.sh invokes the installed binary), and
// self-update all funnel through platform.EnsureCatalogs.
func TestEnvCatalogsCreatesLayoutHumanAndJSON(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)

	code, stdout, stderr := runCaptureBoth(t, []string{"env", "catalogs"})
	if code != 0 {
		t.Fatalf("env catalogs exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Catalogs Snowman are built") {
		t.Fatalf("human output missing catalogs-done line: %q", stdout)
	}
	if strings.Contains(stderr, "deprecated") {
		t.Fatalf("env catalogs warned: %q", stderr)
	}
	for _, dir := range platform.CatalogDirectories(paths) {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("catalog %s not created: %v", dir, err)
		}
	}

	// JSON mode: pure JSON, absolute catalog paths.
	home2 := t.TempDir()
	paths2 := sandboxPathsForHome(t, home2)
	code, stdout, stderr = runCaptureBoth(t, []string{"--json", "env", "catalogs"})
	if code != 0 {
		t.Fatalf("--json env catalogs exit=%d stderr=%q", code, stderr)
	}
	var report catalogsReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("json output unparseable: %v (%q)", err, stdout)
	}
	if report.Root != paths2.Root || len(report.Catalogs) == 0 {
		t.Fatalf("report = %+v, want root %q with catalogs", report, paths2.Root)
	}
	for _, dir := range report.Catalogs {
		if !filepath.IsAbs(dir) {
			t.Fatalf("catalog path not absolute: %q", dir)
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("json catalog %s not a directory: %v", dir, err)
		}
	}

	// Top-level shortcut form works identically.
	home3 := t.TempDir()
	sandboxPathsForHome(t, home3)
	code, stdout, _ = runCaptureBoth(t, []string{"catalogs"})
	if code != 0 || !strings.Contains(stdout, "Catalogs Snowman are built") {
		t.Fatalf("bare catalogs exit=%d stdout=%q", code, stdout)
	}
}

func TestEnvCatalogsFailureIsHonestError(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	base := t.TempDir()
	blocker := filepath.Join(base, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// HOME under a regular file: catalog creation cannot succeed.
	_ = sandboxPathsForHome(t, filepath.Join(blocker, "home"))
	code, stdout, stderr := runCaptureBoth(t, []string{"env", "catalogs"})
	if code == 0 {
		t.Fatalf("env catalogs under a file-home succeeded, stdout=%q", stdout)
	}
	if strings.Contains(stdout, "Catalogs Snowman are built") {
		t.Fatalf("success text printed despite failure: %q", stdout)
	}
	// Bootstrap (paths lock under the file-home) or catalog creation
	// itself must fail honestly with a named io error — never success.
	combined := stdout + stderr
	if !strings.Contains(combined, "× Error –") || !(strings.Contains(combined, "create catalog") || strings.Contains(combined, "not a directory")) {
		t.Fatalf("failure is not a named io error:\nstdout=%q\nstderr=%q", stdout, stderr)
	}
}
