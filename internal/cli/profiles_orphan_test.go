package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
)

// Residuals Item 3: a profile whose .toml was deleted but whose
// generations directory remains is listed by `profiles list` as
// orphaned (text marker + additive JSON field), is not selectable
// (`profiles use` refuses naming the missing declaration), and
// rollback stays impossible without the declaration (existing
// behavior, documented in config.ListOrphanGenerationProfileNames).
// Its artifacts remain GC roots — covered by the pre-existing
// Phase 0 orphan tests (TestReferencedArtifactIDsIncludesOrphanProfileGenerations,
// TestCollectStoreGCRootsOrphanProfileGenerations).
func TestProfilesListOrphanGenerations(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPaths(t)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := app.InstallProfile(paths, "ghost"); err != nil {
		t.Fatalf("create ghost profile: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(paths.Profiles, "ghost", "generations")); err != nil {
		t.Fatalf("ghost generations dir missing before delete: %v", err)
	}
	if err := os.Remove(filepath.Join(paths.Profiles, "ghost.toml")); err != nil {
		t.Fatal(err)
	}

	// Text listing: orphan marked, normal profiles unmarked.
	code, stdout, stderr := runCaptureBoth(t, []string{"profiles", "list"})
	if code != 0 {
		t.Fatalf("profiles list exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "ghost (orphaned generations)") {
		t.Fatalf("text list missing orphan marker:\n%s", stdout)
	}
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if strings.HasPrefix(line, "default") && strings.Contains(line, "orphaned") {
			t.Fatalf("normal profile wrongly marked orphaned: %q\n%s", line, stdout)
		}
	}

	// JSON: additive orphaned_profiles, existing shape intact, and
	// the orphan is NOT among selectable profiles.
	code, stdout, stderr = runCaptureBoth(t, []string{"--json", "profiles", "list"})
	if code != 0 {
		t.Fatalf("profiles list --json exit=%d stderr=%q", code, stderr)
	}
	var parsed struct {
		Profiles         []string `json:"profiles"`
		Current          string   `json:"current"`
		Default          string   `json:"default"`
		OrphanedProfiles []string `json:"orphaned_profiles"`
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatalf("invalid json %q: %v", stdout, err)
	}
	for _, name := range parsed.Profiles {
		if name == "ghost" {
			t.Fatalf("orphan listed as selectable profile: %s", stdout)
		}
	}
	if len(parsed.OrphanedProfiles) != 1 || parsed.OrphanedProfiles[0] != "ghost" {
		t.Fatalf("orphaned_profiles = %v, want [ghost] in %s", parsed.OrphanedProfiles, stdout)
	}

	// profiles use on an orphan refuses, naming the missing
	// declaration file (and that orphaned generations remain).
	code, _, stderr = runCaptureBoth(t, []string{"profiles", "use", "ghost"})
	if code == 0 {
		t.Fatal("profiles use on orphan succeeded, want refusal")
	}
	if !strings.Contains(stderr, "ghost.toml") || !strings.Contains(stderr, "declaration file is missing") || !strings.Contains(stderr, "orphaned generations") {
		t.Fatalf("use-on-orphan error not clear: %q", stderr)
	}
	if err := app.UseProfile(paths, "ghost"); err == nil || !strings.Contains(err.Error(), "ghost.toml") || !strings.Contains(err.Error(), "orphaned generations") {
		t.Fatalf("app.UseProfile(orphan) err = %v, want declaration-missing refusal", err)
	}

	// Rollback on an orphan remains impossible without the
	// declaration (existing behavior via ListProfileGenerations).
	code, _, stderr = runCaptureBoth(t, []string{"profiles", "rollback", "ghost"})
	if code == 0 {
		t.Fatal("profiles rollback on orphan succeeded, want refusal (no declaration)")
	}
	if !strings.Contains(stderr, "ghost") {
		t.Fatalf("rollback-on-orphan error should name the profile: %q", stderr)
	}

	// Restoring the declaration makes it a normal profile again.
	if err := os.WriteFile(filepath.Join(paths.Profiles, "ghost.toml"), []byte("[profile]\nenabled = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ = runCaptureBoth(t, []string{"--json", "profiles", "list"})
	if code != 0 {
		t.Fatalf("profiles list --json after restore exit=%d", code)
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, name := range parsed.Profiles {
		if name == "ghost" {
			found = true
		}
	}
	if !found || len(parsed.OrphanedProfiles) != 0 {
		t.Fatalf("after restore profiles=%v orphaned=%v, want ghost selectable and no orphans", parsed.Profiles, parsed.OrphanedProfiles)
	}
}
