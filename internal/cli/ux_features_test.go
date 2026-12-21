package cli

import (
	"context"
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/repository/apt"
	versionpkg "github.com/oversonv/snowman/internal/version"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserMessageIncludesDetail(t *testing.T) {
	err := appError("unknown_flag", "--bogus").(*applicationError)
	msg := err.UserMessage()
	if !strings.Contains(msg, "--bogus") {
		t.Fatalf("userMessage() = %q, want it to include detail --bogus", msg)
	}
}

func TestSimplifiedSpecParsers(t *testing.T) {
	repo, name, ver, err := versionpkg.ParseInstallSpec("main#neofetch#latest")
	if err != nil || repo != "main" || name != "neofetch" || ver != "latest" {
		t.Fatalf("versionpkg.ParseInstallSpec(main#neofetch#latest) = (%q,%q,%q,%v)", repo, name, ver, err)
	}
	for _, spec := range []string{"neofetch", "main#neofetch", "neofetch#7.1.0", "main#latest", ""} {
		if _, _, _, err := versionpkg.ParseInstallSpec(spec); err == nil {
			t.Errorf("versionpkg.ParseInstallSpec(%q) unexpectedly succeeded", spec)
		}
	}

	// LEG-03: the canonical stored grammar is strict #-only; the legacy
	// name==version form is migrated only at ingest boundaries via
	// CanonicalizeStoredSpec.
	if _, _, err := versionpkg.ParseStoredPackageVersion("neofetch==7.1.0"); err == nil {
		t.Fatal("ParseStoredPackageVersion accepted legacy name==version spec")
	}
	name, ver, err = versionpkg.ParseStoredPackageVersion("neofetch#7.1.0")
	if err != nil || name != "neofetch" || ver != "7.1.0" || versionpkg.FormatPackageVersion(name, ver) != "neofetch#7.1.0" {
		t.Fatalf("canonical stored spec was not parsed: (%q,%q,%v)", name, ver, err)
	}
	canonical, migrated, err := versionpkg.CanonicalizeStoredSpec("neofetch==7.1.0")
	if err != nil || canonical != "neofetch#7.1.0" || !migrated {
		t.Fatalf("legacy stored spec was not migrated: (%q,%t,%v)", canonical, migrated, err)
	}
	canonical, migrated, err = versionpkg.CanonicalizeStoredSpec("neofetch#7.1.0")
	if err != nil || canonical != "neofetch#7.1.0" || migrated {
		t.Fatalf("canonical stored spec was rewritten: (%q,%t,%v)", canonical, migrated, err)
	}

	rName, rVer, err := versionpkg.ParseRemoveSpec("neofetch#latest")
	if err != nil || rName != "neofetch" || rVer != "latest" {
		t.Fatalf("versionpkg.ParseRemoveSpec(neofetch#latest) = (%q,%q,%v)", rName, rVer, err)
	}
	if _, _, err := versionpkg.ParseRemoveSpec("neofetch"); err == nil {
		t.Fatal("versionpkg.ParseRemoveSpec accepted a package without an explicit version")
	}

	fName, fVer, err := versionpkg.ParseFreezeSpec("neofetch#7.1.0")
	if err != nil || fName != "neofetch" || fVer != "7.1.0" {
		t.Fatalf("versionpkg.ParseFreezeSpec(neofetch#7.1.0) = (%q,%q,%v)", fName, fVer, err)
	}
	if _, _, err := versionpkg.ParseFreezeSpec("neofetch"); err == nil {
		t.Fatal("versionpkg.ParseFreezeSpec accepted a package without an explicit version")
	}

	uRepo, uSel, err := versionpkg.ParseUpdateSpec("main#all#latest")
	if err != nil || uRepo != "main" || uSel != "all" {
		t.Fatalf("versionpkg.ParseUpdateSpec(main#all#latest) = (%q,%q,%v)", uRepo, uSel, err)
	}
	if _, _, err := versionpkg.ParseUpdateSpec(""); err == nil {
		t.Fatal("versionpkg.ParseUpdateSpec accepted an empty selector")
	}
}

func TestParseArgumentsNewFlags(t *testing.T) {
	opts, err := parseArguments([]string{"--profile=work", "-n", "-y", "--refresh", "install", "neofetch"})
	if err != nil {
		t.Fatalf("parseArguments failed: %v", err)
	}
	if opts.profile != "work" || !opts.dryRun || !opts.yes || !opts.refresh {
		t.Fatalf("unexpected options: %+v", opts)
	}
	if len(opts.positional) != 2 || opts.positional[0] != "install" || opts.positional[1] != "neofetch" {
		t.Fatalf("unexpected positional: %#v", opts.positional)
	}
}

func TestRepositoryDiskCacheAndProvides(t *testing.T) {
	// SEC-02: an unsigned, fabricated cache entry must never be trusted.
	// The index under test now comes from a signed fixture repository
	// (testAPTRepository, apt_fixture_test.go), fetched and gpgv-verified
	// through LoadRepositoryIndex, which populates the disk cache with
	// verification material.
	cacheDir := t.TempDir()
	packages := []string{
		"Package: gawk\nVersion: 5.3.0\nArchitecture: aarch64\nFilename: pool/gawk.deb\nSize: 12345\nSHA256: " + strings.Repeat("a", 64) + "\nProvides: awk\nDescription: GNU awk pattern scanning language\n",
	}
	server := testAPTRepository(t, "aarch64", packages)
	ch := Channel{Name: "termux", URL: server.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"}

	seeded := RepositoryIndex{
		Debian: true,
		Packages: map[string]map[string]RepositoryVersion{
			"gawk": {
				"5.3.0": {
					Package:     "gawk",
					Version:     "5.3.0",
					File:        "pool/evil.deb",
					SHA256:      strings.Repeat("e", 64),
					Provides:    "awk",
					Description: "GNU awk pattern scanning language",
					Debian:      true,
				},
			},
		},
	}
	apt.SaveRepositoryIndexToDiskCache(cacheDir, ch, seeded)
	if _, ok := apt.LoadRepositoryIndexFromDiskCache(cacheDir, ch); ok {
		t.Fatal("unsigned seeded cache was trusted as a disk cache hit")
	}

	idx, err := apt.LoadRepositoryIndex(context.Background(), ch, apt.CacheOptions{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if providers := idx.Provides["awk"]; len(providers) != 1 || providers[0] != "gawk" {
		t.Fatalf("unexpected Provides index: %#v", idx.Provides)
	}
	if entry := idx.Packages["gawk"]["5.3.0"]; entry.File != "pool/gawk.deb" || entry.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("verified fetch did not return signed fixture entry: %#v", entry)
	}

	// The verified cache must hit offline, with the same packages/provides.
	server.Close()
	loaded, ok := apt.LoadRepositoryIndexFromDiskCache(cacheDir, ch)
	if !ok {
		t.Fatal("expected disk cache hit for verified cache")
	}
	if entry := loaded.Packages["gawk"]["5.3.0"]; len(loaded.Packages["gawk"]) != 1 || entry.File != "pool/gawk.deb" || entry.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("cached index mismatch: %#v", loaded)
	}
	if providers := loaded.Provides["awk"]; len(providers) != 1 || providers[0] != "gawk" {
		t.Fatalf("cached Provides index mismatch: %#v", loaded.Provides)
	}
}

func TestDryRunInstallMakesNoChanges(t *testing.T) {
	artifact := makeTestPackage(t, "neofetch", "1.2.3", nil, []byte("#!/bin/sh\necho hi\n"))
	server := newTestRepository(t, map[string][]byte{"neofetch": artifact})
	defer server.Close()

	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}

	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--dry-run", "install", "main#neofetch#latest"})
	})
	if code != 0 {
		t.Fatalf("dry-run install exit code = %d, want 0; out=%s", code, stdout)
	}
	if !strings.Contains(stdout, "[dry-run] No changes were made.") {
		t.Fatalf("expected dry-run notice in output, got: %s", stdout)
	}

	reloaded, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Enabled) != 0 {
		t.Fatalf("dry-run modified enabled packages: %#v", reloaded.Enabled)
	}
}

