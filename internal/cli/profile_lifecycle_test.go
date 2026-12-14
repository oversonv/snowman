package cli

import (
	"context"
	"fmt"
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProfileLifecycleUseDefaultRemoveAndPrune(t *testing.T) {
	paths := platform.PathsForHome(t.TempDir())
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := config.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	if err := config.SetDefaultProfile(paths, "work"); err != nil {
		t.Fatalf("set work as default: %v", err)
	}
	if err := config.UseProfile(paths, "work", app.CommitConfigPlan); err != nil {
		t.Fatalf("load work profile: %v", err)
	}
	current, err := config.LoadSettings(paths)
	if err != nil || current.ProfileName != "work.toml" {
		t.Fatalf("current profile = %q, err=%v; want work.toml", current.ProfileName, err)
	}

	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("load profile database: %v", err)
	}
	profileSettings, err := config.LoadNamedSettings(paths, "work")
	if err != nil {
		t.Fatalf("load work settings: %v", err)
	}
	for index := 0; index < 3; index++ {
		generation, err := profilefiles.NewGeneration(profileSettings.Enabled, db.ProfileClosures["work.toml"], db.ProfileFrozen["work.toml"], "work.toml")
		if err != nil {
			t.Fatalf("create generation fixture %d: %v", index, err)
		}
		generation.ID = fmt.Sprintf("testgen%d", index)
		generation.CreatedAt = time.Now().UTC().Add(time.Duration(index+1) * time.Minute)
		generation.Digest, err = profilefiles.Digest(generation)
		if err != nil {
			t.Fatalf("digest generation fixture %d: %v", index, err)
		}
		content, err := profilefiles.Encode(generation)
		if err != nil {
			t.Fatalf("encode generation fixture %d: %v", index, err)
		}
		path, err := profilefiles.ManifestPath(paths.Profiles, "work.toml", generation.ID)
		if err != nil {
			t.Fatalf("resolve generation fixture path: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create generation directory: %v", err)
		}
		if err := platform.AtomicWriteFile(path, content, 0o644); err != nil {
			t.Fatalf("write generation fixture: %v", err)
		}
	}
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("testgen2\n"), 0o600); err != nil {
		t.Fatalf("select current generation: %v", err)
	}
	removed, err := config.PruneProfileGenerations(paths, "work", 2)
	if err != nil || removed != 2 {
		t.Fatalf("prune removed %d generations, err=%v; want 2", removed, err)
	}
	generations, currentID, err := config.ListProfileGenerations(paths, "work")
	if err != nil || len(generations) != 2 || currentID != "testgen2" {
		t.Fatalf("after prune generations=%d current=%q err=%v; want 2 and testgen2", len(generations), currentID, err)
	}
	if err := config.SetDefaultProfile(paths, "default"); err != nil {
		t.Fatalf("restore default fallback: %v", err)
	}
	if err := config.RemoveProfile(paths, "work"); err != nil {
		t.Fatalf("remove active work profile: %v", err)
	}
	current, err = config.LoadSettings(paths)
	if err != nil || current.ProfileName != "default.toml" {
		t.Fatalf("current profile after removing work = %q, err=%v; want default.toml", current.ProfileName, err)
	}
	if _, err := os.Stat(filepath.Join(paths.Profiles, "work.toml")); !os.IsNotExist(err) {
		t.Fatalf("work profile file still exists after removal: %v", err)
	}
}

func writeShowGenerationFixture(t *testing.T, paths AppPaths, id string, createdAt time.Time, enabled []string, closure, frozen map[string]string) {
	t.Helper()
	generation, err := profilefiles.NewGeneration(enabled, closure, frozen, "work.toml")
	if err != nil {
		t.Fatalf("create generation fixture %s: %v", id, err)
	}
	generation.ID = id
	generation.CreatedAt = createdAt
	generation.Digest, err = profilefiles.Digest(generation)
	if err != nil {
		t.Fatalf("digest generation fixture %s: %v", id, err)
	}
	content, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatalf("encode generation fixture %s: %v", id, err)
	}
	path, err := profilefiles.ManifestPath(paths.Profiles, "work.toml", id)
	if err != nil {
		t.Fatalf("resolve generation fixture path %s: %v", id, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create generation directory: %v", err)
	}
	if err := platform.AtomicWriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write generation fixture %s: %v", id, err)
	}
}

func setupProfilesShowHome(t *testing.T) AppPaths {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	paths := platform.PathsForHome(home)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := config.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	writeShowGenerationFixture(t, paths, "showgen1", base.Add(time.Minute),
		[]string{"alpha"}, map[string]string{"alpha": "alpha-artifact"}, map[string]string{})
	writeShowGenerationFixture(t, paths, "showgen2", base.Add(2*time.Minute),
		[]string{"beta", "alpha"},
		map[string]string{"beta": "beta-dir", "alpha": "alpha-dir"},
		map[string]string{"beta": "2.0.0", "alpha": "1.0.0"})
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("showgen2\n"), 0o600); err != nil {
		t.Fatalf("select current generation: %v", err)
	}
	return paths
}

