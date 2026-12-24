package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProfileLifecycleUseDefaultRemoveAndPrune(t *testing.T) {
	paths := sandboxPaths(t)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles", "rollback", "default", "999"})
	})
	if code != 2 || !strings.Contains(stderr, "Profile generation was not found.") ||
		strings.Contains(stderr, "Profile was not found.") {
		t.Fatalf("rollback unknown generation = (%d, %q), want generation-specific error", code, stderr)
	}

	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}

	if err := config.SetDefaultProfile(paths, "work"); err != nil {
		t.Fatalf("set work as default: %v", err)
	}
	if err := app.UseProfile(paths, "work"); err != nil {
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
	removed, err := app.PruneProfileGenerations(paths, "work", 2)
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
	if err := app.RemoveProfile(paths, "work"); err != nil {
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
	paths := sandboxPathsForHome(t, home)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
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
		"beta",
		"alpha",
		"Closure:",
		"Frozen:",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("profiles show output missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "alpha-dir") || strings.Contains(stdout, "beta-dir") {
		t.Errorf("profiles show output should hide closure hashes without --debug:\n%s", stdout)
	}
	closureSection := stdout[strings.Index(stdout, "Closure:"):strings.Index(stdout, "Frozen:")]
	if strings.Index(closureSection, "alpha") > strings.Index(closureSection, "beta") {
		t.Errorf("closure entries are not sorted by name:\n%s", stdout)
	}

	code, stdoutDebug := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--debug", "profiles", "show", "work"})
	})
	if code != 0 {
		t.Fatalf("--debug profiles show work exit code=%d, want 0; stdout=%q", code, stdoutDebug)
	}
	for _, want := range []string{
		"alpha -> alpha-dir",
		"beta -> beta-dir",
		"alpha -> 1.0.0",
		"beta -> 2.0.0",
	} {
		if !strings.Contains(stdoutDebug, want) {
			t.Errorf("--debug profiles show output missing %q:\n%s", want, stdoutDebug)
		}
	}

	// Numeric selector is effective seq (B9: InstallProfile's seed
	// generation holds seq 1; legacy fixtures showgen1/showgen2 derive
	// virtual seqs 2/3 after collision-shifting); exact ID also works.
	for _, argv := range [][]string{
		{"profiles", "show", "work", "2"},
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
	// B9: InstallProfile's seed generation holds seq 1; showgen2 is seq 3.
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--json", "profiles", "show", "work", "3"})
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

func TestProfilesListJSONNamesMatchText(t *testing.T) {
	setupProfilesShowHome(t)
	code, stdoutJSON := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--json", "profiles", "list"})
	})
	if code != 0 {
		t.Fatalf("profiles list --json exit=%d stdout=%q", code, stdoutJSON)
	}
	var parsed struct {
		Profiles []string `json:"profiles"`
		Current  string   `json:"current"`
		Default  string   `json:"default"`
	}
	if err := json.Unmarshal([]byte(stdoutJSON), &parsed); err != nil {
		t.Fatalf("invalid json %q: %v", stdoutJSON, err)
	}
	code, textOut := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"profiles", "list"})
	})
	if code != 0 {
		t.Fatalf("profiles list exit=%d", code)
	}
	for _, name := range parsed.Profiles {
		if strings.HasSuffix(name, ".toml") {
			t.Errorf("json profile name %q still carries .toml suffix", name)
		}
		if !strings.Contains(textOut, name) {
			t.Errorf("json profile name %q missing from text output %q", name, textOut)
		}
	}
	if len(parsed.Profiles) == 0 {
		t.Fatalf("expected at least one profile in %s", stdoutJSON)
	}
	for _, field := range []string{parsed.Current, parsed.Default} {
		if strings.HasSuffix(field, ".toml") {
			t.Errorf("json current/default %q still carries .toml suffix", field)
		}
	}
	// Names are sorted bare names matching the text listing.
	for i := 1; i < len(parsed.Profiles); i++ {
		if parsed.Profiles[i-1] >= parsed.Profiles[i] {
			t.Errorf("json profiles not sorted: %v", parsed.Profiles)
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

	// Real run without -y in non-interactive mode (keep=3 so nothing
	// prunes): the GC half is refused (same confirmation as store gc)
	// and the orphan survives.
	code, stdout, stderr := runCaptureBoth(t, []string{"profiles", "prune", "work", "9", "--gc"})
	if code == 0 {
		t.Fatalf("prune --gc without -y exit=%d want refusal; stdout=%q", code, stdout)
	}
	if !strings.Contains(stderr, "run with -y to confirm") {
		t.Fatalf("prune --gc refusal stderr missing -y hint: %q", stderr)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("prune --gc without -y collected the orphan despite refused confirmation: %v", err)
	}
	if gens, _, err := config.ListProfileGenerations(paths, "work"); err != nil || len(gens) != len(beforeGens) {
		t.Fatalf("refused prune --gc changed generations: len=%d err=%v, want %d", len(gens), err, len(beforeGens))
	}

	// With -y: GC proceeds, reclaims the orphan, prints its report.
	code, stdout = captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"profiles", "prune", "work", "1", "--gc", "-y"})
	})
	if code != 0 {
		t.Fatalf("prune --gc -y exit code=%d, want 0; stdout=%q", code, stdout)
	}
	for _, want := range []string{"Cleaned 1 items"} {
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
	t.Setenv("PREFIX", t.TempDir())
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

func TestEnvCommandsUseCurrentProfileAndCanTargetInactiveProfileExplicitly(t *testing.T) {
	artifacts := map[string][]byte{
		"alpha":    makeTestPackage(t, "alpha", "1.0.0", nil, []byte("#!/bin/sh\necho alpha\n")),
		"beta-old": makeTestPackage(t, "beta", "1.0.0", nil, []byte("#!/bin/sh\necho beta 1\n")),
		"beta-new": makeTestPackage(t, "beta", "2.0.0", nil, []byte("#!/bin/sh\necho beta 2\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#beta#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install default profile fixture: %v", err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	if err := app.UpdateProfileWithPlanWithOptions(paths, "work", true, app.ExecutionOptions{}, nil); err != nil {
		t.Fatalf("load work profile: %v", err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#alpha#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install into current work profile: %v", err)
	}
	current, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	defaultSettings, err := config.LoadDefaultSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if current.ProfileName != "work.toml" || len(current.Enabled) != 1 || current.Enabled[0] != "main#alpha#1.0.0" {
		t.Fatalf("env install did not target current profile: %#v", current)
	}
	if len(defaultSettings.Enabled) != 1 || defaultSettings.Enabled[0] != "main#beta#1.0.0" {
		t.Fatalf("install into current profile mutated default profile: %#v", defaultSettings.Enabled)
	}
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(paths, "main#all#latest", "default", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("update inactive default profile explicitly: %v", err)
	}
	current, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	defaultSettings, err = config.LoadDefaultSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if current.ProfileName != "work.toml" || len(current.Enabled) != 1 || current.Enabled[0] != "main#alpha#1.0.0" {
		t.Fatalf("updating inactive profile switched or changed current profile: %#v", current)
	}
	if len(defaultSettings.Enabled) != 1 || defaultSettings.Enabled[0] != "main#beta#2.0.0" {
		t.Fatalf("explicit inactive-profile update did not update default root: %#v", defaultSettings.Enabled)
	}
	if err := app.SetFreezeForProfile(paths, "beta#2.0.0", "default", true); err != nil {
		t.Fatalf("freeze package in inactive profile: %v", err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if db.ProfileFrozen["default.toml"]["beta"] != "2.0.0" || len(db.ProfileFrozen["work.toml"]) != 0 {
		t.Fatalf("freeze state leaked between profiles: %#v", db.ProfileFrozen)
	}
	if err := app.SetFreezeForProfile(paths, "beta#2.0.0", "default", false); err != nil {
		t.Fatalf("unfreeze package in inactive profile: %v", err)
	}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(paths, []string{"beta#2.0.0"}, "default", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("remove package from inactive profile: %v", err)
	}
	defaultSettings, err = config.LoadDefaultSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(defaultSettings.Enabled) != 0 {
		t.Fatalf("remove did not clear target profile root: %#v", defaultSettings.Enabled)
	}
	current, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(paths.Bin, "alpha")); err != nil {
		t.Fatalf("current profile command disappeared after inactive update: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(paths.Bin, "beta")); !os.IsNotExist(err) {
		t.Fatalf("inactive profile command was exposed in current PATH: %v", err)
	}
}

// PROFILE-P1: conflicting duplicate roots are no longer silently
// repaired by profiles update (the old NormalizeSettings max-pick
// behavior for gated ops); the gate refuses and leaves the file
// untouched for the user to fix.
func TestProfilesUpdateRefusesConflictingCurrentProfileRoots(t *testing.T) {
	artifacts := map[string][]byte{
		"python-310": makeTestPackage(t, "python", "3.10.0", nil, []byte("#!/bin/sh\necho python 3.10\n")),
		"python-312": makeTestPackage(t, "python", "3.12.0", nil, []byte("#!/bin/sh\necho python 3.12\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#python#3.10.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install initial Python: %v", err)
	}
	profile, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile.ProfilePath, []byte(settingsformat.EncodeProfileTOML([]string{"python#3.10.0", "python#3.12.0"})), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"profiles", "update"}); code == 0 {
		t.Fatalf("profiles update applied conflicting duplicate roots, want gate refusal (exit 0)")
	}
	updated, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	profileRaw, err := os.ReadFile(updated.ProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	// Refusal is atomic: both conflicting entries remain for the
	// user to fix; nothing was silently max-picked or rewritten.
	if !strings.Contains(string(profileRaw), "python#3.10.0") || !strings.Contains(string(profileRaw), "python#3.12.0") {
		t.Fatalf("profile file changed on gate refusal: %s", profileRaw)
	}
}

func TestEnvRemoveKeepsStoreArtifactReferencedByAnotherProfile(t *testing.T) {
	artifact := makeTestPackage(t, "shared", "1.0.0", nil, []byte("#!/bin/sh\necho shared\n"))
	server := newTestRepository(t, map[string][]byte{"shared": artifact})
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#shared#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#shared#1.0.0"}, "work", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	dir := db.ProfileClosures["default.toml"]["shared"]
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(paths, []string{"shared#1.0.0"}, "default", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, dir)); err != nil {
		t.Fatalf("Store artifact was removed while work profile still references it: %v", err)
	}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(paths, []string{"shared#1.0.0"}, "work", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Retained generations pin artifacts after their current closures
	// stop referencing them; pruning history makes them collectible.
	if _, err := os.Stat(filepath.Join(paths.Store, dir)); err != nil {
		t.Fatalf("Store artifact must survive while retained generations reference it: %v", err)
	}
	for _, profile := range []string{"default", "work"} {
		if _, err := app.PruneProfileGenerations(paths, profile, 1); err != nil {
			t.Fatalf("prune %s generations: %v", profile, err)
		}
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.RunStoreGC(paths, db, false); err != nil {
		t.Fatalf("collect Store after pruning generations: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, dir)); !os.IsNotExist(err) {
		t.Fatalf("Store artifact remains after all profile history was pruned: %v", err)
	}
}

// --- BUG-04: launcher cleanup on prune / profile removal ---

func writeLauncherGenFixture(t *testing.T, paths platform.AppPaths, profile, genID string) string {
	t.Helper()
	path, err := profilefiles.LauncherPath(paths.Profiles, profile, genID, "demo")
	if err != nil {
		t.Fatalf("resolve launcher path for %s: %v", genID, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create launcher dir %s: %v", genID, err)
	}
	content := []byte("#!/bin/sh\nexec '/store/demo/payload/bin/demo' \"$@\"\n")
	if err := platform.AtomicWriteFile(path, content, 0o755); err != nil {
		t.Fatalf("write launcher %s: %v", genID, err)
	}
	return path
}

func setupLauncherProfileFixture(t *testing.T, paths platform.AppPaths) []string {
	t.Helper()
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("load profile database: %v", err)
	}
	profileSettings, err := config.LoadNamedSettings(paths, "work")
	if err != nil {
		t.Fatalf("load work settings: %v", err)
	}
	ids := []string{"testgen0", "testgen1", "testgen2"}
	for index, id := range ids {
		generation, err := profilefiles.NewGeneration(profileSettings.Enabled, db.ProfileClosures["work.toml"], db.ProfileFrozen["work.toml"], "work.toml")
		if err != nil {
			t.Fatalf("create generation fixture %s: %v", id, err)
		}
		generation.ID = id
		generation.CreatedAt = time.Now().UTC().Add(time.Duration(index+1) * time.Minute)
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
		writeLauncherGenFixture(t, paths, "work.toml", id)
	}
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("testgen2\n"), 0o600); err != nil {
		t.Fatalf("select current generation: %v", err)
	}
	return ids
}

func TestPruneAndRemoveProfileCleanUpLaunchers(t *testing.T) {
	paths := sandboxPaths(t)
	ids := setupLauncherProfileFixture(t, paths)
	launcherPaths := make(map[string]string, len(ids))
	for _, id := range ids {
		p, err := profilefiles.LauncherPath(paths.Profiles, "work.toml", id, "demo")
		if err != nil {
			t.Fatal(err)
		}
		launcherPaths[id] = p
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("precondition: launcher %s missing: %v", p, err)
		}
	}
	before, _, err := config.ListProfileGenerations(paths, "work")
	if err != nil {
		t.Fatal(err)
	}
	removed, err := app.PruneProfileGenerations(paths, "work", 1)
	if err != nil || removed != len(before)-1 {
		t.Fatalf("prune removed %d generations, err=%v; want %d (launcher deletes must not inflate count)", removed, err, len(before)-1)
	}
	for _, id := range []string{"testgen0", "testgen1"} {
		if _, err := os.Lstat(launcherPaths[id]); !os.IsNotExist(err) {
			t.Fatalf("pruned generation %s launcher leaked at %s: stat err=%v", id, launcherPaths[id], err)
		}
		if _, err := os.Lstat(filepath.Dir(launcherPaths[id])); !os.IsNotExist(err) {
			t.Fatalf("pruned generation %s launcher dir leaked at %s: stat err=%v", id, filepath.Dir(launcherPaths[id]), err)
		}
	}
	if _, err := os.Lstat(launcherPaths["testgen2"]); err != nil {
		t.Fatalf("retained (current) generation launcher was deleted: %v", err)
	}

	if err := app.RemoveProfile(paths, "work"); err != nil {
		t.Fatalf("remove work profile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Profiles, "work.toml")); !os.IsNotExist(err) {
		t.Fatalf("work profile file still exists after removal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Profiles, "work")); !os.IsNotExist(err) {
		t.Fatalf("profile directory tree (incl. launchers/) leaked after removal: stat err=%v", err)
	}
}

func TestPruneRejectsSymlinkedLauncher(t *testing.T) {
	paths := sandboxPaths(t)
	setupLauncherProfileFixture(t, paths)
	outside := filepath.Join(t.TempDir(), "outside-demo")
	if err := os.WriteFile(outside, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	pruned, err := profilefiles.LauncherPath(paths.Profiles, "work.toml", "testgen0", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(pruned); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, pruned); err != nil {
		t.Fatal(err)
	}
	if _, err := app.PruneProfileGenerations(paths, "work", 1); err == nil {
		t.Fatal("prune followed/deleted a symlinked launcher; want error")
	}
	if raw, err := os.ReadFile(outside); err != nil || string(raw) != "keep me" {
		t.Fatalf("symlink target outside profiles was harmed: %q err=%v", raw, err)
	}
	manifest, err := profilefiles.ManifestPath(paths.Profiles, "work.toml", "testgen0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(manifest); err != nil {
		t.Fatalf("manifest was deleted despite rejected prune: %v", err)
	}
}

func TestRollbackToRetainedGenerationRegeneratesLaunchersAfterPrune(t *testing.T) {
	artifacts := map[string][]byte{
		"alpha": makeTestPackage(t, "alpha", "1.0.0", nil, []byte("#!/bin/sh\necho alpha\n")),
		"beta":  makeTestPackage(t, "beta", "1.0.0", nil, []byte("#!/bin/sh\necho beta\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#alpha#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install alpha: %v", err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#beta#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install beta: %v", err)
	}
	generations, currentID, err := config.ListProfileGenerations(paths, "default")
	if err != nil {
		t.Fatal(err)
	}
	var alphaGen string
	for _, g := range generations {
		if len(g.Enabled) == 1 && g.Enabled[0] == "main#alpha#1.0.0" {
			alphaGen = g.ID
		}
	}
	if alphaGen == "" || alphaGen == currentID {
		t.Fatalf("alpha generation %q not found distinct from current %q in %#v", alphaGen, currentID, generations)
	}
	// Prune keeping all but the oldest generation: alphaGen retained, its
	// launchers must survive; the current generation's launchers too.
	keep := len(generations) - 1
	if keep < 2 {
		keep = len(generations)
	}
	if _, err := app.PruneProfileGenerations(paths, "default", keep); err != nil {
		t.Fatalf("prune retaining alpha generation: %v", err)
	}
	alphaLauncher, err := app.ProfileLauncherPath(paths, "default.toml", alphaGen, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(alphaLauncher); err != nil {
		t.Fatalf("retained generation launcher missing after prune: %v", err)
	}
	// Prove regeneration: remove retained launchers, then rollback onto
	// that generation must recreate them deterministically (commit path).
	if err := os.RemoveAll(filepath.Dir(alphaLauncher)); err != nil {
		t.Fatal(err)
	}
	if err := app.RollbackProfileWithPlan(paths, "default", alphaGen, nil); err != nil {
		t.Fatalf("rollback to retained generation after prune: %v", err)
	}
	if info, err := os.Lstat(alphaLauncher); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("rollback did not regenerate launcher %s: info=%v err=%v", alphaLauncher, info, err)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if settings.GenerationID != alphaGen {
		t.Fatalf("after rollback GenerationID=%q, want %q", settings.GenerationID, alphaGen)
	}
}

// LEG-03 regression (police must-fix): a digest-sealed generation
// manifest whose Enabled uses the pre-1.0.1 name==version spelling must
// (a) pass store.ValidateProfileGeneration, (b) survive an end-to-end
// config rollback to that generation (load named settings + generation
// activation via app.RollbackProfileWithPlan, the same level as
// TestRollbackToRetainedGenerationRegeneratesLaunchersAfterPrune), and
// (c) remain byte-for-byte unmutated (its digest still validates and its
// Enabled still spells alpha==1.0.0 after the rollback). The fixture is
// a real installed generation re-sealed with the == spelling and a
// digest recomputed over it — exactly what a pre-1.0.1 snowman wrote.
func TestRollbackToLegacyEnabledSealedGeneration(t *testing.T) {
	artifacts := map[string][]byte{
		"alpha": makeTestPackage(t, "alpha", "1.0.0", nil, []byte("#!/bin/sh\necho alpha\n")),
		"beta":  makeTestPackage(t, "beta", "1.0.0", nil, []byte("#!/bin/sh\necho beta\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#alpha#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install alpha: %v", err)
	}
	generations, _, err := config.ListProfileGenerations(paths, "default")
	if err != nil {
		t.Fatal(err)
	}
	var alphaGen string
	for _, g := range generations {
		if len(g.Enabled) == 1 && g.Enabled[0] == "main#alpha#1.0.0" {
			alphaGen = g.ID
		}
	}
	if alphaGen == "" {
		t.Fatalf("alpha generation not found in %#v", generations)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, "default.toml", alphaGen)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := profilefiles.ReadManifest(manifestPath, "default.toml", alphaGen)
	if err != nil {
		t.Fatal(err)
	}
	// Re-seal with the legacy spelling, digest computed over it.
	generation.Enabled = []string{"alpha==1.0.0"}
	generation.Digest, err = profilefiles.Digest(generation)
	if err != nil {
		t.Fatalf("digest legacy generation: %v", err)
	}
	sealed, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatalf("encode legacy generation: %v", err)
	}
	if err := platform.AtomicWriteFile(manifestPath, sealed, 0o644); err != nil {
		t.Fatal(err)
	}
	sealedBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sealedBytes), "alpha==1.0.0") {
		t.Fatalf("precondition: sealed manifest does not carry == spelling: %q", sealedBytes)
	}

	// (a) Validation level (police probe, mechanically): the sealed ==
	// generation validates and validation does not mutate the slice.
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ValidateProfileGeneration(paths, generation, db); err != nil {
		t.Fatalf("legacy sealed generation validation: %v", err)
	}
	if len(generation.Enabled) != 1 || generation.Enabled[0] != "alpha==1.0.0" {
		t.Fatalf("validation mutated sealed Enabled: %#v", generation.Enabled)
	}

	// Move current state past the legacy generation (every load now
	// passes with the == manifest as the active pointer under
	// ARCH-06 B1-lite — R1+R2 win, manifest subordinate), then roll
	// back to it end-to-end.
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#beta#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install beta: %v", err)
	}
	if err := app.RollbackProfileWithPlan(paths, "default", alphaGen, nil); err != nil {
		t.Fatalf("rollback to legacy sealed generation: %v", err)
	}

	// (c) Sealed manifest untouched: same bytes, digest revalidates,
	// == spelling intact (migration happens on copies/in memory only).
	afterBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != string(sealedBytes) {
		t.Fatalf("rollback mutated sealed manifest bytes:\nbefore: %q\nafter:  %q", sealedBytes, afterBytes)
	}
	reread, err := profilefiles.ReadManifest(manifestPath, "default.toml", alphaGen)
	if err != nil {
		t.Fatalf("reread sealed manifest: %v", err)
	}
	digest, err := profilefiles.Digest(reread)
	if err != nil {
		t.Fatal(err)
	}
	if digest != reread.Digest {
		t.Fatalf("sealed manifest digest no longer validates: %q != %q", digest, reread.Digest)
	}
	if len(reread.Enabled) != 1 || reread.Enabled[0] != "alpha==1.0.0" {
		t.Fatalf("sealed manifest Enabled mutated: %#v", reread.Enabled)
	}

	// (b) Rollback activated it: active settings are canonical # form.
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if settings.GenerationID != alphaGen {
		t.Fatalf("after rollback GenerationID=%q, want %q", settings.GenerationID, alphaGen)
	}
	if len(settings.Enabled) != 1 || settings.Enabled[0] != "alpha#1.0.0" {
		t.Fatalf("after rollback Enabled=%#v, want [alpha#1.0.0]", settings.Enabled)
	}
}
