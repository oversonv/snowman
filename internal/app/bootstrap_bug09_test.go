package app

// BUG-09 deterministic torn-state tests.
//
// A writer commit (transaction.Apply) replaces store.json, the profile
// TOML, the .generation pointer/manifest and artifact dirs one file at a
// time, each atomically but the sequence non-atomically. Hand-crafting
// the mid-commit disk states (new DB + old profile TOML, old DB + new
// profile TOML) reproduces the torn observation without timing races:
// an exclusive-lock holder stands in for the committing writer.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
)

func bug09Hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func bug09Pkg(version string) domain.InstalledPackage {
	hash := bug09Hash("pkg-" + version)
	return domain.InstalledPackage{
		Name: "demo", Version: version, Dir: store.PackageDirectory(hash, "demo", version),
		Source: "fixture", Hash: hash,
		ManifestHash: bug09Hash("manifest-" + version), ChecksumsHash: bug09Hash("checksums-" + version),
		Dependencies: []string{},
		Entrypoints:  []string{"payload/bin/demo"},
		Files:        []string{"payload/bin/demo"},
		Modes:        map[string]uint32{"payload/bin/demo": 0o755},
	}
}

// bug09WriteState writes a coherent-or-torn disk state: store.json at
// dbVersion, profile TOML Enabled demo#tomlVersion.
func bug09WriteState(t *testing.T, paths platform.AppPaths, dbVersion, tomlVersion string) {
	t.Helper()
	for _, v := range []string{"1.0.0", "2.0.0"} {
		if err := os.MkdirAll(filepath.Join(paths.Store, bug09Pkg(v).Dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pkg := bug09Pkg(dbVersion)
	db := store.EmptyDatabase()
	db.Artifacts[pkg.Dir] = pkg
	db.ProfileClosures["default.toml"] = map[string]string{"demo": pkg.Dir}
	if err := os.MkdirAll(filepath.Dir(paths.Database), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveDatabase(paths.Database, db); err != nil {
		t.Fatal(err)
	}
	profilePath, err := config.ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML([]string{"demo#" + tomlVersion})), 0o644); err != nil {
		t.Fatal(err)
	}
}

// bug09Unlock is nil-safe so pre-fix runs (read-only Unlock==nil) fail on
// assertions rather than panicking in defers.
func bug09Unlock(t *testing.T, r BootstrapResult) {
	t.Helper()
	if r.Unlock != nil {
		r.Unlock()
	}
}

func bug09ErrCode(t *testing.T, err error, want string) {
	t.Helper()
	typed, ok := apperrors.As(err)
	if !ok || typed.Code != want {
		t.Fatalf("error = %v, want code %s", err, want)
	}
}

// While a writer holds the exclusive paths lock (mid-commit), a
// read-only Bootstrap must wait (bounded by ctx) rather than return the
// torn DB-new/TOML-old snapshot. After the writer releases and the disk
// reaches the coherent new state, the same read succeeds coherently.
func TestBootstrapReadOnlyBlocksWhileWriterHoldsLock(t *testing.T) {
	paths := bootstrapTestPaths(t)
	bug09WriteState(t, paths, "2.0.0", "1.0.0") // torn: new DB, old TOML

	writerUnlock, err := platform.AcquirePathsLock(paths)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err = Bootstrap(ctx, paths, BootstrapOptions{ReadOnly: true})
	if err == nil {
		t.Fatal("read-only Bootstrap returned a torn mid-commit snapshot while writer held LOCK_EX")
	}
	bug09ErrCode(t, err, "io_error")

	writerUnlock()
	// Writer finished the commit: disk is coherently at the new state.
	bug09WriteState(t, paths, "2.0.0", "2.0.0")
	result, err := Bootstrap(context.Background(), paths, BootstrapOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only Bootstrap after writer release: %v", err)
	}
	if result.Unlock == nil {
		t.Fatal("read-only Bootstrap returned no unlock (shared lock not held)")
	}
	defer bug09Unlock(t, result)
	if got := result.DB.ProfileClosures["default.toml"]["demo"]; got != bug09Pkg("2.0.0").Dir {
		t.Fatalf("closure demo = %q, want %q", got, bug09Pkg("2.0.0").Dir)
	}
	if err := store.EnsureProfileClosureLight(paths, &result.DB, result.Settings); err != nil {
		t.Fatalf("coherent post-commit snapshot must pass Light closure: %v", err)
	}
}

// Shared locks are compatible: two read-only bootstraps coexist, and a
// mutating bootstrap waits until both release.
func TestBootstrapReadOnlySharedLocksCoexistAndBlockWriter(t *testing.T) {
	paths := bootstrapTestPaths(t)
	bug09WriteState(t, paths, "1.0.0", "1.0.0")
	// Initialize the root's lock file (as any past writer would have) so
	// read-only bootstraps synchronize on it.
	if u, err := platform.AcquirePathsLock(paths); err != nil {
		t.Fatal(err)
	} else {
		u()
	}

	first, err := Bootstrap(context.Background(), paths, BootstrapOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer bug09Unlock(t, first)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	second, err := Bootstrap(ctx, paths, BootstrapOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("second concurrent read-only Bootstrap (SH must coexist): %v", err)
	}
	defer bug09Unlock(t, second)

	ctx2, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	_, err = Bootstrap(ctx2, paths, BootstrapOptions{})
	if err == nil {
		t.Fatal("mutating Bootstrap acquired LOCK_EX while read-only SH held")
	}
	bug09ErrCode(t, err, "io_error")
}

// Residual pin: torn state on disk with NO lock holder (e.g. the
// legacy-migration guard path where the shared lock is skipped) must
// surface as a clean invalid_database from closure validation, never
// as a silently accepted mixed-generation snapshot.
func TestBootstrapTornStateWithoutWriterIsCleanError(t *testing.T) {
	for _, tc := range []struct {
		name, dbVersion, tomlVersion, wantSub string
	}{
		{"newDBoldTOML", "2.0.0", "1.0.0", "does not contain enabled root demo#1.0.0"},
		{"oldDBnewTOML", "1.0.0", "2.0.0", "does not contain enabled root demo#2.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := bootstrapTestPaths(t)
			bug09WriteState(t, paths, tc.dbVersion, tc.tomlVersion)
			result, err := Bootstrap(context.Background(), paths, BootstrapOptions{ReadOnly: true})
			if err != nil {
				t.Fatalf("Bootstrap load (no cross-check expected): %v", err)
			}
			defer bug09Unlock(t, result)
			err = store.EnsureProfileClosureLight(paths, &result.DB, result.Settings)
			if err == nil {
				t.Fatalf("torn snapshot silently accepted: closure=%v enabled=%v",
					result.DB.ProfileClosures["default.toml"], result.Settings.Enabled)
			}
			bug09ErrCode(t, err, "invalid_database")
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}
