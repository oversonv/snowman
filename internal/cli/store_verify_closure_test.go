package cli

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/store"
)

// STORE-VERIFY Bug 2 escape paths (CLI level). f2Server's rootpkg
// requires libpkg. After `install rootpkg --no-deps` the closure is
// deliberately unsatisfied; previously every later mutating op was
// refused at load. Now: (a) installing the missing dependency heals,
// (b) removing the broken requirer succeeds, and (c) an unrelated
// install succeeds by incidentally healing — install seeding
// re-resolves existing roots' dependencies in normal mode, so the
// missing dep is pulled in and full commit validation passes.
// (Commit-only ops that do not re-resolve, e.g. freeze, still refuse
// at commit; F2 scope in commitPackagePlan is unchanged.)
func TestStoreVerifyNoDepsHealAndRemoveEscape(t *testing.T) {
	url := f2Server(t)

	// (a) heal by installing the missing dependency.
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#rootpkg#1.0.0", "--no-deps"); code != 0 {
		t.Fatalf("install rootpkg --no-deps exited %d, want 0", code)
	}
	if pkgs := f2ProfilePackages(t, paths); pkgs["rootpkg"].Version != "1.0.0" {
		t.Fatalf("closure after --no-deps = %v, want rootpkg present", pkgs)
	} else if _, present := pkgs["libpkg"]; present {
		t.Fatalf("--no-deps install pulled libpkg in: %v", pkgs)
	}
	if code := f2Install(t, "fixture#libpkg#1.0.0"); code != 0 {
		t.Fatalf("healing install of libpkg exited %d, want 0", code)
	}
	pkgs := f2ProfilePackages(t, paths)
	if pkgs["rootpkg"].Version != "1.0.0" || pkgs["libpkg"].Version != "1.0.0" {
		t.Fatalf("closure after heal = %v, want rootpkg+libpkg", pkgs)
	}
	// Healed state loads strict again.
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("strict closure after heal: %v", err)
	}

	// (b) remove the broken requirer.
	paths = f2SetupHome(t, url)
	if code := f2Install(t, "fixture#rootpkg#1.0.0", "--no-deps"); code != 0 {
		t.Fatalf("install rootpkg --no-deps exited %d, want 0", code)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "rootpkg#1.0.0"}); code != 0 {
		t.Fatalf("remove of --no-deps requirer exited %d, want 0", code)
	}
	if pkgs := f2ProfilePackages(t, paths); len(pkgs) != 0 {
		t.Fatalf("closure after remove = %v, want empty", pkgs)
	}

	// (c) unrelated install: load passes and install seeding
	// re-resolves the existing rootpkg, pulling libpkg in — the
	// unrelated install succeeds and incidentally heals the closure.
	paths = f2SetupHome(t, url)
	if code := f2Install(t, "fixture#rootpkg#1.0.0", "--no-deps"); code != 0 {
		t.Fatalf("install rootpkg --no-deps exited %d, want 0", code)
	}
	if code := f2Install(t, "fixture#demo#1.0.0"); code != 0 {
		t.Fatalf("unrelated install exited %d, want 0 (seeded root heals)", code)
	}
	pkgs = f2ProfilePackages(t, paths)
	if pkgs["demo"].Version != "1.0.0" || pkgs["rootpkg"].Version != "1.0.0" || pkgs["libpkg"].Version != "1.0.0" {
		t.Fatalf("closure after unrelated install = %v, want demo+rootpkg+libpkg (healed)", pkgs)
	}
}

// STORE-VERIFY Bug 1 (CLI level): a package whose .deb carries a
// postinst (the Termux uv shape) installed fine but was re-downloaded
// on every later install because stored verification always failed
// (maintainer/postinst on disk absent from DB Files). After the first
// install, an unrelated install must not re-download it, verify must
// pass on the legacy record shape, and remove must work.
func TestStoreVerifyMaintainerPackageNotReinstalled(t *testing.T) {
	control := "Package: withmaint\nVersion: 1.0.0\nArchitecture: all\nDescription: fixture with postinst\n"
	withmaintDeb := makeDebFixtureWithControlEntries(t, control, []debFixtureEntry{
		{Name: "./postinst", Data: []byte("#!/bin/sh\necho done > /tmp/should-not-run\n"), Mode: 0o755},
	}, []debFixtureEntry{
		{Name: "./usr/bin/withmaint", Data: []byte("#!/bin/sh\necho withmaint\n"), Mode: 0o755},
	}, "")
	demoDeb := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\nprintf 'demo\\n'\n"))

	var maintDownloads atomic.Int64
	server := newTestRepositoryWithRequestHook(t, map[string][]byte{
		"withmaint": withmaintDeb,
		"demo":      demoDeb,
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, ".deb") && strings.Contains(r.URL.Path, "withmaint") {
			maintDownloads.Add(1)
		}
		return false
	})
	defer server.Close()

	paths := f2SetupHome(t, server.URL)
	if code := f2Install(t, "fixture#withmaint#1.0.0"); code != 0 {
		t.Fatalf("install withmaint exited %d, want 0", code)
	}
	if maintDownloads.Load() == 0 {
		t.Fatal("first install downloaded no .deb, fixture broken")
	}
	pkgs := f2ProfilePackages(t, paths)
	pkg, ok := pkgs["withmaint"]
	if !ok {
		t.Fatalf("withmaint not in closure: %v", pkgs)
	}
	// Legacy DB shape: maintainer script on disk, absent from Files.
	for _, f := range pkg.Files {
		if strings.HasPrefix(f, "maintainer/") {
			t.Fatalf("Files unexpectedly records maintainer file %q (want legacy shape)", f)
		}
	}
	if _, err := os.Stat(filepath.Join(paths.Store, pkg.Dir, "maintainer", "postinst")); err != nil {
		t.Fatalf("maintainer/postinst not extracted to store: %v", err)
	}
	if err := store.VerifyStoredPackage(paths, pkg); err != nil {
		t.Fatalf("installed maintainer package must verify: %v", err)
	}

	maintDownloads.Store(0)
	if code := f2Install(t, "fixture#demo#1.0.0"); code != 0 {
		t.Fatalf("unrelated install exited %d, want 0", code)
	}
	if got := maintDownloads.Load(); got != 0 {
		t.Fatalf("unrelated install re-downloaded withmaint %d time(s) (perpetual reinstall regression)", got)
	}
	pkgs = f2ProfilePackages(t, paths)
	if pkgs["withmaint"].Version != "1.0.0" || pkgs["demo"].Version != "1.0.0" {
		t.Fatalf("closure = %v, want withmaint+demo", pkgs)
	}

	// Remove of the maintainer package works (previously refused by
	// the same integrity check).
	if code := runCLI(context.Background(), []string{"env", "remove", "withmaint#1.0.0"}); code != 0 {
		t.Fatalf("remove withmaint exited %d, want 0", code)
	}
	if _, present := f2ProfilePackages(t, paths)["withmaint"]; present {
		t.Fatal("withmaint still in closure after remove")
	}
}
