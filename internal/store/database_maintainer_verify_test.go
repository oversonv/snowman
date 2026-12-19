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

// writeMaintainerFixture writes a store artifact in the exact legacy
// shape produced by inspection+extraction for a package with
// maintainer scripts (e.g. Termux uv postinst): the script file exists
// on disk under maintainer/, but InstalledPackage.Files (payload +
// package.toml + checksums.sha256) excludes it. includeInFiles
// additionally records maintainer/* in Files (hand-built records).
func writeMaintainerFixture(t *testing.T, paths platform.AppPaths, name string, scripts []string, includeInFiles bool) domain.InstalledPackage {
	t.Helper()
	version := "1.0.0"
	dir := "fixture-" + name + "-" + version
	root := filepath.Join(paths.Store, dir)
	if err := os.MkdirAll(filepath.Join(root, "payload", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(scripts))
	for i, s := range scripts {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	manifest := []byte(fmt.Sprintf("[package]\nname = %q\nversion = %q\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [%q]\nmaintainer_scripts = [%s]\n", name, version, "payload/bin/"+name, strings.Join(quoted, ", ")))
	payload := []byte("#!/bin/sh\nexit 0\n")
	digest := sha256.Sum256(payload)
	checksums := []byte(hex.EncodeToString(digest[:]) + "  payload/bin/" + name + "\n")
	files := []string{"package.toml", "checksums.sha256", "payload/bin/" + name}
	for _, s := range scripts {
		if err := os.MkdirAll(filepath.Join(root, "maintainer"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := platform.AtomicWriteFile(filepath.Join(root, "maintainer", s), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if includeInFiles {
			files = append(files, "maintainer/"+s)
		}
	}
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
	return domain.InstalledPackage{
		Name: name, Version: version, Dir: dir, Source: "fixture",
		Dependencies: []string{}, Entrypoints: []string{"payload/bin/" + name},
		MaintainerScripts: append([]string(nil), scripts...),
		Files:             files,
		Modes:             map[string]uint32{"package.toml": 0o644, "checksums.sha256": 0o644, "payload/bin/" + name: 0o755},
	}
}

func maintainerFixtureSetup(t *testing.T, includeInFiles bool) (platform.AppPaths, domain.InstalledPackage) {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := writeMaintainerFixture(t, paths, "withmaint", []string{"postinst"}, includeInFiles)
	return paths, pkg
}

// Regression (STORE-VERIFY Bug 1): an installed package with a
// maintainer script verified on every later operation and was
// perpetually reinstalled, because Files excluded maintainer/* while
// verifyStoredDirectoryTree counted it. Legacy records must heal.
func TestVerifyStoredPackageMaintainerLegacyShapePasses(t *testing.T) {
	paths, pkg := maintainerFixtureSetup(t, false)
	for _, f := range pkg.Files {
		if strings.HasPrefix(f, "maintainer/") {
			t.Fatalf("legacy fixture Files unexpectedly contains %q", f)
		}
	}
	if _, err := os.Stat(filepath.Join(paths.Store, pkg.Dir, "maintainer", "postinst")); err != nil {
		t.Fatalf("fixture maintainer file missing on disk: %v", err)
	}
	if err := VerifyStoredPackage(paths, pkg); err != nil {
		t.Fatalf("legacy-shape artifact (maintainer on disk, absent from Files) must verify: %v", err)
	}
}

func TestVerifyStoredPackageMaintainerInFilesPasses(t *testing.T) {
	paths, pkg := maintainerFixtureSetup(t, true)
	if err := VerifyStoredPackage(paths, pkg); err != nil {
		t.Fatalf("record with maintainer/* in Files must verify: %v", err)
	}
}

func TestVerifyStoredPackageUndeclaredMaintainerFileFails(t *testing.T) {
	paths, pkg := maintainerFixtureSetup(t, false)
	extra := filepath.Join(paths.Store, pkg.Dir, "maintainer", "prerm")
	if err := os.WriteFile(extra, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStoredPackage(paths, pkg); err == nil {
		t.Fatal("extra undeclared maintainer file on disk must fail verification")
	}
}

func TestVerifyStoredPackageUndeclaredMaintainerRecordFails(t *testing.T) {
	paths, pkg := maintainerFixtureSetup(t, true)
	// prerm is not in MaintainerScripts, so recording it in Files fails
	// even though the script file is planted on disk.
	if err := os.WriteFile(filepath.Join(paths.Store, pkg.Dir, "maintainer", "prerm"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pkg.Files = append(pkg.Files, "maintainer/prerm")
	if err := VerifyStoredPackage(paths, pkg); err == nil {
		t.Fatal("undeclared maintainer file recorded in Files must fail verification")
	}
}

func TestVerifyStoredPackageMissingMaintainerScriptFails(t *testing.T) {
	paths, pkg := maintainerFixtureSetup(t, false)
	if err := os.Remove(filepath.Join(paths.Store, pkg.Dir, "maintainer", "postinst")); err != nil {
		t.Fatal(err)
	}
	if err := VerifyStoredPackage(paths, pkg); err == nil {
		t.Fatal("declared maintainer script missing from disk must fail verification")
	}
}

// --- Bug 2: mutation-load tolerance (store level) ---

// writeDepsFixture is writeClosureLightFixture with dependencies baked
// into the on-disk manifest (VerifyStoredPackage cross-checks them).
func writeDepsFixture(t *testing.T, paths platform.AppPaths, name string, deps []string) domain.InstalledPackage {
	t.Helper()
	version := "1.0.0"
	dir := "fixture-" + name + "-" + version
	root := filepath.Join(paths.Store, dir)
	if err := os.MkdirAll(filepath.Join(root, "payload", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	quoted := make([]string, len(deps))
	for i, d := range deps {
		quoted[i] = fmt.Sprintf("%q", d)
	}
	manifest := []byte(fmt.Sprintf("[package]\nname = %q\nversion = %q\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = [%s]\nentrypoints = [%q]\n", name, version, strings.Join(quoted, ", "), "payload/bin/"+name))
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
	return domain.InstalledPackage{
		Name: name, Version: version, Dir: dir, Source: "fixture",
		Dependencies: append([]string(nil), deps...), Entrypoints: []string{"payload/bin/" + name},
		Files: []string{"package.toml", "checksums.sha256", "payload/bin/" + name},
		Modes: map[string]uint32{"package.toml": 0o644, "checksums.sha256": 0o644, "payload/bin/" + name: 0o755},
	}
}

func unsatisfiedSetup(t *testing.T) (platform.AppPaths, domain.Database, domain.Settings) {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	needy := writeDepsFixture(t, paths, "needy", []string{"libdep"})
	settings := domain.Settings{ProfileName: "default.toml", Enabled: []string{"needy#1.0.0"}}
	db := EmptyDatabase()
	db.Artifacts[needy.Dir] = needy
	db.ProfileClosures[settings.ProfileName] = map[string]string{"needy": needy.Dir}
	return paths, db, settings
}

// A --no-deps-committed closure (requirer present, dependency absent)
// bricks every later strict load. The mutation-load variant must
// tolerate it, while strict and Light (doctor) keep refusing.
func TestEnsureProfileClosureForMutationToleratesUnsatisfiedDeps(t *testing.T) {
	paths, db, settings := unsatisfiedSetup(t)
	if err := EnsureProfileClosure(paths, &db, settings); err == nil {
		t.Fatal("strict closure must refuse unsatisfied dependency")
	}
	if err := EnsureProfileClosureLight(paths, &db, settings); err == nil {
		t.Fatal("light (doctor) closure must refuse unsatisfied dependency")
	}
	if err := EnsureProfileClosureForMutation(paths, &db, settings, false, nil); err != nil {
		t.Fatalf("mutation load must tolerate unsatisfied dependency: %v", err)
	}
	// Also with the install-side allowMissing form.
	if err := EnsureProfileClosureForMutation(paths, &db, settings, true, map[string]error{}); err != nil {
		t.Fatalf("mutation load (allowMissing) must tolerate unsatisfied dependency: %v", err)
	}
}

// Tolerance is dep-satisfaction only: corrupt artifact content must
// still refuse a mutation load with store_corrupt.
func TestEnsureProfileClosureForMutationRejectsCorruptArtifact(t *testing.T) {
	paths, db, settings := unsatisfiedSetup(t)
	pkg := db.Artifacts[db.ProfileClosures[settings.ProfileName]["needy"]]
	payloadPath := filepath.Join(paths.Store, pkg.Dir, "payload", "bin", "needy")
	if err := os.WriteFile(payloadPath, []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := EnsureProfileClosureForMutation(paths, &db, settings, false, nil)
	if err == nil {
		t.Fatal("mutation load must refuse corrupt artifact content")
	}
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "store_corrupt" {
		t.Fatalf("corrupt mutation-load error = %T: %v, want store_corrupt", err, err)
	}
	// The allowMissing (install) form still tolerates the corruption so
	// the artifact can be re-fetched and replaced.
	db2 := db
	if err := EnsureProfileClosureForMutation(paths, &db2, settings, true, nil); err != nil {
		t.Fatalf("mutation load with allowMissing must tolerate corrupt artifact: %v", err)
	}
}

// Cycles over satisfied edges remain fatal on the tolerant path, and
// unreachable orphans (env remove --no-deps retention) are tolerated.
func TestEnsureProfileClosureForMutationCycleAndOrphan(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(paths.Store, 0o755); err != nil {
		t.Fatal(err)
	}
	a := writeDepsFixture(t, paths, "cyclea", []string{"cycleb"})
	b := writeDepsFixture(t, paths, "cycleb", []string{"cyclea"})
	settings := domain.Settings{ProfileName: "default.toml", Enabled: []string{"cyclea#1.0.0"}}
	db := EmptyDatabase()
	db.Artifacts[a.Dir] = a
	db.Artifacts[b.Dir] = b
	db.ProfileClosures[settings.ProfileName] = map[string]string{"cyclea": a.Dir, "cycleb": b.Dir}
	err := EnsureProfileClosureForMutation(paths, &db, settings, false, nil)
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "dependency_cycle" {
		t.Fatalf("mutation load cycle error = %T: %v, want dependency_cycle", err, err)
	}

	// Orphan: lib in closure, enabled root does not (transitively) need it.
	paths2, db2, settings2 := unsatisfiedSetup(t)
	orphan := writeClosureLightFixture(t, paths2, "orphan")
	db2.Artifacts[orphan.Dir] = orphan
	db2.ProfileClosures[settings2.ProfileName]["orphan"] = orphan.Dir
	if err := EnsureProfileClosure(paths2, &db2, settings2); err == nil {
		t.Fatal("strict closure must refuse unreachable orphan member")
	}
	if err := EnsureProfileClosureForMutation(paths2, &db2, settings2, false, nil); err != nil {
		t.Fatalf("mutation load must tolerate unreachable orphan: %v", err)
	}
}
