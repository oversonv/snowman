package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
)

// PROFILE-P1 integration tests (fixture style of env_seed_closure_test.go).

func writeRawProfileEnabled(t *testing.T, fix seedClosureFixture, specs []string) string {
	t.Helper()
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	if err := os.WriteFile(settings.ProfilePath, []byte(settingsformat.EncodeProfileTOML(specs)), 0o644); err != nil {
		t.Fatalf("write raw profile: %v", err)
	}
	return settings.ProfilePath
}

func profileGateHashTree(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		if rel == "debug.log" || strings.HasSuffix(rel, ".lock") {
			return nil
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	sort.Strings(files)
	for _, rel := range files {
		full := filepath.Join(root, rel)
		var data []byte
		if info, statErr := os.Lstat(full); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			// ENV-ROOTS: record link targets (.farm/current, env/bin
			// links) instead of following them — `current` points at a
			// directory and must not be read as a file.
			target, linkErr := os.Readlink(full)
			if linkErr != nil {
				t.Fatalf("readlink %s: %v", rel, linkErr)
			}
			data = []byte("link:" + target)
		} else if readData, err := os.ReadFile(full); err != nil {
			t.Fatalf("read %s: %v", rel, err)
		} else {
			data = readData
		}
		sum := sha256.Sum256(data)
		h.Write([]byte(rel + "\x00" + hex.EncodeToString(sum[:]) + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func updateProfile(t *testing.T, fix seedClosureFixture) error {
	t.Helper()
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	return app.UpdateProfileWithPlanWithOptions(fix.paths, "", true, opts, nil)
}

func TestProfileGateDuplicateVersionsRefusedAtomically(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("phase 1 install pkga#1.0.0: %v", err)
	}
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "a2": fix.spkgA2, "b": fix.spkgB})
	writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkga#2.0.0"})
	before := profileGateHashTree(t, fix.paths.Root)

	err := updateProfile(t, fix)
	if err == nil {
		t.Fatal("profiles update with duplicate pkga versions succeeded, want refusal")
	}
	if !strings.Contains(err.Error(), "duplicate package in profile: pkga#1.0.0 and pkga#2.0.0") {
		t.Fatalf("error = %v, want detail naming both entries verbatim", err)
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("store/profile tree changed on gate refusal (profiles update)")
	}

	// env install refuses the same profile, also atomically.
	if _, err := fix.install(t, "fixture#pkgb#1.0.0"); err == nil {
		t.Fatal("env install with duplicate pkga versions succeeded, want refusal")
	} else if !strings.Contains(err.Error(), "duplicate package in profile") {
		t.Fatalf("env install error = %v, want duplicate detail", err)
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("store/profile tree changed on gate refusal (env install)")
	}

	// env remove refuses too.
	removeOpts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(fix.paths, []string{"pkga#1.0.0"}, "", removeOpts, nil, nil); err == nil {
		t.Fatal("env remove with duplicate pkga versions succeeded, want refusal")
	} else if !strings.Contains(err.Error(), "duplicate package in profile") {
		t.Fatalf("env remove error = %v, want duplicate detail", err)
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("store/profile tree changed on gate refusal (env remove)")
	}
}

func TestProfileGateDuplicateIdenticalRefused(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkga#1.0.0"})
	before := profileGateHashTree(t, fix.paths.Root)
	err := updateProfile(t, fix)
	if err == nil || !strings.Contains(err.Error(), "duplicate package in profile: pkga#1.0.0 and pkga#1.0.0") {
		t.Fatalf("profiles update error = %v, want identical-duplicate refusal", err)
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("tree changed on identical-duplicate refusal")
	}
}

func TestProfileGateGrammarErrorsDeferredButLatestRefused(t *testing.T) {
	cases := []struct {
		name    string
		specs   []string
		wantSub string
	}{
		{"no version separator", []string{"pkga"}, "enabled entry must be name#version: pkga"},
		{"empty name", []string{"#1.0.0"}, "enabled entry must be name#version: #1.0.0"},
		{"empty version", []string{"pkga#"}, "enabled entry must be name#version: pkga#"},
		{"latest stored", []string{"pkga#latest"}, "pkga#latest must be a concrete"},
		{"Latest stored mixed case", []string{"pkga#Latest"}, "pkga#Latest must be a concrete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fix := newSeedClosureFixture(t)
			if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
				t.Fatalf("install pkga#1.0.0: %v", err)
			}
			profilePath := writeRawProfileEnabled(t, fix, tc.specs)
			before := profileGateHashTree(t, fix.paths.Root)
			if err := updateProfile(t, fix); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("profiles update error = %v, want substring %q", err, tc.wantSub)
			}
			if strings.Contains(strings.ToLower(tc.wantSub), "concrete") {
				if _, err := fix.install(t, "fixture#pkgb#latest"); err == nil || !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("env install error = %v, want semantic gate refusal %q", err, tc.wantSub)
				}
				if after := profileGateHashTree(t, fix.paths.Root); after != before {
					t.Fatal("tree changed on semantic gate refusal")
				}
				return
			}
			if _, err := fix.install(t, "fixture#pkgb#latest"); err != nil {
				t.Fatalf("env install with malformed staged declaration: %v", err)
			}
			profile, err := os.ReadFile(profilePath)
			if err != nil {
				t.Fatal(err)
			}
			if string(profile) != settingsformat.EncodeProfileTOML(tc.specs) {
				t.Fatalf("malformed declaration was rewritten: %q", profile)
			}
		})
	}
}