func TestStoreGCAndDoctorCLI(t *testing.T) {
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(paths.Store, "orphan-pkg-1.0")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "data"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"store", "gc"})
	})
	if code != 0 {
		t.Fatalf("store gc exit code = %d, want 0; out=%s", code, stdout)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("expected orphan store dir to be removed, stat err=%v", err)
	}
}

func TestDryRunDoesNotDownloadDeb(t *testing.T) {
	artifact := makeTestPackage(t, "neofetch", "1.2.3", nil, []byte("#!/bin/sh\necho hi\n"))
	debRequested := false
	server := newTestRepositoryWithRequestHook(t, map[string][]byte{"neofetch": artifact}, func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, ".deb") {
			debRequested = true
		}
		return false
	})
	defer server.Close()

	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}

	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--dry-run", "install", "main#neofetch#latest"})
	})
	if code != 0 {
		t.Fatalf("dry-run install exit code = %d, want 0; out=%s", code, stdout)
	}
	if debRequested {
		t.Fatal("dry-run should not download .deb archive")
	}
	if strings.Contains(stdout, "Installation Complete") || strings.Contains(stdout, "Installed ") {
		t.Fatalf("dry-run output should not claim installation completed: %s", stdout)
	}
	if !strings.Contains(stdout, "Would apply changes to") {
		t.Fatalf("dry-run output missing 'Would apply changes to': %s", stdout)
	}
}

