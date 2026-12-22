package app

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
)

// A fresh install has no data root yet; a dry-run store GC must be a
// successful no-op instead of failing to list a missing profiles directory.
func TestCollectStoreGCDryRunOnFreshInstall(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	report, err := CollectStoreGC(paths, store.EmptyDatabase(), true)
	if err != nil {
		t.Fatalf("CollectStoreGC on fresh install: %v", err)
	}

	if report.RemovedItems != 0 || report.ReclaimedBytes != 0 || !report.DryRun {
		t.Fatalf("unexpected report: %+v", report)
	}
	// The non-dry-run variant must also tolerate the missing tree.
	report, err = CollectStoreGC(paths, domain.Database{}, false)
	if err != nil {
		t.Fatalf("CollectStoreGC (apply) on fresh install: %v", err)
	}
	if report.RemovedItems != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestCollectStoreGCRootsOrphanProfileGenerations(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := os.MkdirAll(filepath.Join(paths.Profiles, "orphan", "generations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(paths.Store, "artifact-orphan"), 0o755); err != nil {
		t.Fatal(err)
	}
	generation, err := profilefiles.NewGeneration([]string{"pkg#1.0.0"}, map[string]string{"pkg": "artifact-orphan"}, nil, "orphan.toml")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := profilefiles.ManifestPath(paths.Profiles, "orphan.toml", generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := CollectStoreGC(paths, store.EmptyDatabase(), false)
	if err != nil {
		t.Fatalf("CollectStoreGC with orphan profile: %v", err)
	}
	if report.RemovedItems != 0 {
		t.Fatalf("GC removed an orphan generation root: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, "artifact-orphan")); err != nil {
		t.Fatalf("orphan generation artifact was collected: %v", err)
	}
}

// writeDoctorFixture writes a store artifact that passes VerifyStoredPackage,
// mirroring internal/store's closure-light fixture.
func writeDoctorFixture(t *testing.T, paths platform.AppPaths, name string) domain.InstalledPackage {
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
	return domain.InstalledPackage{
		Name: name, Version: version, Dir: dir, Source: "fixture",
		Dependencies: []string{}, Entrypoints: []string{"payload/bin/" + name},
		Files: []string{"package.toml", "checksums.sha256", "payload/bin/" + name},
		Modes: map[string]uint32{"package.toml": 0o644, "checksums.sha256": 0o644, "payload/bin/" + name: 0o755},
	}
}

func TestCollectDoctorReportFlagsBrokenDeclaration(t *testing.T) {
	setup := func(t *testing.T, declaration []byte) (platform.AppPaths, domain.Database, domain.Settings) {
		t.Helper()
		paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
		if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
			t.Fatal(err)
		}
		profilePath := filepath.Join(paths.Profiles, "default.toml")
		if declaration != nil {
			if err := os.WriteFile(profilePath, declaration, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		settings := domain.Settings{ProfileName: "default.toml", ProfilePath: profilePath, Enabled: []string{}}
		return paths, store.EmptyDatabase(), settings
	}
	declarationItem := func(report DoctorReport) *DoctorCheckItem {
		for i := range report.Items {
			if report.Items[i].Label == "active profile declaration" {
				return &report.Items[i]
			}
		}
		return nil
	}

	paths, db, settings := setup(t, []byte("bareword\n"))
	report := CollectDoctorReport(paths, db, settings)
	item := declarationItem(report)
	if item == nil || item.Status != DoctorFail {
		t.Fatalf("doctor items = %+v, want declaration DoctorFail", report.Items)
	}
	if !strings.Contains(item.Detail, "default.toml") || report.Failures < 1 {
		t.Fatalf("declaration item = %+v failures=%d, want parse detail and Failures>=1", item, report.Failures)
	}

	// Parseable declaration: no declaration item (output unchanged);
	// missing file with ProfileMissing keeps only the warn path.
	paths, db, settings = setup(t, []byte("[profile]\nenabled = []\n"))
	if item := declarationItem(CollectDoctorReport(paths, db, settings)); item != nil {
		t.Fatalf("healthy declaration produced item %+v, want none", item)
	}
	settings.ProfileMissing = true
	report = CollectDoctorReport(paths, db, settings)
	if item := declarationItem(report); item != nil {
		t.Fatalf("missing profile produced declaration item %+v, want existing warn path only", item)
	}
}

// BUG-03: on a current-format install Packages is empty; packages live in
// Artifacts + ProfileClosures. Doctor must verify the active profile's
// packages and flag a corrupted artifact.
func TestCollectDoctorReportVerifiesProfileClosureNotRawPackages(t *testing.T) {
	setup := func(t *testing.T) (platform.AppPaths, domain.Database, domain.Settings, domain.InstalledPackage) {
		t.Helper()
		paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
		if err := os.MkdirAll(paths.Store, 0o755); err != nil {
			t.Fatal(err)
		}
		pkg := writeDoctorFixture(t, paths, "demo")
		settings := domain.Settings{ProfileName: "default.toml", Enabled: []string{"demo#1.0.0"}}
		db := store.EmptyDatabase()
		// Current-format install shape: Artifacts + closure only, no raw Packages.
		db.Artifacts[pkg.Dir] = pkg
		db.ProfileClosures[settings.ProfileName] = map[string]string{"demo": pkg.Dir}
		if err := store.VerifyStoredPackage(paths, pkg); err != nil {
			t.Fatalf("fixture must verify clean before doctor: %v", err)
		}
		return paths, db, settings, pkg
	}
	integrityLabel := func(report DoctorReport) string {
		for _, item := range report.Items {
			if strings.Contains(item.Label, "store integrity") {
				return item.Label
			}
		}
		return ""
	}

	t.Run("intact profile package counted", func(t *testing.T) {
		paths, db, settings, _ := setup(t)
		label := integrityLabel(CollectDoctorReport(paths, db, settings))
		if label != "store integrity (1 packages verified)" {
			t.Fatalf("doctor integrity line = %q, want 1 package verified (raw Packages=%d)", label, len(db.Packages))
		}
	})

	t.Run("corrupted profile artifact flagged", func(t *testing.T) {
		paths, db, settings, pkg := setup(t)
		payloadPath := filepath.Join(paths.Store, pkg.Dir, "payload", "bin", "demo")
		if err := os.WriteFile(payloadPath, []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		report := CollectDoctorReport(paths, db, settings)
		found := false
		for _, item := range report.Items {
			if item.Status == DoctorFail && strings.Contains(item.Label, "store package demo") {
				found = true
			}
		}
		if !found {
			t.Fatalf("doctor missed corrupted profile artifact; items=%+v", report.Items)
		}
		if integrityLabel(report) != "" {
			t.Fatalf("doctor must not report clean integrity when a package failed; items=%+v", report.Items)
		}
	})
}
