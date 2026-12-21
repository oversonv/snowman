package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/store"
)

func loadDB(t *testing.T, paths AppPaths) Database {
	t.Helper()
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// Freeze pins the package globally in the store without removing it
// from any profile closure or Enabled set; unfreeze clears the global
// pin and every per-profile pin.
func TestFreezeIsGlobalAndKeepsProfileMembership(t *testing.T) {
	artifact := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho demo\n"))
	server := newTestRepository(t, map[string][]byte{"demo": artifact})
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	settingsBefore, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	dbBefore := loadDB(t, paths)
	dirBefore := dbBefore.ProfileClosures[settingsBefore.ProfileName]["demo"]
	if dirBefore == "" {
		t.Fatal("installed closure missing demo")
	}

	if err := app.SetFreezeForProfile(paths, "demo#1.0.0", "", true); err != nil {
		t.Fatal(err)
	}
	db := loadDB(t, paths)
	if db.FrozenPackages["demo"] != "1.0.0" {
		t.Fatalf("global freeze registry not set: %#v", db.FrozenPackages)
	}
	if db.ProfileFrozen[settingsBefore.ProfileName]["demo"] != "1.0.0" {
		t.Fatalf("per-profile freeze pin missing (dual write): %#v", db.ProfileFrozen)
	}
	settingsAfter, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if !store.SameStrings(settingsAfter.Enabled, settingsBefore.Enabled) {
		t.Fatalf("freeze changed Enabled: before=%#v after=%#v", settingsBefore.Enabled, settingsAfter.Enabled)
	}
	if got := db.ProfileClosures[settingsBefore.ProfileName]["demo"]; got != dirBefore {
		t.Fatalf("freeze changed profile closure: before=%q after=%q", dirBefore, got)
	}
	lines := app.FrozenPackageLines(db, settingsBefore.ProfileName)
	if len(lines) != 1 || lines[0] != "demo#1.0.0" {
		t.Fatalf("frozen list = %#v, want [demo#1.0.0]", lines)
	}
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"env", "frozen"})
	})
	if code != 0 || !strings.Contains(stdout, "demo#1.0.0") {
		t.Fatalf("env frozen exit=%d stdout=%q", code, stdout)
	}

	if err := app.SetFreezeForProfile(paths, "demo#1.0.0", "", false); err != nil {
		t.Fatal(err)
	}
	db = loadDB(t, paths)
	if _, ok := db.FrozenPackages["demo"]; ok {
		t.Fatalf("unfreeze left global pin: %#v", db.FrozenPackages)
	}
	if _, ok := db.ProfileFrozen[settingsBefore.ProfileName]["demo"]; ok {
		t.Fatalf("unfreeze left per-profile pin: %#v", db.ProfileFrozen)
	}
	if lines := app.FrozenPackageLines(db, settingsBefore.ProfileName); len(lines) != 0 {
		t.Fatalf("frozen list after unfreeze = %#v, want empty", lines)
	}
}

