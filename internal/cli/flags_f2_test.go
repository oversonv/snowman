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
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

// Lane F2 (spec 02 §A/§B.1) end-to-end CLI tests over the signed APT
// fixture repository (newTestRepository/makeTestPackage).

func f2SetupHome(t *testing.T, serverURL string) AppPaths {
	t.Helper()
	home := t.TempDir()
	prefix := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PREFIX", prefix)
	statusPath := filepath.Join(prefix, "var", "lib", "dpkg", "status")
	if err := os.MkdirAll(filepath.Dir(statusPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Deterministic system packages: nothing f2 depends on is "system".
	if err := os.WriteFile(statusPath, []byte("Package: fixture-system-pkg\nStatus: install ok installed\nVersion: 1.0\nArchitecture: "+platform.DebianArchitecture()+"\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SNOWMAN_DPKG_STATUS", statusPath)
	paths := platform.PathsForHome(home)
	settings := Settings{Channels: []Channel{{
		Name: "fixture", URL: serverURL, Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture(),
	}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	return paths
}

func f2Server(t *testing.T) string {
	t.Helper()
	payload := func(s string) []byte { return []byte("#!/bin/sh\nprintf '" + s + "\\n'\n") }
	server := newTestRepository(t, map[string][]byte{
		"hello":   makeTestPackage(t, "hello", "1.0.0", []string{"python<3.14.10"}, payload("hello")),
		"py311":   makeTestPackage(t, "python", "3.11.0", nil, payload("python-3.11")),
		"py313":   makeTestPackage(t, "python", "3.13.0", nil, payload("python-3.13")),
		"py315":   makeTestPackage(t, "python", "3.15.0", nil, payload("python-3.15")),
		"appx":    makeTestPackage(t, "appx", "1.0.0", []string{"missingdep"}, payload("appx")),
		"toppkg":  makeTestPackage(t, "toppkg", "1.0.0", []string{"rootpkg"}, payload("toppkg")),
		"rootpkg": makeTestPackage(t, "rootpkg", "1.0.0", []string{"libpkg"}, payload("rootpkg")),
		"libpkg":  makeTestPackage(t, "libpkg", "1.0.0", nil, payload("libpkg")),
		"demo-1":  makeTestPackage(t, "demo", "1.0.0", nil, payload("demo-v1")),
		"demo-2":  makeTestPackage(t, "demo", "2.0.0", nil, payload("demo-v2")),
	})
	t.Cleanup(server.Close)
	return server.URL
}

func f2ProfilePackages(t *testing.T, paths AppPaths) map[string]InstalledPackage {
	t.Helper()
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	return currentProfileDatabase(t, paths, db).Packages
}

func f2Install(t *testing.T, args ...string) int {
	t.Helper()
	return runCLI(context.Background(), append([]string{"env", "install"}, args...))
}

// --no-deps installs a package whose dependency cannot be satisfied,
// alone; without the flag the same install fails.
func TestF2CLIInstallNoDeps(t *testing.T) {
	url := f2Server(t)

	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#appx#1.0.0"); code == 0 {
		t.Fatal("install appx without --no-deps succeeded, want dependency failure")
	}
	if pkgs := f2ProfilePackages(t, paths); len(pkgs) != 0 {
		t.Fatalf("failed install left packages in closure: %v", pkgs)
	}

	if code := f2Install(t, "fixture#appx#1.0.0", "--no-deps"); code != 0 {
		t.Fatalf("install appx --no-deps exited %d, want 0", code)
	}
	pkgs := f2ProfilePackages(t, paths)
	appx, ok := pkgs["appx"]
	if !ok || appx.Version != "1.0.0" {
		t.Fatalf("closure = %v, want appx 1.0.0 installed", pkgs)
	}
	if _, present := pkgs["missingdep"]; present {
		t.Fatalf("--no-deps pulled missingdep into closure: %v", pkgs)
	}
	if len(appx.Dependencies) != 1 || !strings.Contains(appx.Dependencies[0], "missingdep") {
		t.Fatalf("appx dependencies = %v, want recorded missingdep metadata", appx.Dependencies)
	}
	if err := store.VerifyStoredPackage(paths, appx); err != nil {
		t.Fatalf("appx store verification: %v", err)
	}
}

// Spec B.1 user case: the explicitly pinned python wins over the newest
// satisfying version, in either argument order; without a pin the
// newest satisfying version is chosen; a violating pin conflicts.
func TestF2CLIInstallExplicitPinPrecedence(t *testing.T) {
	url := f2Server(t)

	assertPython := func(t *testing.T, paths AppPaths, want string) {
		t.Helper()
		pkgs := f2ProfilePackages(t, paths)
		python, ok := pkgs["python"]
		if !ok || python.Version != want {
			t.Fatalf("closure python = %+v (present=%v), want %s; closure=%v", python, ok, want, pkgs)
		}
		if _, ok := pkgs["hello"]; !ok {
			t.Fatalf("closure missing hello: %v", pkgs)
		}
	}

	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#hello#1.0.0", "fixture#python#3.11.0"); code != 0 {
		t.Fatalf("install hello+python#3.11.0 exited %d", code)
	}
	assertPython(t, paths, "3.11.0")

	paths = f2SetupHome(t, url)
	if code := f2Install(t, "fixture#python#3.11.0", "fixture#hello#1.0.0"); code != 0 {
		t.Fatalf("install python#3.11.0+hello exited %d", code)
	}
	assertPython(t, paths, "3.11.0")

	paths = f2SetupHome(t, url)
	if code := f2Install(t, "fixture#hello#1.0.0"); code != 0 {
		t.Fatalf("install hello alone exited %d", code)
	}
	assertPython(t, paths, "3.13.0")

	paths = f2SetupHome(t, url)
	if code := f2Install(t, "fixture#hello#1.0.0", "fixture#python#3.15.0"); code == 0 {
		t.Fatal("install hello+python#3.15.0 succeeded, want dependency_conflict")
	}
	if pkgs := f2ProfilePackages(t, paths); len(pkgs) != 0 {
		t.Fatalf("conflicting install left packages in closure: %v", pkgs)
	}
}

// env remove --no-deps keeps the orphaned dependency in the profile
// closure and store; a plain remove cascade-drops it.
func TestF2CLIRemoveNoDepsKeepsOrphan(t *testing.T) {
	url := f2Server(t)

	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#rootpkg#1.0.0"); code != 0 {
		t.Fatalf("install rootpkg exited %d", code)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "rootpkg#1.0.0", "--no-deps"}); code != 0 {
		t.Fatalf("remove --no-deps exited %d", code)
	}
	pkgs := f2ProfilePackages(t, paths)
	if _, present := pkgs["rootpkg"]; present {
		t.Fatalf("rootpkg still in closure after remove: %v", pkgs)
	}
	lib, ok := pkgs["libpkg"]
	if !ok {
		t.Fatalf("--no-deps remove dropped orphan libpkg: %v", pkgs)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, lib.Dir)); err != nil {
		t.Fatalf("libpkg store artifact gone after --no-deps remove: %v", err)
	}

	paths = f2SetupHome(t, url)
	if code := f2Install(t, "fixture#rootpkg#1.0.0"); code != 0 {
		t.Fatalf("install rootpkg (control) exited %d", code)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "rootpkg#1.0.0"}); code != 0 {
		t.Fatalf("plain remove exited %d", code)
	}
	if pkgs := f2ProfilePackages(t, paths); len(pkgs) != 0 {
		t.Fatalf("plain remove left closure %v, want empty (libpkg cascade-dropped)", pkgs)
	}
}

