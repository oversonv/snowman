package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/repository/apt"
	"github.com/oversonv/snowman/internal/store"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"time"
)

func TestSystemPackageStatusSatisfiesDebianDependencies(t *testing.T) {
	prefix := t.TempDir()
	statusPath := filepath.Join(prefix, "var", "lib", "dpkg", "status")
	if err := os.MkdirAll(filepath.Dir(statusPath), 0o755); err != nil {
		t.Fatal(err)
	}
	status := "Package: bash\nStatus: install ok installed\nVersion: 5.2.37-1\nArchitecture: " + platform.DebianArchitecture() + "\n\nPackage: not-installed\nStatus: deinstall ok config-files\nVersion: 1.0-1\n"
	if err := os.WriteFile(statusPath, []byte(status), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SNOWMAN_DPKG_STATUS", statusPath)
	if version, ok := app.SystemPackageVersion("bash"); !ok || version != "5.2.37-1" {
		t.Fatalf("installed system package was not found: %q %v", version, ok)
	}
	if _, ok := app.SystemPackageVersion("not-installed"); ok {
		t.Fatal("package with config-files status must not count as installed")
	}
	alternatives, err := store.ParseDependencyGroup("bash>=5.0 | busybox")
	if err != nil {
		t.Fatal(err)
	}
	if !app.DependencyGroupSatisfiedInDatabase(store.EmptyDatabase(), alternatives) {
		t.Fatal("installed system bash should satisfy an alternative dependency group")
	}
}
func TestAPTInstallLatestDebEndToEndWithSystemDependency(t *testing.T) {
	architecture := platform.DebianArchitecture()
	deb := makeDebFixture(t,
		"Package: neofetch\nVersion: 7.1.0-1\nArchitecture: all\nDepends: bash\nDescription: integration test package\n",
		[]debFixtureEntry{{Name: "./data/data/com.termux/files/usr/bin/neofetch", Data: []byte("#!/bin/sh\nprintf 'Snowman APT integration\\n'\n"), Mode: 0o755}},
		"",
	)
	packageSum := sha256.Sum256(deb)
	filename := "pool/main/n/neofetch/neofetch_7.1.0-1_all.deb"
	packagesRaw := []byte(fmt.Sprintf(
		"Package: neofetch\nVersion: 7.1.0-1\nArchitecture: all\nFilename: %s\nSize: %d\nSHA256: %s\nDepends: bash\nDescription: integration test package\n",
		filename, len(deb), hex.EncodeToString(packageSum[:]),
	))
	compressed := gzipBytes(t, packagesRaw)
	indexSum := sha256.Sum256(compressed)
	release := fmt.Sprintf(
		"Origin: Termux integration fixture\nSuite: stable\nCodename: stable\nDate: %s\nArchitectures: aarch64 arm i686 x86_64 amd64 arm64 i386\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.gz\n",
		time.Now().UTC().Format(time.RFC1123), hex.EncodeToString(indexSum[:]), len(compressed), architecture,
	)
	signature := signAPTTestRelease(t, []byte(release))
	basePath := "/apt/termux-main"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case basePath + "/dists/stable/Release":
			_, _ = w.Write([]byte(release))
		case basePath + "/dists/stable/Release.gpg":
			_, _ = w.Write(signature)
		case basePath + "/dists/stable/main/binary-" + architecture + "/Packages.gz":
			_, _ = w.Write(compressed)
		case basePath + "/" + filename:
			_, _ = w.Write(deb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	prefix := t.TempDir()
	statusPath := filepath.Join(prefix, "var", "lib", "dpkg", "status")
	if err := os.MkdirAll(filepath.Dir(statusPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusPath, []byte("Package: bash\nStatus: install ok installed\nVersion: 5.2.37-1\nArchitecture: "+architecture+"\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", prefix)

	home := t.TempDir()
	t.Setenv("HOME", home)
	paths := platform.PathsForHome(home)
	settings := Settings{Channels: []Channel{{
		Name: "fixture", URL: server.URL + basePath,
		Distribution: "stable", Component: "main", Architecture: architecture,
	}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "fixture#neofetch#latest"}); code != 0 {
		t.Fatalf("CLI env install fixture#neofetch#latest exited with code %d", code)
	}

	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	installed, ok := currentProfileDatabase(t, paths, db).Packages["neofetch"]
	if !ok || installed.Version != "7.1.0-1" || installed.Source != "fixture" {
		t.Fatalf("installed package record is incorrect: %#v", installed)
	}
	if err := store.VerifyStoredPackage(paths, installed); err != nil {
		t.Fatalf("installed DEB failed store verification: %v", err)
	}
	link := filepath.Join(paths.Bin, "neofetch")
	if _, err := os.Stat(link); err != nil {
		t.Fatalf("entrypoint link was not created: %v", err)
	}
	output, err := exec.Command(link).CombinedOutput()
	if err != nil {
		t.Fatalf("installed entrypoint did not execute: %v: %s", err, output)
	}
	if !strings.Contains(string(output), "Snowman APT integration") {
		t.Fatalf("unexpected entrypoint output: %q", output)
	}
}
func TestCLIProfileRollbackRestoresPreviousPackageWithoutNetwork(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is unavailable; command execution check skipped")
	}
	var offline atomic.Bool
	var offlineRequests atomic.Int64
	makeDemo := func(version, marker string) []byte {
		t.Helper()
		control := fmt.Sprintf("Package: demo\nVersion: %s\nArchitecture: all\nDescription: rollback integration fixture\n", version)
		payload := []byte(fmt.Sprintf("#!%s\nprintf '%s\\n'\n", shell, marker))
		return makeDebFixture(t, control, []debFixtureEntry{{
			Name: "./data/data/com.termux/files/usr/bin/demo",
			Data: payload,
			Mode: 0o755,
		}}, "")
	}
	server := newTestRepositoryWithRequestHook(t, map[string][]byte{
		"demo-1": makeDemo("1.0.0", "demo-v1"),
		"demo-2": makeDemo("2.0.0", "demo-v2"),
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if !offline.Load() {
			return false
		}
		offlineRequests.Add(1)
		http.Error(w, "repository unavailable during rollback", http.StatusServiceUnavailable)
		return true
	})
	defer server.Close()

	home := t.TempDir()
	prefix := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PREFIX", prefix)
	paths := platform.PathsForHome(home)
	settings := Settings{Channels: []Channel{{
		Name: "fixture", URL: server.URL, Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture(),
	}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "fixture#demo#1.0.0"}); code != 0 {
		t.Fatalf("install version 1.0.0 exited with code %d", code)
	}

	generations, _, err := config.ListProfileGenerations(paths, "default")
	if err != nil {
		t.Fatal(err)
	}
	var previousGeneration string
	for _, generation := range generations {
		if len(generation.Enabled) == 1 && generation.Enabled[0] == "fixture#demo#1.0.0" {
			previousGeneration = generation.ID
			break
		}
	}
	if previousGeneration == "" {
		t.Fatalf("generation for demo#1.0.0 not found: %#v", generations)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "fixture#demo#2.0.0"}); code != 0 {
		t.Fatalf("install version 2.0.0 exited with code %d", code)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "demo#2.0.0"}); code != 0 {
		t.Fatalf("remove version 2.0.0 exited with code %d", code)
	}

	// Rollback must use the retained Store artifact and must not contact APT.
	offline.Store(true)
	if code := runCLI(context.Background(), []string{"profiles", "rollback", "default", previousGeneration}); code != 0 {
		t.Fatalf("offline profile rollback exited with code %d", code)
	}
	if count := offlineRequests.Load(); count != 0 {
		t.Fatalf("rollback made %d repository request(s) while offline", count)
	}
	profile, err := config.LoadDefaultSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(profile.Enabled) != 1 || profile.Enabled[0] != "fixture#demo#1.0.0" {
		t.Fatalf("rollback did not restore version 1 declaration: %#v", profile.Enabled)
	}
	activeGeneration, err := profilefiles.ReadCurrent(paths.Profiles, profile.ProfileName)
	if err != nil || activeGeneration != previousGeneration {
		t.Fatalf("rollback active generation = %q, want %q: %v", activeGeneration, previousGeneration, err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	installed, ok := store.DatabaseForProfile(db, profile).Packages["demo"]
	if !ok || installed.Version != "1.0.0" {
		t.Fatalf("profile closure did not restore version 1.0.0: %#v", installed)
	}
	if err := store.VerifyStoredPackage(paths, installed); err != nil {
		t.Fatalf("restored package failed Store verification: %v", err)
	}
	link := filepath.Join(paths.Bin, "demo")
	output, err := exec.Command(link).CombinedOutput()
	if err != nil {
		t.Fatalf("restored command did not execute: %v: %s", err, output)
	}
	if !strings.Contains(string(output), "demo-v1") {
		t.Fatalf("rollback executed wrong package payload: %q", output)
	}
}
func TestSystemPackageStatusRejectsForeignArchitecture(t *testing.T) {
	foreign := "arm64"
	if platform.DebianArchitecture() == foreign {
		foreign = "amd64"
	}
	prefix := t.TempDir()
	statusPath := filepath.Join(prefix, "var", "lib", "dpkg", "status")
	if err := os.MkdirAll(filepath.Dir(statusPath), 0o755); err != nil {
		t.Fatal(err)
	}
	status := "Package: foreign-tool\nStatus: install ok installed\nVersion: 1.0-1\nArchitecture: " + foreign + "\n"
	if err := os.WriteFile(statusPath, []byte(status), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", prefix)
	if _, ok := app.SystemPackageVersion("foreign-tool"); ok {
		t.Fatalf("foreign-architecture package %q incorrectly satisfied local dependency", foreign)
	}
}

func TestRepositorySelectionUsesDebianVersionOrdering(t *testing.T) {
	packages := []string{
		"Package: demo\nVersion: 1.0~rc1-1\nArchitecture: all\nFilename: pool/demo-rc.deb\nSize: 100\nSHA256: " + strings.Repeat("a", 64),
		"Package: demo\nVersion: 1.0-1\nArchitecture: all\nFilename: pool/demo-final.deb\nSize: 100\nSHA256: " + strings.Repeat("b", 64),
	}
	server := testAPTRepository(t, platform.DebianArchitecture(), packages)
	defer server.Close()
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture()}}}
	if _, err := apt.LoadRepositoryIndex(context.Background(), settings.Channels[0], apt.CacheOptions{}); err != nil {
		t.Fatalf("failed loading test APT repository: %v", err)
	}
	_, _, version, _, err := apt.SelectRepositoryVersionCached(context.Background(), settings, "demo", ">=1.0~rc1-1", "", apt.CacheOptions{}, nil)
	if err != nil || version != "1.0-1" {
		t.Fatalf("Debian version ordering did not choose the final release: version=%q err=%v", version, err)
	}
}