func TestGroupHelpAndHelpTopic(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles"})
	})
	if code != 2 || !strings.Contains(stderr, "profiles list") {
		t.Fatalf("runCLI(profiles) = (%d, %q)", code, stderr)
	}

	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"help", "profiles"})
	})
	if code != 0 || !strings.Contains(stdout, "profiles rollback") {
		t.Fatalf("runCLI(help profiles) = (%d, %q)", code, stdout)
	}
}

func TestCheckPackageConflicts(t *testing.T) {
	plan := app.NewPackagePlan()
	plan.Resolved["vim"] = InstalledPackage{Name: "vim", Version: "9.0.0"}
	err := app.CheckPackageConflicts("neovim", "vim", plan, Database{})
	if err == nil || !isApplicationError(err, "dependency_conflict") {
		t.Fatalf("expected dependency_conflict error, got %v", err)
	}
}

func TestFilesOwnsWhyAndJSONCLI(t *testing.T) {
	artifact := makeTestPackage(t, "hello", "1.0.0", nil, []byte("#!/bin/sh\necho hello\n"))
	server := newTestRepository(t, map[string][]byte{"hello": artifact})
	defer server.Close()

	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"-y", "install", "main#hello#latest"}); code != 0 {
		t.Fatalf("install hello failed with code %d", code)
	}

	for _, argv := range [][]string{
		{"files", "hello#1.0.0"},
		{"--json", "files", "hello#1.0.0"},
		{"owns", "hello"},
		{"--json", "owns", "hello"},
		{"why", "hello#1.0.0"},
		{"--json", "why", "hello#1.0.0"},
		{"--json", "env", "list"},
		{"--json", "env", "list-store"},
		{"--json", "channel", "list"},
		{"--json", "profiles", "list"},
		{"--json", "search", "--installed"},
	} {
		code, stdout := captureOutputFile(t, &os.Stdout, func() int {
			return runCLI(context.Background(), argv)
		})
		if code != 0 {
			t.Fatalf("%v exit code = %d, want 0; out=%s", argv, code, stdout)
		}
		if strings.TrimSpace(stdout) == "" {
			t.Fatalf("%v produced empty stdout", argv)
		}
	}
}

func TestShellCompletionCLI(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		code, stdout := captureOutputFile(t, &os.Stdout, func() int {
			return runCLI(context.Background(), []string{"completion", shell})
		})
		if code != 0 || !strings.Contains(stdout, "snowman") {
			t.Fatalf("completion %s = (%d, %q)", shell, code, stdout)
		}
	}
	if code := runCLI(context.Background(), []string{"completion", "powershell"}); code == 0 {
		t.Fatal("expected unsupported shell to fail")
	}
}
