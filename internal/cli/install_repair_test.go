package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/store"
)

func TestDependencyAlternativeFailureDoesNotLeakPartialPlan(t *testing.T) {
	artifacts := map[string][]byte{
		"app":     makeTestPackage(t, "app", "1.0.0", []string{"badalt | goodalt"}, []byte("#!/bin/sh\necho app\n")),
		"badalt":  makeTestPackage(t, "badalt", "1.0.0", []string{"missingdep"}, []byte("#!/bin/sh\necho bad\n")),
		"goodalt": makeTestPackage(t, "goodalt", "1.0.0", nil, []byte("#!/bin/sh\necho good\n")),
	}
	server := newTestRepository(t, artifacts)
	defer server.Close()
	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#app#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatalf("dependency alternative install failed: %v", err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := currentProfileDatabase(t, paths, db).Packages["goodalt"]; !exists {
		t.Fatal("second dependency alternative was not installed")
	}
	if _, exists := currentProfileDatabase(t, paths, db).Packages["badalt"]; exists {
		t.Fatal("failed first dependency alternative leaked into committed install plan")
	}
}

func TestDependencyResolutionPreservesCause(t *testing.T) {
	root := makeTestPackage(t, "root", "1.0.0", []string{"missing"}, []byte("payload"))
	server := newTestRepository(t, map[string][]byte{"root": root})
	defer server.Close()
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}}
	err := app.ResolvePackage(sandboxPaths(t), settings, store.EmptyDatabase(), app.NewPackagePlan(), "main", "root", "1.0.0", false)
	if !isApplicationError(err, "dependency_not_found") || !strings.Contains(err.Error(), "root requires missing") {
		t.Fatalf("current dependency failure context changed: %v", err)
	}
	var cause *applicationError
	if !errors.As(errors.Unwrap(err), &cause) || cause.Code != "dependency_not_found" {
		t.Fatalf("dependency error did not retain its typed lookup cause: %#v (%v)", cause, err)
	}
}

func TestEnvInstallMissingPackageDoesNotStartResolverProgress(t *testing.T) {
	artifact := makeTestPackage(t, "present", "1.0.0", nil, []byte("#!/bin/sh\necho present\n"))
	server := newTestRepository(t, map[string][]byte{"present": artifact})
	defer server.Close()
	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "fixture", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	resolveStarted := false
	legacyStarted := false
	opts := app.ExecutionOptions{OnResolveStart: func() { resolveStarted = true }}
	err := app.EnvInstallManyForProfileWithProgressWithOptions(
		paths,
		[]string{"fixture#imvalidpackage672636hbs#latest"},
		"",
		opts,
		func() { legacyStarted = true },
		nil,
	)
	if err == nil {
		t.Fatal("expected missing package to fail")
	}
	if resolveStarted || legacyStarted {
		t.Fatalf("resolver progress started for missing package: OnResolveStart=%v onStart=%v", resolveStarted, legacyStarted)
	}
}

func TestEnvInstallLatestPersistsResolvedConcreteVersion(t *testing.T) {
	artifact := makeTestPackage(t, "neofetch", "1.2.3", nil, []byte("#!/bin/sh\necho neofetch\n"))
	server := newTestRepository(t, map[string][]byte{"neofetch": artifact})
	defer server.Close()
	paths := sandboxPaths(t)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#neofetch#latest"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Enabled) != 1 || settings.Enabled[0] != "main#neofetch#1.2.3" {
		t.Fatalf("latest was not persisted as a concrete resolved version: %#v", settings.Enabled)
	}
	var repeatedInstall app.PackageInstallPlan
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#neofetch#latest"}, "", app.ExecutionOptions{}, nil, func(plan app.PackageInstallPlan) {
		repeatedInstall = plan
	}); err != nil {
		t.Fatalf("repeating latest install failed: %v", err)
	}
	if len(repeatedInstall.Changes) != 0 || !repeatedInstall.HadPrevious || repeatedInstall.Root.Name != "neofetch" || repeatedInstall.Root.Dir != repeatedInstall.Previous.Dir || repeatedInstall.ExplicitlyAdded {
		t.Fatalf("repeat install did not produce an already-installed result: %#v", repeatedInstall)
	}
}

