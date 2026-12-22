package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
)

func TestInstallFreezeSetUpdateAndRemove(t *testing.T) {
	artifacts := map[string][]byte{
		"1.0.0":       makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho v1\n")),
		"2.0.0":       makeTestPackage(t, "demo", "2.0.0", nil, []byte("#!/bin/sh\necho v2\n")),
		"1.0.0-child": makeTestPackage(t, "child", "1.0.0", []string{"demo>=1.0.0"}, []byte("#!/bin/sh\necho child\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#2.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	installed := currentProfileDatabase(t, paths, db).Packages["demo"]
	if installed.Version != "2.0.0" || installed.Source != "main" || len(installed.Files) < 3 {
		t.Fatalf("unexpected installed record: %#v", installed)
	}
	if err := store.VerifyStoredPackage(paths, installed); err != nil {
		t.Fatalf("installed package failed integrity verification: %v", err)
	}
	extraFile := filepath.Join(paths.Store, installed.Dir, "payload", "share", "untracked")
	if err := os.MkdirAll(filepath.Dir(extraFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extraFile, []byte("untracked"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyStoredPackage(paths, installed); err == nil {
		t.Fatal("untracked files in the store must fail integrity verification")
	}
	if err := os.Remove(extraFile); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err == nil {
		t.Fatal("env install must not perform a downgrade")
	}
	linkPath := filepath.Join(paths.Bin, "demo")
	linkTarget, err := os.Readlink(linkPath)
	profile, profileErr := config.LoadSettings(paths)
	if profileErr != nil {
		t.Fatal(profileErr)
	}
	wantLink, linkErr := app.ProfileLauncherPath(paths, profile.ProfileName, profile.GenerationID, "demo")
	// ENV-ROOTS: farm link string is through .farm/current; it must
	// resolve (via the active env root) to the generation launcher.
	wantThrough := filepath.Join(paths.Profiles, ".farm", "current", "bin", "demo")
	resolvedLink, resolveErr := filepath.EvalSymlinks(linkPath)
	if err != nil || linkErr != nil || linkTarget != wantThrough || resolveErr != nil || resolvedLink != wantLink {
		t.Fatalf("binary link was not created correctly: got %q (resolved %q), want through %q -> launcher %q; read=%v launcher=%v resolve=%v", linkTarget, resolvedLink, wantThrough, wantLink, err, linkErr, resolveErr)
	}
	linkInfo, err := os.Stat(linkPath)
	if err != nil || !linkInfo.Mode().IsRegular() || linkInfo.Mode().Perm()&0o111 == 0 {
		t.Fatalf("binary link does not resolve to an executable file: %#v %v", linkInfo, err)
	}
	if err := app.SetFreezeForProfile(paths, "demo#2.0.0", "", true); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err == nil {
		t.Fatal("frozen package version change must be rejected")
	}
	entrypoint := filepath.Join(paths.Store, installed.Dir, "payload", "bin", "demo")
	if err := os.WriteFile(entrypoint, []byte("corrupt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#2.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("same-version repair of a frozen package failed: %v", err)
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if !store.IsPackageFrozen(db, profile.ProfileName, "demo", "2.0.0") {
		t.Fatal("repairing the same version must preserve freeze state")
	}
	if err := app.SetFreezeForProfile(paths, "demo#2.0.0", "", false); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#child#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(paths, []string{"demo#2.0.0"}, "", app.ExecutionOptions{}, nil, nil); err == nil {
		t.Fatal("dependency package should not be removable")
	}
	if err := app.SetFreezeForProfile(paths, "demo#2.0.0", "", true); err != nil {
		t.Fatal(err)
	}
	activeProfile, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(activeProfile.ProfilePath, []byte(settingsformat.EncodeProfileTOML([]string{"child#1.0.0", "demo#1.0.0"})), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateProfileWithPlanWithOptions(paths, "", true, app.ExecutionOptions{}, nil); err == nil {
		t.Fatal("set update must respect freeze")
	}
	if err := platform.AtomicWriteFile(activeProfile.ProfilePath, []byte(settingsformat.EncodeProfileTOML(activeProfile.Enabled)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.SetFreezeForProfile(paths, "demo#2.0.0", "", false); err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(activeProfile.ProfilePath, []byte(settingsformat.EncodeProfileTOML([]string{"child#1.0.0", "demo#1.0.0"})), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateProfileWithPlanWithOptions(paths, "", true, app.ExecutionOptions{}, nil); err != nil {
		t.Fatalf("set update failed: %T %#v", err, err)
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if got := currentProfileDatabase(t, paths, db).Packages["demo"].Version; got != "1.0.0" {
		t.Fatalf("set update did not perform manifest downgrade: got %s", got)
	}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(paths, []string{"demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err == nil {
		t.Fatal("dependency package should still be protected after downgrade")
	}
}

func TestEnvInstallAndRemoveAcceptMultiplePackages(t *testing.T) {
	artifacts := map[string][]byte{
		"figlet": makeTestPackage(t, "figlet", "2.2.5-3", nil, []byte("#!/bin/sh\necho figlet\n")),
		"eza":    makeTestPackage(t, "eza", "0.20.0", nil, []byte("#!/bin/sh\necho eza\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "main#figlet#2.2.5-3", "main#eza#latest"}); code != 0 {
		t.Fatalf("multi-package install failed with exit code %d", code)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if !store.SameStrings(settings.Enabled, []string{"main#eza#0.20.0", "main#figlet#2.2.5-3"}) {
		t.Fatalf("multi-package install did not enable both roots: %#v", settings.Enabled)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "figlet#latest", "eza#latest"}); code != 0 {
		t.Fatalf("multi-package remove failed with exit code %d", code)
	}
	settings, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Enabled) != 0 {
		t.Fatalf("multi-package remove left enabled roots: %#v", settings.Enabled)
	}
}

func TestInstallingNewVersionKeepsOldArtifactAndEnvUpdateAllTargetsEnabledRoot(t *testing.T) {
	artifacts := map[string][]byte{
		"python-old": makeTestPackage(t, "python", "3.14.0", nil, []byte("#!/bin/sh\necho python 3.14\n")),
		"python-new": makeTestPackage(t, "python", "3.15.2", nil, []byte("#!/bin/sh\necho python 3.15\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "fixture", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"fixture#python#3.14.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install old Python: %v", err)
	}
	oldSettings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	oldGeneration := oldSettings.GenerationID
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"fixture#python#3.15.2"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install new Python: %v", err)
	}
	current, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(current.Enabled) != 1 || current.Enabled[0] != "fixture#python#3.15.2" {
		t.Fatalf("expected only new Python version to be enabled, got %#v", current.Enabled)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	oldArtifactFound := false
	for _, pkg := range db.Artifacts {
		if pkg.Name == "python" && pkg.Version == "3.14.0" {
			oldArtifactFound = true
		}
	}
	if !oldArtifactFound {
		t.Fatal("installing Python 3.15.2 removed Python 3.14.0 from the store database")
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, current.ProfileName, oldGeneration)
	if err != nil {
		t.Fatalf("resolve previous generation path: %v", err)
	}
	if _, err := profilefiles.ReadManifest(manifestPath, current.ProfileName, oldGeneration); err != nil {
		t.Fatalf("previous profile generation no longer references the old environment: %v", err)
	}
	var update app.EnvUpdatePlan
	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(paths, "fixture#all#latest", "", app.ExecutionOptions{}, nil, func(plan app.EnvUpdatePlan) { update = plan }); err != nil {
		t.Fatalf("update all failed: %v", err)
	}
	if update.TargetCount != 1 || len(update.Changes) != 0 {
		t.Fatalf("update all should inspect only the one enabled Python root, got %#v", update)
	}
}

func TestEnvUpdateRetainsPreviousArtifactForRollback(t *testing.T) {
	artifacts := map[string][]byte{
		"python-old": makeTestPackage(t, "python", "3.14.0", nil, []byte("#!/bin/sh\necho python 3.14\n")),
		"python-new": makeTestPackage(t, "python", "3.15.2", nil, []byte("#!/bin/sh\necho python 3.15\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{
		Channels: []Channel{{Name: "fixture", URL: server.URL}},
		Enabled:  []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"fixture#python#3.14.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("install old Python: %v", err)
	}
	oldSettings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	oldDir := loadDB(t, paths).ProfileClosures[oldSettings.ProfileName]["python"]
	if oldDir == "" {
		t.Fatal("old Python artifact is missing from initial profile closure")
	}

	if err := app.UpdateEnvironmentForProfileWithPlanWithOptions(paths, "fixture#python#latest", "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("update Python: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, oldDir)); err != nil {
		t.Fatalf("update deleted artifact still referenced by rollback generation: %v", err)
	}
	db := loadDB(t, paths)
	if _, ok := db.Artifacts[oldDir]; !ok {
		t.Fatal("update deleted database record still referenced by rollback generation")
	}

	if err := app.RollbackProfileWithPlan(paths, "default", oldSettings.GenerationID, nil); err != nil {
		t.Fatalf("rollback to pre-update generation: %v", err)
	}
	rolledBack := loadDB(t, paths)
	if got := rolledBack.ProfileClosures[oldSettings.ProfileName]["python"]; got != oldDir {
		t.Fatalf("rollback closure = %q, want pre-update artifact %q", got, oldDir)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, oldDir)); err != nil {
		t.Fatalf("rollback artifact is unavailable after update: %v", err)
	}
}

func TestEnvInstallRemoveAndReinstallUpdatesEnabledAndCommandLinks(t *testing.T) {
	artifact := makeTestPackage(t, "neofetch", "1.0.0", nil, []byte("#!/bin/sh\nprintf 'neofetch fixture\\n'\n"))
	server := newTestRepository(t, map[string][]byte{"neofetch": artifact})
	defer server.Close()

	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}

	install := func() {
		t.Helper()
		if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#neofetch#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
			t.Fatalf("install failed: %v", err)
		}
	}
	assertEnabled := func(want bool) {
		t.Helper()
		got, err := config.LoadSettings(paths)
		if err != nil {
			t.Fatal(err)
		}
		if want && (len(got.Enabled) != 1 || got.Enabled[0] != "main#neofetch#1.0.0") {
			t.Fatalf("package was not recorded in enabled: %#v", got.Enabled)
		}
		if !want && len(got.Enabled) != 0 {
			t.Fatalf("package remains in enabled after removal: %#v", got.Enabled)
		}
	}
	assertLink := func(want bool) {
		t.Helper()
		path := filepath.Join(paths.Bin, "neofetch")
		_, err := os.Lstat(path)
		if want && err != nil {
			settings, settingsErr := config.LoadSettings(paths)
			db, databaseErr := store.LoadDatabase(paths.Database)
			launcher := ""
			entrypoint := ""
			if settingsErr == nil && databaseErr == nil {
				if pkg, ok := currentProfileDatabase(t, paths, db).Packages["neofetch"]; ok {
					launcher, _ = app.ProfileLauncherPath(paths, settings.ProfileName, settings.GenerationID, "neofetch")
					entrypoint = filepath.Join(paths.Store, pkg.Dir, "payload", "bin", "neofetch")
				}
			}
			_, launcherErr := os.Stat(launcher)
			_, entrypointErr := os.Stat(entrypoint)
			t.Fatalf("enabled package command link is missing: link=%v launcher=%s (%v) entrypoint=%s (%v) settings=%v database=%v", err, launcher, launcherErr, entrypoint, entrypointErr, settingsErr, databaseErr)
		}
		if !want && !os.IsNotExist(err) {
			t.Fatalf("disabled package command link still exists: %v", err)
		}
	}

	install()
	assertEnabled(true)
	assertLink(true)
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	entrypoint := filepath.Join(paths.Store, currentProfileDatabase(t, paths, db).Packages["neofetch"].Dir, "payload", "bin", "neofetch")
	if err := os.Chmod(entrypoint, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyStoredPackage(paths, currentProfileDatabase(t, paths, db).Packages["neofetch"]); err == nil {
		t.Fatal("store verification accepted changed executable permissions")
	}
	if err := app.ReconcileCommandLinks(paths, db, settings); err != nil {
		t.Fatalf("reconcile with invalid entrypoint failed: %v", err)
	}
	assertLink(false)
	if err := app.UpdateProfileWithPlanWithOptions(paths, "", true, app.ExecutionOptions{}, nil); err != nil {
		t.Fatalf("set update did not repair invalid executable permissions: %v", err)
	}
	assertLink(true)
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyStoredPackage(paths, currentProfileDatabase(t, paths, db).Packages["neofetch"]); err != nil {
		t.Fatalf("set update did not restore valid package permissions: %v", err)
	}

	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(paths, []string{"neofetch#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	assertEnabled(false)
	assertLink(false)
	removedDir := currentProfileDatabase(t, paths, db).Packages["neofetch"].Dir
	if _, err := app.PruneProfileGenerations(paths, "default", 1); err != nil {
		t.Fatalf("prune generations: %v", err)
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.RunStoreGC(paths, db, false); err != nil {
		t.Fatalf("run store GC: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, removedDir)); !os.IsNotExist(err) {
		t.Fatalf("removed package still exists in Store: %v", err)
	}
	// Reinstalling the exact same version must restore the target state and
	// must not depend on stale database records or stale command symlinks.
	install()
	assertEnabled(true)
	assertLink(true)

	settings, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	settings.Enabled = []string{}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.ReconcileCommandLinks(paths, db, settings); err != nil {
		t.Fatalf("disabled command reconciliation failed: %v", err)
	}
	assertLink(false)
	t.Setenv("PATH", paths.Bin)
	if _, err := exec.LookPath("neofetch"); err == nil {
		t.Fatal("a package absent from enabled must not be discoverable through PATH")
	}
}

func TestDependencyPackagesDoNotPublishCommandsUnlessEnabled(t *testing.T) {
	artifacts := map[string][]byte{
		"child": makeTestPackage(t, "child", "1.0.0", nil, []byte("#!/bin/sh\necho child\n")),
		"app":   makeTestPackage(t, "app", "1.0.0", []string{"child"}, []byte("#!/bin/sh\necho app\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#app#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "main#app#1.0.0" {
		t.Fatalf("only the explicitly installed root package should be enabled: %#v", loaded.Enabled)
	}
	for _, name := range []string{"app", "child"} {
		_, statErr := os.Lstat(filepath.Join(paths.Bin, name))
		if name == "app" && statErr != nil {
			t.Fatalf("root package command was not published: %v", statErr)
		}
		if name == "child" && !os.IsNotExist(statErr) {
			t.Fatalf("dependency command must remain disabled: %v", statErr)
		}
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := currentProfileDatabase(t, paths, db).Packages["child"]; !ok {
		t.Fatal("dependency package should still be installed in the store")
	}
}
