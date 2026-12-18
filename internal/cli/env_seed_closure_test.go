package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/archive/deb"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

// mutableAPTRepo is a signed httptest APT repository whose index can be
// swapped between phases, modelling the rolling Termux index that drops
// older versions. It mirrors newTestRepositoryWithRequestHook but
// regenerates (and re-signs) the Release/Packages index on every set.
type mutableAPTRepo struct {
	mu         sync.Mutex
	release    []byte
	signature  []byte
	compressed []byte
	files      map[string][]byte
	arch       string
}

func (r *mutableAPTRepo) set(t *testing.T, artifacts map[string][]byte) {
	t.Helper()
	artifactFiles := map[string][]byte{}
	paragraphs := []string{}
	for _, raw := range artifacts {
		manifest, _, err := store.InspectPackageArchive(context.Background(), raw)
		if err != nil {
			t.Fatalf("test fixture is not a valid .deb: %v", err)
		}
		name := manifest.Name
		version := manifest.Version
		arch := manifest.Architecture
		if arch == "" {
			arch = "all"
		}
		filename := fmt.Sprintf("pool/main/%s/%s/%s_%s_%s.deb", name[:1], name, name, version, arch)
		controlRaw := testDebControl(t, raw)
		fields, err := deb.ParseControlFieldsStrict(string(controlRaw))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		paragraph := fmt.Sprintf("Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nSHA256: %s\n", name, version, arch, filename, len(raw), hex.EncodeToString(sum[:]))
		if fields["depends"] != "" {
			paragraph += "Depends: " + strings.ReplaceAll(fields["depends"], "\n", "\n ") + "\n"
		}
		paragraphs = append(paragraphs, paragraph)
		artifactFiles[filename] = raw
	}
	compressed := gzipBytes(t, []byte(strings.Join(paragraphs, "\n")))
	sum := sha256.Sum256(compressed)
	release := fmt.Sprintf("Origin: Snowman test repository\nSuite: stable\nCodename: stable\nDate: %s\nArchitectures: %s\nComponents: main\nSHA256:\n %s %d main/binary-%s/Packages.gz\n", time.Now().UTC().Format(time.RFC1123), r.arch, hex.EncodeToString(sum[:]), len(compressed), r.arch)
	signature := signAPTTestRelease(t, []byte(release))

	r.mu.Lock()
	defer r.mu.Unlock()
	r.release = []byte(release)
	r.signature = signature
	r.compressed = compressed
	r.files = artifactFiles
}

func (r *mutableAPTRepo) snapshot() ([]byte, []byte, []byte, map[string][]byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	files := make(map[string][]byte, len(r.files))
	for k, v := range r.files {
		files[k] = v
	}
	return r.release, r.signature, r.compressed, files
}