func TestEnvInstallRepairsMissingStoreArtifact(t *testing.T) {
	artifact := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho demo\n"))
	server := newTestRepository(t, map[string][]byte{"demo": artifact})
	defer server.Close()

	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "main#demo#1.0.0"}); code != 0 {
		t.Fatalf("initial install failed with exit code %d", code)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	dir := db.Artifacts[db.ProfileClosures["default.toml"]["demo"]].Dir
	if err := os.RemoveAll(filepath.Join(paths.Store, dir)); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "main#demo#latest"}); code != 0 {
		t.Fatalf("repair install failed with exit code %d", code)
	}
	if err := store.VerifyStoredPackage(paths, db.Artifacts[dir]); err != nil {
		t.Fatalf("repair did not restore missing Store artifact: %v", err)
	}
}

func TestSetUpdateRepairsMissingTransitiveDependencyForInstalledRoot(t *testing.T) {
	artifacts := map[string][]byte{
		"leaf":  makeTestPackage(t, "leaf", "1.0.0", nil, []byte("#!/bin/sh\necho leaf\n")),
		"child": makeTestPackage(t, "child", "1.0.0", []string{"leaf"}, []byte("#!/bin/sh\necho child\n")),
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
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	leaf := currentProfileDatabase(t, paths, db).Packages["leaf"]
	if err := os.RemoveAll(filepath.Join(paths.Store, leaf.Dir)); err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateProfileWithPlanWithOptions(paths, "", true, app.ExecutionOptions{}, nil); err != nil {
		t.Fatalf("set update failed to repair missing transitive dependency: %v", err)
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := currentProfileDatabase(t, paths, db).Packages["leaf"]; !ok {
		t.Fatal("set update did not reinstall the missing transitive dependency")
	}
	if err := store.VerifyStoredPackage(paths, currentProfileDatabase(t, paths, db).Packages["leaf"]); err != nil {
		t.Fatalf("reinstalled transitive dependency failed store verification: %v", err)
	}
	if len(settings.Enabled) != 1 || settings.Enabled[0] != "main#app#1.0.0" {
		t.Fatalf("sync unexpectedly modified enabled targets: %#v", settings.Enabled)
	}
}

func TestSetUpdateRepairsFromPreviouslySelectedRepository(t *testing.T) {
	firstArtifact := makeTestPackage(t, "tool", "1.0.0", nil, []byte("#!/bin/sh\necho first\n"))
	secondArtifact := makeTestPackage(t, "tool", "1.0.0", nil, []byte("#!/bin/sh\necho second\n"))
	first := newTestRepository(t, map[string][]byte{"tool": firstArtifact})
	defer first.Close()
	second := newTestRepository(t, map[string][]byte{"tool": secondArtifact})
	defer second.Close()
	paths := sandboxPaths(t)
	settings := Settings{
		Channels: []Channel{{Name: "first", URL: first.URL}, {Name: "second", URL: second.URL}},
		Enabled:  []string{},
	}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"second#tool#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	installed := currentProfileDatabase(t, paths, db).Packages["tool"]
	if installed.Source != "second" {
		t.Fatalf("explicit repository source was not recorded: %q", installed.Source)
	}
	entrypoint := filepath.Join(paths.Store, installed.Dir, "payload", "bin", "tool")
	if err := os.WriteFile(entrypoint, []byte("corrupt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateProfileWithPlanWithOptions(paths, "", true, app.ExecutionOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	updated := currentProfileDatabase(t, paths, db).Packages["tool"]
	content, err := os.ReadFile(filepath.Join(paths.Store, updated.Dir, "payload", "bin", "tool"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "echo second") {
		t.Fatalf("repair did not prefer the package's original source repository: %q", content)
	}
}