// Cloud-facing latest still works when the profile itself is valid
// (also covered by the seed-closure phases, asserted here directly
// against the gate fixture).
func TestCloudLatestRequestWithValidProfileStillWorks(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	if _, err := fix.install(t, "fixture#pkgb#latest"); err != nil {
		t.Fatalf("cloud latest install with valid profile: %v", err)
	}
	if got := fix.installed(t)["pkgb"]; got.Version != "1.0.0" {
		t.Fatalf("pkgb = %+v, want 1.0.0 via latest", got)
	}
}

// profiles update applies staged edits: a manually added concrete
// package gets installed, a manually removed one gets dropped.
func TestProfilesUpdateAppliesStagedEdits(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	// Manual addition (inert until profiles update).
	writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkgb#1.0.0"})
	if _, present := fix.installed(t)["pkgb"]; present {
		t.Fatal("pkgb installed before profiles update applied the manual addition")
	}
	if err := updateProfile(t, fix); err != nil {
		t.Fatalf("profiles update applying manual addition: %v", err)
	}
	if got := fix.installed(t)["pkgb"]; got.Version != "1.0.0" {
		t.Fatalf("pkgb after profiles update = %+v, want installed 1.0.0", got)
	}

	// Manual removal.
	writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0"})
	if err := updateProfile(t, fix); err != nil {
		t.Fatalf("profiles update applying manual removal: %v", err)
	}
	if _, present := fix.installed(t)["pkgb"]; present {
		t.Fatal("pkgb still installed after profiles update applied manual removal")
	}
	if got := fix.installed(t)["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("pkga after removal update = %+v, want still 1.0.0", got)
	}
}

// env install with a staged addition: the requested package
// installs, the manually added one does NOT, a notice is emitted,
// and the committed profile file still contains the manual entry.
func TestEnvInstallIgnoresStagedAddition(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "a2": fix.spkgA2, "b": fix.spkgB})
	profilePath := writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkgb#1.0.0"})

	var warnings []string
	restore := config.SetWarningSink(func(message string) { warnings = append(warnings, message) })
	_, err := fix.install(t, "fixture#pkga#2.0.0")
	restore()
	if err != nil {
		t.Fatalf("env install with staged addition: %v", err)
	}
	if got := fix.installed(t)["pkga"]; got.Version != "2.0.0" {
		t.Fatalf("pkga = %+v, want upgraded 2.0.0 (requested install)", got)
	}
	if _, present := fix.installed(t)["pkgb"]; present {
		t.Fatal("manually added pkgb was installed by env install (should stay staged)")
	}
	foundNotice := false
	for _, w := range warnings {
		if strings.Contains(w, "unapplied changes") && strings.Contains(w, "profiles update") {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatalf("no staged-change notice in warnings %v", warnings)
	}
	committed, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read committed profile: %v", err)
	}
	if !strings.Contains(string(committed), "pkgb#1.0.0") {
		t.Fatalf("committed profile dropped manual addition:\n%s", committed)
	}
	if !strings.Contains(string(committed), "pkga#2.0.0") {
		t.Fatalf("committed profile missing requested install:\n%s", committed)
	}
}

