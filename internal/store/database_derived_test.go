package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
)

// writeDerivedFixture writes a store artifact with a canonical
// PackageDirectory identity so Inspect reconstruction can recover the
// build hash, and returns its install-time record shape.
func writeDerivedFixture(t *testing.T, paths platform.AppPaths, name, version string) domain.InstalledPackage {
	t.Helper()
	sourceHash := sha256.Sum256([]byte("source-" + name + "-" + version))
	hash := hex.EncodeToString(sourceHash[:])
	dir := PackageDirectory(hash, name, version)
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
	manifestSum := sha256.Sum256(manifest)
	checksumsSum := sha256.Sum256(checksums)
	files := []string{"checksums.sha256", "package.toml", "payload/bin/" + name}
	sort.Strings(files)
	return domain.InstalledPackage{
		Name: name, Version: version, Hash: hash,
		ManifestHash: hex.EncodeToString(manifestSum[:]), ChecksumsHash: hex.EncodeToString(checksumsSum[:]),
		Dir: dir, Source: "main",
		Dependencies: []string{}, Entrypoints: []string{"payload/bin/" + name},
		Files: files, Modes: map[string]uint32{"payload/bin/" + name: 0o755},
	}
}

// derivedSetup installs one artifact, seals a generation freezing it,
// and persists a cache DB carrying Source/global+profile freeze state.
func derivedSetup(t *testing.T) (platform.AppPaths, domain.Database, domain.InstalledPackage) {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, dir := range []string{paths.Store, paths.Profiles, filepath.Dir(paths.Database)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(paths.Profiles, "default.toml"), []byte("enabled = [\"demo#1.0.0\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkg := writeDerivedFixture(t, paths, "demo", "1.0.0")
	generation, err := profilefiles.NewGeneration([]string{"demo#1.0.0"},
		map[string]string{"demo": pkg.Dir}, map[string]string{"demo": "1.0.0"}, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, "default.toml", generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	pointerPath, err := profilefiles.PointerPath(paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointerPath, []byte(generation.ID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	db := EmptyDatabase()
	db.Artifacts[pkg.Dir] = pkg
	db.ProfileClosures["default.toml"] = map[string]string{"demo": pkg.Dir}
	db.ProfileFrozen["default.toml"] = map[string]string{"demo": "1.0.0"}
	db.FrozenPackages["demo"] = "1.0.0"
	if err := SaveDatabase(paths.Database, db); err != nil {
		t.Fatal(err)
	}
	return paths, db, pkg
}

// assertDerivedEquality pins the rebuild contract: closure, frozen
// state (profile + global), and every reconstructable artifact field
// match the pre-delete view. Source is the one documented loss.
func assertDerivedEquality(t *testing.T, want, got domain.Database) {
	t.Helper()
	if !reflect.DeepEqual(want.ProfileClosures, got.ProfileClosures) {
		t.Fatalf("closures differ:\nwant %#v\ngot  %#v", want.ProfileClosures, got.ProfileClosures)
	}
	if !reflect.DeepEqual(want.ProfileFrozen, got.ProfileFrozen) {
		t.Fatalf("profile frozen differs:\nwant %#v\ngot  %#v", want.ProfileFrozen, got.ProfileFrozen)
	}
	if !reflect.DeepEqual(want.FrozenPackages, got.FrozenPackages) {
		t.Fatalf("global frozen differs:\nwant %#v\ngot  %#v", want.FrozenPackages, got.FrozenPackages)
	}
	if len(got.Artifacts) != len(want.Artifacts) {
		t.Fatalf("artifact count differs: want %d got %d (%#v)", len(want.Artifacts), len(got.Artifacts), got.Artifacts)
	}
	for dir, wantPkg := range want.Artifacts {
		gotPkg, ok := got.Artifacts[dir]
		if !ok {
			t.Fatalf("rebuilt artifact %s missing", dir)
		}
		for _, field := range []struct{ name, want, got string }{
			{"Name", wantPkg.Name, gotPkg.Name}, {"Version", wantPkg.Version, gotPkg.Version},
			{"Hash", wantPkg.Hash, gotPkg.Hash}, {"ManifestHash", wantPkg.ManifestHash, gotPkg.ManifestHash},
			{"ChecksumsHash", wantPkg.ChecksumsHash, gotPkg.ChecksumsHash}, {"Dir", wantPkg.Dir, gotPkg.Dir},
		} {
			if field.want != field.got {
				t.Fatalf("artifact %s field %s: want %q got %q", dir, field.name, field.want, field.got)
			}
		}
		if !SameStrings(wantPkg.Dependencies, gotPkg.Dependencies) || !SameStrings(wantPkg.Files, gotPkg.Files) ||
			!SameStrings(wantPkg.Entrypoints, gotPkg.Entrypoints) || !SameStrings(wantPkg.MaintainerScripts, gotPkg.MaintainerScripts) {
			t.Fatalf("artifact %s slices differ:\nwant %+v\ngot  %+v", dir, wantPkg, gotPkg)
		}
		if !reflect.DeepEqual(wantPkg.Modes, gotPkg.Modes) {
			t.Fatalf("artifact %s modes differ: want %#v got %#v", dir, wantPkg.Modes, gotPkg.Modes)
		}
		if gotPkg.Source != "" {
			t.Fatalf("rebuilt Source = %q, want documented empty loss", gotPkg.Source)
		}
	}
	if !IsPackageFrozen(got, "default.toml", "demo", "1.0.0") {
		t.Fatal("frozen state did not survive cache rebuild")
	}
}

func TestDerivedDatabaseDeletedCacheRebuildsIdenticalView(t *testing.T) {
	paths, db, _ := derivedSetup(t)
	if err := os.Remove(paths.Database); err != nil {
		t.Fatal(err)
	}
	var rebuilt domain.Database
	stderr := captureStoreStderr(t, func() {
		var err error
		rebuilt, err = LoadDatabaseWithOptions(paths.Database, true)
		if err != nil {
			t.Fatalf("load after cache deletion: %v", err)
		}
	})
	if stderr != "" {
		t.Fatalf("missing store.json emitted a warning: %q", stderr)
	}
	assertDerivedEquality(t, db, rebuilt)
	if _, err := os.Stat(paths.Database); !os.IsNotExist(err) {
		t.Fatalf("load must not recreate store.json, stat err=%v", err)
	}
	// The rebuilt view passes strict closure verification.
	settings := domain.Settings{ProfileName: "default.toml", Enabled: []string{"demo#1.0.0"}}
	if err := EnsureProfileClosure(paths, &rebuilt, settings); err != nil {
		t.Fatalf("strict closure on rebuilt view: %v", err)
	}
}

func TestDerivedDatabaseCorruptCacheRebuilds(t *testing.T) {
	for _, corrupt := range []string{
		"garbage{{{not json",
		`{"schema_version":5,"packages":`,
	} {
		paths, db, _ := derivedSetup(t)
		if err := os.WriteFile(paths.Database, []byte(corrupt), 0o600); err != nil {
			t.Fatal(err)
		}
		var rebuilt domain.Database
		stderr := captureStoreStderr(t, func() {
			var err error
			rebuilt, err = LoadDatabaseWithOptions(paths.Database, false)
			if err != nil {
				t.Fatalf("load of corrupt cache %q: %v", corrupt, err)
			}
		})
		if !strings.Contains(stderr, "× Warning – store database ") || !strings.Contains(stderr, " is corrupt (") {
			t.Fatalf("corrupt cache warning missing or inaccurate: %q", stderr)
		}
		assertDerivedEquality(t, db, rebuilt)
		after, err := os.ReadFile(paths.Database)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != corrupt {
			t.Fatalf("rebuild load must not write store.json:\nbefore %q\nafter  %q", corrupt, after)
		}
	}
}

// Read-only loads suppress the derivation warning (they never
// rewrite the cache, so it would repeat forever) but still report
// the corrupt verdict via LoadDatabaseWithCacheStatus for doctor.
// A missing cache is neither warned about nor flagged corrupt.
func TestDerivedDatabaseCorruptCacheReadOnlySilentButFlagged(t *testing.T) {
	paths, db, _ := derivedSetup(t)

	// Missing cache: silent, not corrupt.
	stderr := captureStoreStderr(t, func() {
		_, corrupt, _, err := LoadDatabaseWithCacheStatus(paths.Database, true)
		if err != nil {
			t.Fatalf("missing-cache load: %v", err)
		}
		if corrupt {
			t.Fatal("missing cache flagged corrupt, want silent normal state")
		}
	})
	if strings.Contains(stderr, "is corrupt") {
		t.Fatalf("missing cache warned: %q", stderr)
	}

	if err := os.WriteFile(paths.Database, []byte("garbage{{{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var rebuilt domain.Database
	var corrupt bool
	var reason string
	stderr = captureStoreStderr(t, func() {
		var err error
		rebuilt, corrupt, reason, err = LoadDatabaseWithCacheStatus(paths.Database, true)
		if err != nil {
			t.Fatalf("read-only load of corrupt cache: %v", err)
		}
	})
	if !corrupt || reason == "" {
		t.Fatalf("read-only corrupt load = corrupt=%v reason=%q, want true + reason", corrupt, reason)
	}
	if strings.Contains(stderr, "× Warning – store database") || strings.Contains(stderr, "is corrupt") {
		t.Fatalf("read-only load repeated derivation warning: %q", stderr)
	}
	assertDerivedEquality(t, db, rebuilt)
}

func captureStoreStderr(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = writer
	t.Cleanup(func() { os.Stderr = original })
	fn()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stderr = original
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(output)
}

func TestDerivedDatabaseFreshMissingCacheIsSilent(t *testing.T) {
	root := t.TempDir()
	paths := platform.PathsForPlatform(root, "linux", "")
	var loaded domain.Database
	stderr := captureStoreStderr(t, func() {
		var err error
		loaded, err = LoadDatabaseWithOptions(paths.Database, true)
		if err != nil {
			t.Fatalf("load fresh missing cache: %v", err)
		}
	})
	if stderr != "" {
		t.Fatalf("fresh missing cache emitted a warning: %q", stderr)
	}
	if len(loaded.Artifacts) != 0 || len(loaded.ProfileClosures) != 0 {
		t.Fatalf("fresh derived database is not empty: %+v", loaded)
	}
	if _, err := os.Stat(paths.Database); !os.IsNotExist(err) {
		t.Fatalf("read-only load created store.json, stat err=%v", err)
	}
}

func TestDerivedDatabaseInvalidRecordCacheRebuilds(t *testing.T) {
	paths, db, _ := derivedSetup(t)
	// Valid JSON, invalid content: closure references a phantom artifact.
	db.ProfileClosures["default.toml"] = map[string]string{"demo": "phantom-dir"}
	if err := SaveDatabase(paths.Database, db); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatalf("load of semantically corrupt cache: %v", err)
	}
	want := db
	want.ProfileClosures["default.toml"] = map[string]string{"demo": rebuilt.ProfileClosures["default.toml"]["demo"]}
	assertDerivedEquality(t, want, rebuilt)
}

func TestDerivedDatabaseMissingGenerationArtifactIsFatal(t *testing.T) {
	paths, _, pkg := derivedSetup(t)
	if err := os.Remove(paths.Database); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(paths.Store, pkg.Dir)); err != nil {
		t.Fatal(err)
	}
	_, err := LoadDatabaseWithOptions(paths.Database, true)
	if err == nil {
		t.Fatal("rebuild over a missing generation-referenced artifact must fail")
	}
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "store_corrupt" {
		t.Fatalf("error = %T: %v, want store_corrupt", err, err)
	}
}

func TestDerivedDatabaseValidCachePreservesSource(t *testing.T) {
	paths, _, pkg := derivedSetup(t)
	loaded, err := LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Artifacts[pkg.Dir]; got.Source != "main" {
		t.Fatalf("valid-cache load must preserve Source verbatim, got %q", got.Source)
	}
	if !strings.Contains(pkg.Dir, pkg.Hash) {
		t.Fatal("fixture dir must embed hash")
	}
}
