package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	"os"
	"path/filepath"
	"testing"
)

// ARCH-06 B1-lite (orchestrator D1): R1 Enabled + R2 closures are
// authoritative for CURRENT state; a generation manifest that no
// longer matches them is a subordinate snapshot and its divergence
// no longer bricks load. (Pre-B1 this test asserted rejection; see
// .audit/fixers/ARCH-06.md §10 for the documented-winner change.)
func TestEnsureProfileClosureGenerationIntentDriftR2Wins(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	profilePath, err := config.ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML([]string{"demo#1.0.0", "tool#1.0.0"})), 0o644); err != nil {
		t.Fatal(err)
	}
	demo := writeIntegrityFixturePackage(t, paths, "demo")
	tool := writeIntegrityFixturePackage(t, paths, "tool")
	settings := Settings{ProfileName: "default.toml", Enabled: []string{"demo#1.0.0", "tool#1.0.0"}}
	db := store.EmptyDatabase()
	db.Artifacts[demo.Dir], db.Artifacts[tool.Dir] = demo, tool
	db.ProfileClosures[settings.ProfileName] = map[string]string{"demo": demo.Dir, "tool": tool.Dir}
	generation, err := profilefiles.NewGeneration(settings.Enabled, db.ProfileClosures[settings.ProfileName], db.ProfileFrozen[settings.ProfileName], settings.ProfileName)
	if err != nil {
		t.Fatal(err)
	}
	generationPath, err := profilefiles.ManifestPath(paths.Profiles, settings.ProfileName, generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	generationData, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(generationPath, generationData, 0o644); err != nil {
		t.Fatal(err)
	}
	settings.GenerationID = generation.ID
	// Drift R1+R2 together away from the sealed generation: drop demo
	// from both. Under B1-lite this load must succeed with R2 winning.
	db.ProfileClosures[settings.ProfileName] = map[string]string{"tool": tool.Dir}
	settings.Enabled = []string{"tool#1.0.0"}
	before, err := os.ReadFile(generationPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("B1-lite: drifted intent must load with R2 winning: %v", err)
	}
	packages := store.PackagesForProfile(db, settings.ProfileName)
	if len(packages) != 1 || packages["tool"].Dir != tool.Dir {
		t.Fatalf("R2 must win for current state, got %+v", packages)
	}
	if _, present := packages["demo"]; present {
		t.Fatalf("demo must not be resurrected from the stale manifest: %+v", packages)
	}
	after, err := os.ReadFile(generationPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("load must not mutate the sealed manifest:\nbefore=%s\nafter=%s", before, after)
	}
}

func writeIntegrityFixturePackage(t *testing.T, paths AppPaths, name string) InstalledPackage {
	t.Helper()
	version := "1.0.0"
	dir := "fixture-" + name + "-" + version
	root := filepath.Join(paths.Store, dir)
	if err := os.MkdirAll(filepath.Join(root, "payload", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(fmt.Sprintf("[package]\nname = %q\nversion = %q\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [%q]\n", name, version, "payload/bin/"+name))
	payload := []byte("#!/bin/sh\nexit 0\n")
	digest := sha256.Sum256(payload)
	checksums := []byte(hex.EncodeToString(digest[:]) + "  payload/bin/" + name + "\n")
	for path, data := range map[string][]byte{
		filepath.Join(root, "package.toml"):         manifest,
		filepath.Join(root, "checksums.sha256"):     checksums,
		filepath.Join(root, "payload", "bin", name): payload,
	} {
		mode := os.FileMode(0o644)
		if filepath.Base(path) == name {
			mode = 0o755
		}
		if err := platform.AtomicWriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	return InstalledPackage{
		Name: name, Version: version, Dir: dir, Source: "fixture",
		Dependencies: []string{}, Entrypoints: []string{"payload/bin/" + name},
		Files: []string{"package.toml", "checksums.sha256", "payload/bin/" + name},
		Modes: map[string]uint32{"package.toml": 0o644, "checksums.sha256": 0o644, "payload/bin/" + name: 0o755},
	}
}