func newMutableAPTRepo(t *testing.T, initial map[string][]byte) (*httptest.Server, *mutableAPTRepo) {
	t.Helper()
	repo := &mutableAPTRepo{arch: platform.DebianArchitecture(), files: map[string][]byte{}}
	repo.set(t, initial)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release, signature, compressed, files := repo.snapshot()
		switch r.URL.Path {
		case "/dists/stable/Release":
			_, _ = w.Write(release)
		case "/dists/stable/Release.gpg":
			_, _ = w.Write(signature)
		case "/dists/stable/main/binary-" + repo.arch + "/Packages.gz":
			_, _ = w.Write(compressed)
		default:
			if artifact, ok := files[strings.TrimPrefix(r.URL.Path, "/")]; ok {
				_, _ = w.Write(artifact)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, repo
}

type seedClosureFixture struct {
	paths platform.AppPaths
	repo  *mutableAPTRepo
	debA1 []byte
	debA2 []byte
	debB  []byte
}

func newSeedClosureFixture(t *testing.T) seedClosureFixture {
	t.Helper()
	debA1 := makeTestPackage(t, "pkga", "1.0.0", nil, []byte("#!/bin/sh\necho pkga-v1\n"))
	debA2 := makeTestPackage(t, "pkga", "2.0.0", nil, []byte("#!/bin/sh\necho pkga-v2\n"))
	debB := makeTestPackage(t, "pkgb", "1.0.0", nil, []byte("#!/bin/sh\necho pkgb-v1\n"))

	server, repo := newMutableAPTRepo(t, map[string][]byte{"a1": debA1, "b": debB})

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PREFIX", t.TempDir())
	paths := platform.PathsForHome(home)
	settings := domain.Settings{Channels: []domain.Channel{{
		Name: "fixture", URL: server.URL, Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture(),
	}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	return seedClosureFixture{paths: paths, repo: repo, debA1: debA1, debA2: debA2, debB: debB}
}

func (f seedClosureFixture) install(t *testing.T, spec string) (app.PackageInstallPlan, error) {
	t.Helper()
	var captured *app.PackageInstallPlan
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	err := app.EnvInstallManyForProfileWithProgressWithOptions(f.paths, []string{spec}, "", opts, nil, func(plan app.PackageInstallPlan) {
		cp := plan
		captured = &cp
	})
	if err != nil {
		return app.PackageInstallPlan{}, err
	}
	if captured == nil {
		t.Fatalf("install %s: onPlan was not invoked", spec)
	}
	return *captured, nil
}

func (f seedClosureFixture) installed(t *testing.T) map[string]domain.InstalledPackage {
	t.Helper()
	db, err := store.LoadDatabase(f.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadSettings(f.paths)
	if err != nil {
		t.Fatal(err)
	}
	return store.DatabaseForProfile(db, settings).Packages
}

// Rolling-index regression: pkga 1.0.0 falls out of the index (only
// pkga 2.0.0 remains). Installing the unrelated pkgb must succeed from
// the installed state, leave pkga at 1.0.0, and not list pkga as a change.
func TestEnvInstallSeedsInstalledRootWhenVersionLeavesIndex(t *testing.T) {
	fix := newSeedClosureFixture(t)

	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("phase 1 install pkga#1.0.0: %v", err)
	}
	if got := fix.installed(t)["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("phase 1 installed pkga = %+v, want version 1.0.0", got)
	}

	// Index now serves ONLY pkga 2.0.0 (plus pkgb).
	fix.repo.set(t, map[string][]byte{"a2": fix.debA2, "b": fix.debB})

	plan, err := fix.install(t, "fixture#pkgb#latest")
	if err != nil {
		t.Fatalf("phase 2 install pkgb#latest with pkga#1.0.0 gone from index: %v", err)
	}
	for _, change := range plan.Changes {
		if change.Package.Name == "pkga" {
			t.Fatalf("phase 2 listed unrelated pkga as a change: %+v (all: %+v)", change, plan.Changes)
		}
	}
	installed := fix.installed(t)
	if got := installed["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("pkga changed unexpectedly: %+v, want still 1.0.0", got)
	}
	if got := installed["pkgb"]; got.Version != "1.0.0" {
		t.Fatalf("pkgb after phase 2 = %+v, want installed 1.0.0", got)
	}

	// Remove never consults the index for retained roots; removing pkgb
	// while pkga#1.0.0 is absent from the index must also succeed.
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.EnvRemoveManyForProfileWithProgressWithOptions(fix.paths, []string{"pkgb#latest"}, "", opts, nil, nil); err != nil {
		t.Fatalf("remove pkgb with pkga#1.0.0 absent from index: %v", err)
	}
	if _, present := fix.installed(t)["pkgb"]; present {
		t.Fatal("pkgb still installed after remove")
	}
	if got := fix.installed(t)["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("pkga after remove = %+v, want still 1.0.0", got)
	}
}

// PROFILE-P1 supersedes the old stored-`pkga#latest` seeding
// behavior: a stored "latest" spec is now refused by the env
// install gate (stored specs must be concrete; "latest" is only
// for cloud-facing requests). The seed-time latest tolerance code
// stays in place behind the gate (defense in depth) but is
// unreachable for gated ops. The refusal must name the entry and
// leave the profile/installed state untouched.
func TestEnvInstallRefusesLatestStoredRoot(t *testing.T) {
	fix := newSeedClosureFixture(t)

	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("phase 1 install pkga#1.0.0: %v", err)
	}
	settings, err := config.LoadSettings(fix.paths)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	if err := config.WriteProfile(fix.paths, filepath.Base(settings.ProfilePath), []string{"pkga#latest"}); err != nil {
		t.Fatalf("rewrite profile with pkga#latest: %v", err)
	}
	profileBefore, err := os.ReadFile(settings.ProfilePath)
	if err != nil {
		t.Fatalf("read profile before: %v", err)
	}

	// Even the cloud-facing `fixture#pkgb#latest` request — valid in
	// itself — must refuse because the PROFILE is invalid.
	if _, err := fix.install(t, "fixture#pkgb#latest"); err == nil {
		t.Fatal("install with pkga#latest stored succeeded, want gate refusal")
	} else if !strings.Contains(err.Error(), "pkga#latest") || !strings.Contains(err.Error(), "concrete") {
		t.Fatalf("install error = %v, want detail naming pkga#latest as non-concrete", err)
	}

	profileAfter, err := os.ReadFile(settings.ProfilePath)
	if err != nil {
		t.Fatalf("read profile after: %v", err)
	}
	if string(profileBefore) != string(profileAfter) {
		t.Fatalf("profile changed on gate refusal:\nbefore: %s\nafter:  %s", profileBefore, profileAfter)
	}
	if got := fix.installed(t)["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("pkga changed unexpectedly: %+v, want still 1.0.0", got)
	}
	if _, present := fix.installed(t)["pkgb"]; present {
		t.Fatal("pkgb installed despite gate refusal")
	}
	// profiles update refuses the same profile.
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.UpdateProfileWithPlanWithOptions(fix.paths, "", true, opts, nil); err == nil {
		t.Fatal("profiles update with pkga#latest stored succeeded, want gate refusal")
	} else if !strings.Contains(err.Error(), "pkga#latest") {
		t.Fatalf("profiles update error = %v, want detail naming pkga#latest", err)
	}
}

// When only a transitive dependency's artifact is broken (the root
// itself verifies), seeding must repair just that dependency from the
// index instead of re-resolving the root through the rolling index —
// the root version may already have left the index, which used to fail
// the unrelated install with version_not_found naming the root.
func TestEnvInstallRepairsBrokenDependencyWithoutRootInIndex(t *testing.T) {
	debLib := makeTestPackage(t, "pkglib", "1.0.0", nil, []byte("#!/bin/sh\necho pkglib-v1\n"))
	// Newer satisfying pkglib indexed only in phase 2: F2 repair must
	// prefer the exact installed 1.0.0 over this newer constraint match.
	debLibNewer := makeTestPackage(t, "pkglib", "1.1.0", nil, []byte("#!/bin/sh\necho pkglib-v1.1\n"))
	debA1 := makeTestPackage(t, "pkga", "1.0.0", []string{"pkglib>=1.0.0"}, []byte("#!/bin/sh\necho pkga-v1\n"))
	debA2 := makeTestPackage(t, "pkga", "2.0.0", []string{"pkglib>=1.0.0"}, []byte("#!/bin/sh\necho pkga-v2\n"))
	debB := makeTestPackage(t, "pkgb", "1.0.0", nil, []byte("#!/bin/sh\necho pkgb-v1\n"))

	server, repo := newMutableAPTRepo(t, map[string][]byte{"a1": debA1, "lib": debLib, "b": debB})
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PREFIX", t.TempDir())
	paths := platform.PathsForHome(home)
	settings := domain.Settings{Channels: []domain.Channel{{
		Name: "fixture", URL: server.URL, Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture(),
	}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	fix := seedClosureFixture{paths: paths, repo: repo, debA2: debA2, debB: debB}

	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("phase 1 install pkga#1.0.0: %v", err)
	}
	installed := fix.installed(t)
	if got := installed["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("phase 1 pkga = %+v, want 1.0.0", got)
	}
	lib := installed["pkglib"]
	if lib.Dir == "" {
		t.Fatalf("pkglib installed record has no Dir: %+v", lib)
	}
	// Corrupt only the dependency payload; pkga itself stays intact.
	payloadDir := filepath.Join(paths.Store, lib.Dir, "payload")
	var payloadFile string
	err := filepath.WalkDir(payloadDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr == nil && !entry.IsDir() && payloadFile == "" {
			payloadFile = path
		}
		return walkErr
	})
	if err != nil {
		t.Fatalf("walk pkglib payload: %v", err)
	}
	if payloadFile == "" {
		t.Fatal("no payload file under pkglib Dir")
	}
	if err := os.WriteFile(payloadFile, []byte("corrupted"), 0o755); err != nil {
		t.Fatalf("corrupt pkglib payload: %v", err)
	}

	// Index now serves ONLY pkga 2.0.0 (plus pkglib 1.0.0 AND the newer
	// satisfying pkglib 1.1.0, and pkgb). The exact installed pkglib
	// 1.0.0 IS indexed, so F2 repair must use it with no upgrade drift.
	repo.set(t, map[string][]byte{"a2": debA2, "lib": debLib, "libnew": debLibNewer, "b": debB})

	plan, err := fix.install(t, "fixture#pkgb#latest")
	if err != nil {
		t.Fatalf("phase 2 install pkgb#latest with corrupted pkglib and pkga#1.0.0 gone from index: %v", err)
	}
	for _, change := range plan.Changes {
		if change.Package.Name == "pkga" {
			t.Fatalf("phase 2 listed unrelated pkga as a change: %+v (all: %+v)", change, plan.Changes)
		}
	}
	// F2/F4: the repaired dep must appear in Changes at its EXACT
	// installed version (1.0.0 is indexed alongside the newer
	// satisfying 1.1.0) — no silent upgrade drift.
	foundRepair := false
	for _, change := range plan.Changes {
		if change.Package.Name == "pkglib" {
			foundRepair = true
			if change.Package.Version != "1.0.0" {
				t.Fatalf("repaired pkglib change = %+v, want exact installed 1.0.0 (no upgrade drift to 1.1.0)", change)
			}
		}
	}
	if !foundRepair {
		t.Fatalf("repaired pkglib missing from phase 2 Changes: %+v", plan.Changes)
	}
	after := fix.installed(t)
	if got := after["pkga"]; got.Version != "1.0.0" {
		t.Fatalf("pkga after phase 2 = %+v, want still 1.0.0", got)
	}
	if got := after["pkglib"]; got.Version != "1.0.0" {
		t.Fatalf("pkglib after phase 2 = %+v, want exact installed 1.0.0 restored, not upgraded", got)
	}
	if err := store.VerifyStoredPackage(paths, after["pkglib"]); err != nil {
		t.Fatalf("pkglib still fails verification after repair install: %v", err)
	}
}

// Control for the seeding condition: when the installed artifact Dir
// does NOT verify, the root is not seed-eligible and the index path
// repairs it (pkga appears in Changes as a reinstall of the same
// version), instead of being silently seeded.
func TestEnvInstallUnverifiedRootUsesIndexRepairPath(t *testing.T) {
	fix := newSeedClosureFixture(t)

	if _, err := fix.install(t, "fixture#pkga#1.0.0"); err != nil {
		t.Fatalf("install pkga#1.0.0: %v", err)
	}
	installedA := fix.installed(t)["pkga"]
	if installedA.Dir == "" {
		t.Fatalf("pkga installed record has no Dir: %+v", installedA)
	}
	// Corrupt the stored payload so verification of the Dir fails.
	payloadDir := filepath.Join(fix.paths.Store, installedA.Dir, "payload")
	var payloadFile string
	err := filepath.WalkDir(payloadDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr == nil && !entry.IsDir() && payloadFile == "" {
			payloadFile = path
		}
		return walkErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if payloadFile == "" {
		t.Fatalf("no payload file under %s", payloadDir)
	}
	if err := os.WriteFile(payloadFile, []byte("corrupted"), 0o755); err != nil {
		t.Fatal(err)
	}

	plan, err := fix.install(t, "fixture#pkgb#latest")
	if err != nil {
		t.Fatalf("install pkgb#latest with corrupted pkga: %v", err)
	}
	found := false
	for _, change := range plan.Changes {
		if change.Package.Name == "pkga" {
			found = true
			if change.Package.Version != "1.0.0" {
				t.Fatalf("pkga repair change = %+v, want same-version reinstall of 1.0.0", change)
			}
		}
	}
	if !found {
		t.Fatalf("unverified pkga was seeded instead of repaired via index; changes = %+v", plan.Changes)
	}
	if err := store.VerifyStoredPackage(fix.paths, fix.installed(t)["pkga"]); err != nil {
		t.Fatalf("pkga still fails verification after repair install: %v", err)
	}
}
