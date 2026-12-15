package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

// writeClosureLightFixture writes a store artifact that passes the strict
// VerifyStoredPackage before any deliberate corruption.
func writeClosureLightFixture(t *testing.T, paths platform.AppPaths, name string) domain.InstalledPackage {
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
		// AtomicWriteFile applies mode exactly regardless of umask,
		// which VerifyStoredPackage checks against pkg.Modes.
		if err := platform.AtomicWriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	return domain.InstalledPackage{
		Name: name, Version: version, Dir: dir, Source: "fixture",
		Dependencies: []string{}, Entrypoints: []string{"payload/bin/" + name},
		Files: []string{"package.toml", "checksums.sha256", "payload/bin/" + name},
		Modes: map[string]uint32{"package.toml": 0o644, "checksums.sha256": 0o644, "payload/bin/" + name: 0o755},
	}
}

func closureLightSetup(t *testing.T) (platform.AppPaths, domain.Database, domain.Settings, domain.InstalledPackage) {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := writeClosureLightFixture(t, paths, "demo")
	settings := domain.Settings{ProfileName: "default.toml", Enabled: []string{"demo#1.0.0"}}
	db := EmptyDatabase()
	db.Artifacts[pkg.Dir] = pkg
	db.ProfileClosures[settings.ProfileName] = map[string]string{"demo": pkg.Dir}
	return paths, db, settings, pkg
}

func TestEnsureProfileClosureLightIgnoresContentCorruptionStrictRejects(t *testing.T) {
	paths, db, settings, pkg := closureLightSetup(t)

	// Baseline: both variants pass on the intact artifact.
	if err := EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("strict closure on intact artifact: %v", err)
	}
	if err := EnsureProfileClosureLight(paths, &db, settings); err != nil {
		t.Fatalf("light closure on intact artifact: %v", err)
	}

	// Corrupt a payload file's contents (checksum now mismatches); the
	// artifact directory itself still exists.
	payloadPath := filepath.Join(paths.Store, pkg.Dir, "payload", "bin", "demo")
	if err := os.WriteFile(payloadPath, []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := EnsureProfileClosureLight(paths, &db, settings); err != nil {
		t.Fatalf("light closure must pass when artifact dir exists despite content corruption: %v", err)
	}
	err := EnsureProfileClosure(paths, &db, settings)
	if err == nil {
		t.Fatal("strict closure must fail when artifact content is corrupted")
	}
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "store_corrupt" {
		t.Fatalf("strict corruption error = %T: %v, want store_corrupt", err, err)
	}
}

// TestVerifyStoredPackageWithCacheHashesOncePerInvocation proves the
// invocation-wide cache serves repeat verifications without re-hashing:
// after a successful cached verification, corrupting the payload is
// invisible to the cached call but still fails an uncached verify and a
// fresh-cache strict closure (integrity is not weakened for new passes).
func TestVerifyStoredPackageWithCacheHashesOncePerInvocation(t *testing.T) {
	paths, db, settings, pkg := closureLightSetup(t)

	verified := map[string]error{}
	if err := EnsureProfileClosureWithCache(paths, &db, settings, verified); err != nil {
		t.Fatalf("cached strict closure on intact artifact: %v", err)
	}
	if dirs := SuccessfulVerifiedDirs(verified); len(dirs) != 1 || dirs[0] != pkg.Dir {
		t.Fatalf("SuccessfulVerifiedDirs = %v, want [%s]", dirs, pkg.Dir)
	}

	payloadPath := filepath.Join(paths.Store, pkg.Dir, "payload", "bin", "demo")
	if err := os.WriteFile(payloadPath, []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Same invocation, same record: cache hit, no second hash pass.
	if err := VerifyStoredPackageWithCache(paths, pkg, verified); err != nil {
		t.Fatalf("cached verify must reuse the first pass result: %v", err)
	}
	if err := EnsureProfileClosureWithCache(paths, &db, settings, verified); err != nil {
		t.Fatalf("cached closure must reuse the first pass result: %v", err)
	}
	// Uncached and fresh-cache passes still see the corruption.
	if err := VerifyStoredPackage(paths, pkg); err == nil {
		t.Fatal("uncached verify must fail on corrupted payload")
	}
	if err := EnsureProfileClosureWithCache(paths, &db, settings, map[string]error{}); err == nil {
		t.Fatal("fresh-cache strict closure must fail on corrupted payload")
	}
	// A different record for the same dir (different version) must not
	// hit the cached success.
	other := pkg
	other.Version = "9.9.9"
	if err := VerifyStoredPackageWithCache(paths, other, verified); err == nil {
		t.Fatal("cache hit must not apply to a different artifact record")
	}
}

func TestEnsureProfileClosureLightFailsWhenArtifactDirMissing(t *testing.T) {
	paths, db, settings, pkg := closureLightSetup(t)

	if err := os.RemoveAll(filepath.Join(paths.Store, pkg.Dir)); err != nil {
		t.Fatal(err)
	}

	err := EnsureProfileClosureLight(paths, &db, settings)
	if err == nil {
		t.Fatal("light closure must fail when artifact dir is missing")
	}
	// Same code/context the strict path produces for a missing artifact:
	// VerifyStoredPackage's Lstat error wrapped as store_corrupt.
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "store_corrupt" {
		t.Fatalf("light missing-dir error = %T: %v, want store_corrupt", err, err)
	}
	if !strings.Contains(err.Error(), "default.toml") || !strings.Contains(err.Error(), "demo") {
		t.Fatalf("light missing-dir error should name profile and artifact: %v", err)
	}

	// Strict path agrees on the code for the same setup.
	strictErr := EnsureProfileClosure(paths, &db, settings)
	if strictErr == nil {
		t.Fatal("strict closure must fail when artifact dir is missing")
	}
	if appErr, ok := apperrors.As(strictErr); !ok || appErr.Code != "store_corrupt" {
		t.Fatalf("strict missing-dir error = %T: %v, want store_corrupt", strictErr, strictErr)
	}
}