// --force allows the downgrade the guard otherwise rejects; without it
// the installed version is untouched.
func TestF2CLIForceDowngrade(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#demo#2.0.0"); code != 0 {
		t.Fatalf("install demo 2.0.0 exited %d", code)
	}
	if code := f2Install(t, "fixture#demo#1.0.0"); code == 0 {
		t.Fatal("downgrade without --force succeeded, want downgrade_requires_set_update")
	}
	if got := f2ProfilePackages(t, paths)["demo"]; got.Version != "2.0.0" {
		t.Fatalf("after rejected downgrade demo = %+v, want still 2.0.0", got)
	}
	if code := f2Install(t, "fixture#demo#1.0.0", "--force"); code != 0 {
		t.Fatalf("downgrade --force exited %d", code)
	}
	if got := f2ProfilePackages(t, paths)["demo"]; got.Version != "1.0.0" {
		t.Fatalf("after --force demo = %+v, want downgraded 1.0.0", got)
	}
}

// --reinstall re-downloads the already-installed same version; without
// the flag the same request downloads nothing.
func TestF2CLIReinstallRedownloads(t *testing.T) {
	var debDownloads atomic.Int64
	server := newTestRepositoryWithRequestHook(t, map[string][]byte{
		"demo-1": makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\nprintf 'demo-v1\\n'\n")),
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, ".deb") {
			debDownloads.Add(1)
		}
		return false
	})
	defer server.Close()

	paths := f2SetupHome(t, server.URL)
	if code := f2Install(t, "fixture#demo#1.0.0"); code != 0 {
		t.Fatalf("install demo exited %d", code)
	}
	if debDownloads.Load() == 0 {
		t.Fatal("first install downloaded no .deb, fixture broken")
	}

	debDownloads.Store(0)
	if code := f2Install(t, "fixture#demo#1.0.0"); code != 0 {
		t.Fatalf("repeat install exited %d", code)
	}
	if got := debDownloads.Load(); got != 0 {
		t.Fatalf("repeat install without --reinstall downloaded %d .deb(s), want 0 (skip as up-to-date)", got)
	}

	if code := f2Install(t, "fixture#demo#1.0.0", "--reinstall"); code != 0 {
		t.Fatalf("reinstall exited %d", code)
	}
	if got := debDownloads.Load(); got == 0 {
		t.Fatal("--reinstall downloaded no .deb, want a fresh download of the installed version")
	}
	if got := f2ProfilePackages(t, paths)["demo"]; got.Version != "1.0.0" {
		t.Fatalf("after --reinstall demo = %+v, want still 1.0.0", got)
	}
}