// Freeze requires only physical presence in the store: a store-only
// artifact (no profile references it at the pinned version) can be
// frozen globally without writing an invalid per-profile pin.
func TestFreezeStoreOnlyArtifact(t *testing.T) {
	artifacts := map[string][]byte{
		"v1": makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho v1\n")),
		"v2": makeTestPackage(t, "demo", "2.0.0", nil, []byte("#!/bin/sh\necho v2\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#2.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	// v1 is now a store-only artifact; the profile holds v2.
	if err := app.SetFreezeForProfile(paths, "demo#1.0.0", "", true); err != nil {
		t.Fatal(err)
	}
	db := loadDB(t, paths)
	if db.FrozenPackages["demo"] != "1.0.0" {
		t.Fatalf("global pin for store-only artifact missing: %#v", db.FrozenPackages)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := db.ProfileFrozen[settings.ProfileName]["demo"]; ok {
		t.Fatalf("per-profile pin written for a version the profile does not hold: %#v", db.ProfileFrozen)
	}
	if len(settings.Enabled) != 1 || settings.Enabled[0] != "main#demo#2.0.0" {
		t.Fatalf("freeze changed Enabled: %#v", settings.Enabled)
	}
}

// Store-wide env update: two profiles on v1 plus a distinct
// store-only v1 artifact all move to v2; prior generations keep old
// artifacts available for rollback. Dry-run writes nothing.
func TestEnvUpdateStoreWideAcrossProfilesAndStoreOnly(t *testing.T) {
	mainArtifacts := map[string][]byte{
		"v1": makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho v1\n")),
		"v2": makeTestPackage(t, "demo", "2.0.0", nil, []byte("#!/bin/sh\necho v2\n")),
	}
	mainServer := newTestRepository(t, mainArtifacts)
	defer mainServer.Close()
	altServer := newTestRepository(t, map[string][]byte{
		"v1-alt": makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho v1 alt\n")),
	})
	defer altServer.Close()

	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{
		{Name: "main", URL: mainServer.URL},
		{Name: "second", URL: altServer.URL},
	}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	install := func(spec, profile string) {
		t.Helper()
		if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{spec}, profile, app.ExecutionOptions{}, nil, nil); err != nil {
			t.Fatalf("install %s into %q: %v", spec, profile, err)
		}
	}
	install("main#demo#1.0.0", "")
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}
	install("main#demo#1.0.0", "work")
	// Distinct store-only v1 artifact: install it in a throwaway
	// profile, then remove that profile (artifact stays in store).
	if err := app.InstallProfile(paths, "temp"); err != nil {
		t.Fatal(err)
	}
	install("second#demo#1.0.0", "temp")
	if err := app.RemoveProfile(paths, "temp"); err != nil {
		t.Fatal(err)
	}

	dbBefore := loadDB(t, paths)
	mainV1Dir := dbBefore.ProfileClosures["default.toml"]["demo"]
	workV1Dir := dbBefore.ProfileClosures["work.toml"]["demo"]
	if mainV1Dir == "" || workV1Dir == "" {
		t.Fatalf("both profiles must reference demo v1: %#v", dbBefore.ProfileClosures)
	}
	var altV1Dir string
	for dir, pkg := range dbBefore.Artifacts {
		if pkg.Name == "demo" && pkg.Version == "1.0.0" && dir != mainV1Dir {
			altV1Dir = dir
		}
	}
	if altV1Dir == "" {
		t.Fatalf("expected a distinct store-only v1 artifact: %#v", dbBefore.Artifacts)
	}
	if store.ArtifactReferencedByClosure(dbBefore.ProfileClosures, altV1Dir) {
		t.Fatal("alt v1 artifact must be store-only before update")
	}

	// Dry-run: plan only, zero writes/deletes.
	dbBytesBefore, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	storeListing := func() []string {
		entries, err := os.ReadDir(paths.Store)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		return names
	}
	listingBefore := storeListing()
	var dryPlan app.EnvUpdatePlan
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(paths, "main#demo#latest", "", app.ExecutionOptions{DryRun: true}, nil, func(plan app.EnvUpdatePlan) { dryPlan = plan }); err != nil {
		t.Fatalf("dry-run update: %v", err)
	}
	if len(dryPlan.Frozen) != 0 {
		t.Fatalf("dry-run reported frozen skips: %#v", dryPlan.Frozen)
	}
	foundChange := false
	for _, ch := range dryPlan.Changes {
		if ch.Package.Name == "demo" && ch.Package.Version == "2.0.0" {
			foundChange = true
		}
	}
	if !foundChange {
		t.Fatalf("dry-run plan lacks demo 2.0.0 change: %#v", dryPlan.Changes)
	}
	dbBytesAfter, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(dbBytesBefore) != string(dbBytesAfter) {
		t.Fatal("dry-run update modified store.json")
	}
	if got := storeListing(); strings.Join(got, ",") != strings.Join(listingBefore, ",") {
		t.Fatalf("dry-run update changed store dir: before=%#v after=%#v", listingBefore, got)
	}

	// Real update.
	var plan app.EnvUpdatePlan
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(paths, "main#demo#latest", "", app.ExecutionOptions{}, nil, func(p app.EnvUpdatePlan) { plan = p }); err != nil {
		t.Fatalf("store-wide update: %v", err)
	}
	if len(plan.Frozen) != 0 {
		t.Fatalf("unexpected frozen skips: %#v", plan.Frozen)
	}
	db := loadDB(t, paths)
	for _, profile := range []string{"default.toml", "work.toml"} {
		dir := db.ProfileClosures[profile]["demo"]
		if dir == "" || dir == mainV1Dir {
			t.Fatalf("profile %s closure not moved to v2: dir=%q", profile, dir)
		}
		pkg := db.Artifacts[dir]
		if pkg.Version != "2.0.0" {
			t.Fatalf("profile %s demo version = %q, want 2.0.0", profile, pkg.Version)
		}
		named, err := config.LoadNamedSettings(paths, strings.TrimSuffix(profile, ".toml"))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, enabled := range named.Enabled {
			if enabled == "main#demo#2.0.0" {
				found = true
			}
		}
		if !found {
			t.Fatalf("profile %s Enabled not moved to main#demo#2.0.0: %#v", profile, named.Enabled)
		}
	}
	if _, err := os.Stat(filepath.Join(paths.Store, mainV1Dir)); err != nil {
		t.Fatalf("main v1 artifact must survive while referenced by profile history: %v", err)
	}
	if _, ok := db.Artifacts[mainV1Dir]; !ok {
		t.Fatal("main v1 artifact record must survive while referenced by profile history")
	}
	if _, err := os.Stat(filepath.Join(paths.Store, altV1Dir)); !os.IsNotExist(err) {
		t.Fatalf("artifact with no remaining profile history should be removed, stat err=%v", err)
	}
	if _, ok := db.Artifacts[altV1Dir]; ok {
		t.Fatal("artifact with no remaining profile history should have no store record")
	}
}

// A frozen package is skipped by store-wide update and reported
// explicitly (plan + CLI output), staying on the pinned version.
func TestEnvUpdateSkipsFrozenAndReports(t *testing.T) {
	artifacts := map[string][]byte{
		"v1": makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho v1\n")),
		"v2": makeTestPackage(t, "demo", "2.0.0", nil, []byte("#!/bin/sh\necho v2\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "work", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.SetFreezeForProfile(paths, "demo#1.0.0", "", true); err != nil {
		t.Fatal(err)
	}

	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"env", "update", "main#demo#latest"})
	})
	if code != 0 {
		t.Fatalf("env update exit=%d stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "Skipped frozen:") || !strings.Contains(stdout, "demo") || !strings.Contains(stdout, "1.0.0") {
		t.Fatalf("update output must explicitly report the frozen skip, got %q", stdout)
	}
	db := loadDB(t, paths)
	for _, profile := range []string{"default.toml", "work.toml"} {
		dir := db.ProfileClosures[profile]["demo"]
		if pkg := db.Artifacts[dir]; pkg.Version != "1.0.0" {
			t.Fatalf("frozen profile %s moved to %q, want pinned 1.0.0", profile, pkg.Version)
		}
	}
}

// An old store.json without frozen_packages loads fine and the map
// is normalized (non-nil) on load.
func TestOldStoreJSONWithoutFrozenPackagesLoads(t *testing.T) {
	artifact := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho demo\n"))
	server := newTestRepository(t, map[string][]byte{"demo": artifact})
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	db := loadDB(t, paths)
	db.FrozenPackages = nil
	raw, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "frozen_packages") {
		t.Fatalf("precondition: marshaled old-format db must lack frozen_packages: %s", raw)
	}
	if err := os.WriteFile(paths.Database, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("old store.json without frozen_packages must load: %v", err)
	}
	if reloaded.FrozenPackages == nil {
		t.Fatal("FrozenPackages must be normalized to a non-nil map on load")
	}
	if len(reloaded.Artifacts) == 0 {
		t.Fatal("old store.json lost artifacts on load")
	}
}