// env install with a staged removal: the manually removed package
// remains installed after an unrelated install.
func TestEnvInstallRetainsStagedRemoval(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	if _, err := fix.install(t, "fixture#pkgb#1.0.0"); err != nil {
		t.Fatalf("install pkgb#1.0.0: %v", err)
	}
	fix.repo.set(t, map[string][]byte{"a2": fix.spkgA2, "b": fix.spkgB})
	// Manually remove pkgb from enabled (staged), keep it installed.
	writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0"})

	var warnings []string
	restore := config.SetWarningSink(func(message string) { warnings = append(warnings, message) })
	_, err := fix.install(t, "fixture#pkga#2.0.0")
	restore()
	if err != nil {
		t.Fatalf("env install with staged removal: %v", err)
	}
	if got := fix.installed(t)["pkga"]; got.Version != "2.0.0" {
		t.Fatalf("pkga = %+v, want upgraded 2.0.0", got)
	}
	if got := fix.installed(t)["pkgb"]; got.Version != "1.0.0" {
		t.Fatalf("pkgb = %+v, want retained installed 1.0.0 after staged removal + unrelated install", got)
	}
	foundNotice := false
	for _, w := range warnings {
		if strings.Contains(w, "unapplied changes") {
			foundNotice = true
		}
	}
	if !foundNotice {
		t.Fatalf("no staged-change notice in warnings %v", warnings)
	}
}

// env remove with a staged addition: removing an installed package
// works, and the manual addition entry is untouched in the file.
func TestEnvRemoveWithStagedAdditionLeavesManualEntry(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	if _, err := fix.install(t, "fixture#pkgb#1.0.0"); err != nil {
		t.Fatalf("install pkgb#1.0.0: %v", err)
	}
	// Staged edit: pkga manually removed from enabled (still
	// installed); removing it explicitly must still work and the
	// remaining pkgb entry must stay in the file.
	profilePath := writeRawProfileEnabled(t, fix, []string{"pkgb#1.0.0"})

	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(fix.paths, []string{"pkga#1.0.0"}, "", opts, nil, nil); err != nil {
		t.Fatalf("env remove with staged edits: %v", err)
	}
	if _, present := fix.installed(t)["pkga"]; present {
		t.Fatal("pkga still installed after remove")
	}
	committed, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read profile after remove: %v", err)
	}
	if !strings.Contains(string(committed), "pkgb#1.0.0") {
		t.Fatalf("profile after remove lost staged/remaining entry:\n%s", committed)
	}
}

// REVIEW-1.8: env update is store-wide and seals generations, so
// it is gated like P1 (upfront-all: target + every profile in the
// store closures). A duplicate enabled list must refuse — real
// and dry-run alike — with nothing committed.
func TestEnvUpdateRefusesDuplicateProfileAtomically(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "a2": fix.spkgA2, "b": fix.spkgB})
	profilePath := writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkga#2.0.0"})
	before := profileGateHashTree(t, fix.paths.Root)

	for _, dryRun := range []bool{false, true} {
		opts := app.ExecutionOptions{ForceRefresh: true, Yes: true, DryRun: dryRun}
		err := app.UpdateEnvironmentForProfileWithPlanWithOptions(fix.paths, "fixture#pkga#latest", "", opts, nil, nil)
		if err == nil {
			t.Fatalf("env update (dryRun=%v) with duplicate pkga versions succeeded, want refusal", dryRun)
		}
		if !strings.Contains(err.Error(), "duplicate package in profile: pkga#1.0.0 and pkga#2.0.0") {
			t.Fatalf("env update (dryRun=%v) error = %v, want detail naming both entries", dryRun, err)
		}
		if !strings.Contains(err.Error(), profilePath) {
			t.Fatalf("env update (dryRun=%v) error = %v, want offending profile path %q", dryRun, err, profilePath)
		}
		if after := profileGateHashTree(t, fix.paths.Root); after != before {
			t.Fatalf("tree changed on env update gate refusal (dryRun=%v)", dryRun)
		}
	}
	if got := fix.installed(t)["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("pkga after refused env update = %+v, want still 1.0.0", got)
	}
}