// M-1 (police verdict): --no-deps replacing a shared dependency must
// not silently break an untouched enabled package. hello (requiring
// python<=3.14.10) is enabled with python 3.11.0; installing
// python#3.15.0 --no-deps changes python, which is a changed requirer
// only for python itself — hello's now-unsatisfied dep is NOT forgiven,
// so the commit must fail and the closure stay at python 3.11.0.
func TestF2CLIInstallNoDepsSharedDepBreakageFails(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#hello#1.0.0", "fixture#python#3.11.0"); code != 0 {
		t.Fatalf("install hello+python#3.11.0 exited %d", code)
	}
	if code := f2Install(t, "fixture#python#3.15.0", "--no-deps"); code == 0 {
		t.Fatal("install python#3.15.0 --no-deps succeeded, want commit validation to reject breaking untouched hello")
	}
	pkgs := f2ProfilePackages(t, paths)
	if got := pkgs["python"]; got.Version != "3.11.0" {
		t.Fatalf("after rejected --no-deps install python = %+v, want unchanged 3.11.0; closure=%v", got, pkgs)
	}
	if _, ok := pkgs["hello"]; !ok {
		t.Fatalf("hello lost from closure after rejected install: %v", pkgs)
	}
}

// M-1 (police verdict): env remove --no-deps must not remove a target
// required by a retained orphan. Chain toppkg -> rootpkg -> libpkg:
// removing toppkg --no-deps leaves rootpkg as an orphan requiring
// libpkg; removing libpkg --no-deps afterwards must fail validation
// (rootpkg is untouched by that plan, so its dep is not forgiven) and
// leave the closure unchanged.
func TestF2CLIRemoveNoDepsOrphanRequirerFails(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#toppkg#1.0.0"); code != 0 {
		t.Fatalf("install toppkg exited %d", code)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "toppkg#1.0.0", "--no-deps"}); code != 0 {
		t.Fatalf("remove toppkg --no-deps exited %d", code)
	}
	pkgs := f2ProfilePackages(t, paths)
	if _, ok := pkgs["rootpkg"]; !ok {
		t.Fatalf("rootpkg orphan not retained after toppkg --no-deps remove: %v", pkgs)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "libpkg#1.0.0", "--no-deps"}); code == 0 {
		t.Fatal("remove libpkg --no-deps succeeded, want validation failure (retained orphan rootpkg requires libpkg)")
	}
	pkgs = f2ProfilePackages(t, paths)
	if _, ok := pkgs["libpkg"]; !ok {
		t.Fatalf("libpkg removed despite rejected remove: %v", pkgs)
	}
	if _, ok := pkgs["rootpkg"]; !ok {
		t.Fatalf("rootpkg lost despite rejected remove: %v", pkgs)
	}
}