func TestProfilesShowRendersGeneration(t *testing.T) {
	setupProfilesShowHome(t)

	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"profiles", "show", "work"})
	})
	if code != 0 {
		t.Fatalf("profiles show work exit code=%d, want 0; stdout=%q", code, stdout)
	}
	for _, want := range []string{
		"Generation: showgen2 (current)",
		"Created: 2026-01-02 03:06:05 UTC",
		"Enabled:",
		"  beta",
		"  alpha",
		"Closure:",
		"  alpha -> alpha-dir",
		"  beta -> beta-dir",
		"Frozen:",
		"  alpha -> 1.0.0",
		"  beta -> 2.0.0",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("profiles show output missing %q:\n%s", want, stdout)
		}
	}
	if strings.Index(stdout, "alpha -> alpha-dir") > strings.Index(stdout, "beta -> beta-dir") {
		t.Errorf("closure entries are not sorted by name:\n%s", stdout)
	}

	// Numeric selector is 1-based chronological; exact ID also works.
	for _, argv := range [][]string{
		{"profiles", "show", "work", "1"},
		{"profiles", "show", "work", "showgen1"},
	} {
		code, stdout := captureOutputFile(t, &os.Stdout, func() int {
			return runCLI(context.Background(), argv)
		})
		if code != 0 || !strings.Contains(stdout, "Generation: showgen1") || strings.Contains(stdout, "(current)") {
			t.Fatalf("%v exit=%d stdout=%q; want showgen1 without current marker", argv, code, stdout)
		}
	}

	code, _ = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles", "show", "work", "99"})
	})
	if code == 0 {
		t.Fatalf("profiles show work 99 succeeded, want failure")
	}
}

func TestProfilesShowJSON(t *testing.T) {
	setupProfilesShowHome(t)
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--json", "profiles", "show", "work", "2"})
	})
	if code != 0 {
		t.Fatalf("--json profiles show exit code=%d, want 0; stdout=%q", code, stdout)
	}
	for _, want := range []string{`"id": "showgen2"`, `"alpha": "alpha-dir"`, `"beta": "2.0.0"`} {
		if !strings.Contains(stdout, want) {
			t.Errorf("profiles show --json output missing %q:\n%s", want, stdout)
		}
	}
}

func TestProfilesPruneGCFlag(t *testing.T) {
	paths := setupProfilesShowHome(t)
	// Add a third (current) generation so keeping 1 prunes 2.
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	writeShowGenerationFixture(t, paths, "showgen3", base.Add(3*time.Minute),
		[]string{"alpha"}, map[string]string{"alpha": "alpha-dir"}, map[string]string{})
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("showgen3\n"), 0o600); err != nil {
		t.Fatalf("select current generation: %v", err)
	}
	orphan := filepath.Join(paths.Store, "orphan-artifact")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatalf("create orphan store dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "payload"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write orphan payload: %v", err)
	}

	// --gc is accepted by the parser for profiles prune.
	options, err := parseArguments([]string{"profiles", "prune", "work", "1", "--gc"})
	if err != nil || !options.gc {
		t.Fatalf("parse --gc for profiles prune: gc=%v err=%v", options.gc, err)
	}

	beforeGens, _, err := config.ListProfileGenerations(paths, "work")
	if err != nil {
		t.Fatalf("list generations before prune --gc: %v", err)
	}

	// Dry-run previews both prune and GC without mutating anything.
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"profiles", "prune", "work", "1", "--gc", "--dry-run"})
	})
	if code != 0 {
		t.Fatalf("dry-run prune --gc exit code=%d, want 0; stdout=%q", code, stdout)
	}
	for _, want := range []string{fmt.Sprintf("Would prune %d", len(beforeGens)-1), "Would clean 1 items"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("dry-run prune --gc output missing %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("dry-run prune --gc removed orphan store dir: %v", err)
	}
	if gens, _, err := config.ListProfileGenerations(paths, "work"); err != nil || len(gens) != len(beforeGens) {
		t.Fatalf("dry-run prune --gc changed generations: len=%d err=%v, want %d", len(gens), err, len(beforeGens))
	}

	// Real run prunes, then GC reclaims the orphan and prints its report.
	code, stdout = captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"profiles", "prune", "work", "1", "--gc"})
	})
	if code != 0 {
		t.Fatalf("prune --gc exit code=%d, want 0; stdout=%q", code, stdout)
	}
	for _, want := range []string{fmt.Sprintf("Pruned %d profile generations; 1 remain", len(beforeGens)-1), "Cleaned 1 items"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("prune --gc output missing %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("prune --gc left orphan store dir: stat err=%v", err)
	}
	if gens, current, err := config.ListProfileGenerations(paths, "work"); err != nil || len(gens) != 1 || current != "showgen3" {
		t.Fatalf("after prune --gc generations=%d current=%q err=%v; want 1 and showgen3", len(gens), current, err)
	}
}

func TestProfilesPruneGCRejectedElsewhere(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, argv := range [][]string{
		{"--gc", "env", "list"},
		{"--gc", "profiles", "list"},
		{"--gc", "profiles", "generations", "work"},
		{"--gc", "store", "gc"},
	} {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), argv)
		})
		if code != 2 {
			t.Errorf("%v exit code=%d, want 2; stderr=%q", argv, code, stderr)
		}
		if !strings.Contains(stderr, "--gc") {
			t.Errorf("%v stderr %q does not mention --gc", argv, stderr)
		}
	}
}
