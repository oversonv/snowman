package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
)

// ATOMIC-P4: multi-profile env update prepares (downloads) all jobs
// first, then switches. A fault injected at the SECOND profile's
// switch must roll the already-committed first profile back to its
// previous generation: both selectors, closures, declarations and
// the active bin link end exactly at the pre-update state.
func TestEnvUpdateMidSwitchFailureRestoresPreviousGenerations(t *testing.T) {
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
	install := func(profile string) {
		t.Helper()
		if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, profile, app.ExecutionOptions{}, nil, nil); err != nil {
			t.Fatalf("install into %q: %v", profile, err)
		}
	}
	install("")
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}
	install("work")

	prevPointers := map[string]string{}
	for _, profile := range []string{"default.toml", "work.toml"} {
		id, err := profilefiles.ReadCurrent(paths.Profiles, profile)
		if err != nil || id == "" {
			t.Fatalf("precondition: %s pointer = %q, %v", profile, id, err)
		}
		prevPointers[profile] = id
	}
	dbBefore := loadDB(t, paths)
	linkBefore, err := os.Readlink(filepath.Join(paths.Bin, "demo"))
	if err != nil {
		t.Fatalf("precondition: bin/demo link: %v", err)
	}

	injected := errors.New("injected switch fault")
	err = app.UpdateEnvironmentForProfileWithPlanWithOptions(paths, "main#demo#latest", "", app.ExecutionOptions{
		ProfileCommitHook: func(profileName string) error {
			if profileName == "work.toml" {
				return injected
			}
			return nil
		},
	}, nil, nil)
	if !errors.Is(err, injected) {
		t.Fatalf("env update error = %v, want injected fault", err)
	}

	// Both profiles fully on the OLD generation: selector, closure
	// and declaration consistent — never mixed.
	for _, profile := range []string{"default.toml", "work.toml"} {
		id, err := profilefiles.ReadCurrent(paths.Profiles, profile)
		if err != nil {
			t.Fatal(err)
		}
		if id != prevPointers[profile] {
			t.Fatalf("%s pointer = %q after rollback, want previous %q", profile, id, prevPointers[profile])
		}
		named, err := config.LoadNamedSettings(paths, strings.TrimSuffix(profile, ".toml"))
		if err != nil {
			t.Fatal(err)
		}
		for _, enabled := range named.Enabled {
			if strings.Contains(enabled, "2.0.0") {
				t.Fatalf("%s declaration moved to %q despite failed switch", profile, enabled)
			}
		}
	}
	db := loadDB(t, paths)
	for _, profile := range []string{"default.toml", "work.toml"} {
		dir := db.ProfileClosures[profile]["demo"]
		if dir == "" || dir != dbBefore.ProfileClosures[profile]["demo"] {
			t.Fatalf("%s closure = %q after rollback, want pre-update %q", profile, dir, dbBefore.ProfileClosures[profile]["demo"])
		}
		if pkg := db.Artifacts[dir]; pkg.Version != "1.0.0" {
			t.Fatalf("%s demo version = %q after rollback, want 1.0.0", profile, pkg.Version)
		}
	}
	if linkAfter, err := os.Readlink(filepath.Join(paths.Bin, "demo")); err != nil || linkAfter != linkBefore {
		t.Fatalf("bin/demo link = %q, %v; want pre-update %q", linkAfter, err, linkBefore)
	}
	if _, err := os.Lstat(paths.Transaction); !os.IsNotExist(err) {
		t.Fatalf("transaction journal left behind after rollback: stat err=%v", err)
	}
}

// ATOMIC-P4 / Phase 3 interplay: the DB write in a commit is a
// derived cache. Simulating a lost/stale cache (revert store.json to
// its pre-commit bytes after the new generation sealed) must heal on
// the next load via manifest-wins reconciliation — in memory only:
// the load itself performs no write (file bytes unchanged).
func TestStaleDatabaseCacheHealsFromSealedManifestOnLoad(t *testing.T) {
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
	install := func(spec string) {
		t.Helper()
		if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{spec}, "", app.ExecutionOptions{}, nil, nil); err != nil {
			t.Fatalf("install %s: %v", spec, err)
		}
	}
	install("main#demo#1.0.0")
	staleBytes, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	install("main#demo#2.0.0")
	committedDB := loadDB(t, paths)
	v2Dir := committedDB.ProfileClosures["default.toml"]["demo"]
	if v2Dir == "" || committedDB.Artifacts[v2Dir].Version != "2.0.0" {
		t.Fatalf("precondition: committed closure not on v2: %#v", committedDB.ProfileClosures["default.toml"])
	}
	genAfter, err := profilefiles.ReadCurrent(paths.Profiles, "default.toml")
	if err != nil || genAfter == "" {
		t.Fatalf("precondition: pointer = %q, %v", genAfter, err)
	}

	// Revert the cache to its pre-commit bytes (simulates a crash /
	// lost DB write after the pointer moved).
	if err := os.WriteFile(paths.Database, staleBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	healed, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("load with stale cache: %v", err)
	}
	if got := healed.ProfileClosures["default.toml"]["demo"]; got != v2Dir {
		t.Fatalf("healed closure demo = %q, want sealed v2 dir %q (manifest-wins)", got, v2Dir)
	}
	// Read-only load: the stale file on disk is untouched by the load.
	afterBytes, err := os.ReadFile(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != string(staleBytes) {
		t.Fatal("load rewrote store.json; loads must stay write-free")
	}
	// Selector still names the sealed new generation.
	if id, err := profilefiles.ReadCurrent(paths.Profiles, "default.toml"); err != nil || id != genAfter {
		t.Fatalf("pointer after heal = %q, %v; want %q", id, err, genAfter)
	}
}