// REVIEW-1.8: stored "latest" refuses env update too (it would
// otherwise be perpetuated into sealed generations).
func TestEnvUpdateRefusesStoredLatestProfile(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "a2": fix.spkgA2, "b": fix.spkgB})
	profilePath := writeRawProfileEnabled(t, fix, []string{"pkga#latest"})
	before := profileGateHashTree(t, fix.paths.Root)

	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	err := app.UpdateEnvironmentForProfileWithPlanWithOptions(fix.paths, "fixture#pkga#latest", "", opts, nil, nil)
	if err == nil {
		t.Fatal("env update with stored pkga#latest succeeded, want refusal")
	}
	if !strings.Contains(err.Error(), "pkga#latest must be a concrete") {
		t.Fatalf("env update error = %v, want stored-latest detail", err)
	}
	if !strings.Contains(err.Error(), profilePath) {
		t.Fatalf("env update error = %v, want offending profile path %q", err, profilePath)
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("tree changed on env update stored-latest refusal")
	}
}

// REVIEW-1.8: freeze also seals a generation, so it gates the
// target profile; a normal profile still freezes/unfreezes.
func TestFreezeRefusesDuplicateProfileAndWorksNormally(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	// Normal profile: freeze and unfreeze both work.
	if err := app.SetFreezeForProfile(fix.paths, "pkga#1.0.0", "", true); err != nil {
		t.Fatalf("freeze on valid profile: %v", err)
	}
	db, err := store.LoadDatabase(fix.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if db.FrozenPackages["pkga"] != "1.0.0" {
		t.Fatalf("freeze pin missing after valid freeze: %#v", db.FrozenPackages)
	}
	if err := app.SetFreezeForProfile(fix.paths, "pkga#1.0.0", "", false); err != nil {
		t.Fatalf("unfreeze on valid profile: %v", err)
	}

	// Duplicate profile: freeze (and unfreeze) refuse, pin stays off.
	profilePath := writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkga#2.0.0"})
	before := profileGateHashTree(t, fix.paths.Root)
	for _, frozen := range []bool{true, false} {
		err := app.SetFreezeForProfile(fix.paths, "pkga#1.0.0", "", frozen)
		if err == nil {
			t.Fatalf("freeze(frozen=%v) with duplicate pkga versions succeeded, want refusal", frozen)
		}
		if !strings.Contains(err.Error(), "duplicate package in profile: pkga#1.0.0 and pkga#2.0.0") {
			t.Fatalf("freeze(frozen=%v) error = %v, want duplicate detail", frozen, err)
		}
		if !strings.Contains(err.Error(), profilePath) {
			t.Fatalf("freeze(frozen=%v) error = %v, want offending profile path %q", frozen, err, profilePath)
		}
	}
	if after := profileGateHashTree(t, fix.paths.Root); after != before {
		t.Fatal("tree changed on freeze gate refusal")
	}
	db, err = store.LoadDatabase(fix.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := db.FrozenPackages["pkga"]; ok {
		t.Fatalf("freeze pin written despite gate refusal: %#v", db.FrozenPackages)
	}
}

// Read-only physical-store listing must stay profile-independent:
// a profile file with duplicates still loads read-only and the
// store listing works (NormalizeSettings backstop behavior kept
// for non-gated loads).
func TestReadOnlyLoadUnaffectedByDuplicateProfile(t *testing.T) {
	fix := newSeedClosureFixture(t)
	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	fix.repo.set(t, map[string][]byte{"a1": fix.spkgA1, "a2": fix.spkgA2, "b": fix.spkgB})
	writeRawProfileEnabled(t, fix, []string{"pkga#1.0.0", "pkga#2.0.0"})

	settings, err := config.LoadSettingsWithOptions(fix.paths, true)
	if err != nil {
		t.Fatalf("read-only load with duplicate profile: %v", err)
	}
	db, err := store.LoadDatabase(fix.paths.Database)
	if err != nil {
		t.Fatalf("load db: %v", err)
	}
	_ = settings
	lines := app.StorePackageLines(db, settings.ProfileName)
	foundA := false
	for _, line := range lines {
		if strings.HasPrefix(line, "pkga#") {
			foundA = true
		}
	}
	if !foundA {
		t.Fatalf("env list lines %v do not include pkga despite broken profile", lines)
	}
}
