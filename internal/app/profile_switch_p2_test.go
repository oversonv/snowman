package app

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/repository/apt"
	"github.com/oversonv/snowman/internal/store"
)

// PROFILE-P2 fixture: a "work" profile with one pre-snapshot
// generation (from InstallProfile), foo already verified in the
// store, and in-memory indexes for two channels (main consulted,
// other probed only).
type p2Fixture struct {
	paths       platform.AppPaths
	settings    domain.Settings
	db          domain.Database
	foo         domain.InstalledPackage
	gen1        string
	channels    []domain.Channel
	identities  map[string]string
	profilePath string
}

func p2Setup(t *testing.T) *p2Fixture {
	t.Helper()
	paths := rawPathTestPaths(t)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize config: %v", err)
	}
	if err := InstallProfile(paths, "work"); err != nil {
		t.Fatalf("InstallProfile: %v", err)
	}
	settings, err := config.LoadNamedSettings(paths, "work")
	if err != nil {
		t.Fatalf("LoadNamedSettings: %v", err)
	}
	gen1, err := profilefiles.ReadCurrent(paths.Profiles, "work.toml")
	if err != nil || gen1 == "" {
		t.Fatalf("ReadCurrent gen1 = %q, %v", gen1, err)
	}
	writeVerifiedStorePackage(t, paths, "foo")
	foo := domain.InstalledPackage{
		Name: "foo", Version: "1.0.0", Hash: rawPathTestHash,
		ManifestHash: strings.Repeat("b", 64), ChecksumsHash: strings.Repeat("c", 64),
		Dir:          store.PackageDirectory(rawPathTestHash, "foo", "1.0.0"),
		Source:       "main",
		Files:        []string{"payload/bin/foo"},
		Entrypoints:  []string{"payload/bin/foo"},
		Dependencies: []string{},
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("LoadDatabase: %v", err)
	}
	db.Artifacts[foo.Dir] = foo

	mainSum := sha256.Sum256([]byte("p2-fixture-index-main"))
	otherSum := sha256.Sum256([]byte("p2-fixture-index-other"))
	fx := &p2Fixture{
		paths:    paths,
		settings: settings,
		db:       db,
		foo:      foo,
		gen1:     gen1,
		channels: []domain.Channel{
			{Name: "main", URL: "https://example.invalid/apt", Distribution: "stable", Component: "main", Architecture: "aarch64"},
			{Name: "other", URL: "https://example.invalid/other", Distribution: "stable", Component: "main", Architecture: "aarch64"},
		},
		identities: map[string]string{
			"main":  hex.EncodeToString(mainSum[:]),
			"other": hex.EncodeToString(otherSum[:]),
		},
	}
	fx.profilePath = settings.ProfilePath
	return fx
}

func (fx *p2Fixture) plan(dryRun bool, foo domain.InstalledPackage) *PackagePlan {
	plan := newPackagePlanWithOptions(ExecutionOptions{DryRun: dryRun})
	plan.Resolved["foo"] = foo
	mainIdx := domain.RepositoryIndex{
		Packages:      map[string]map[string]domain.RepositoryVersion{"foo": {"1.0.0": {Package: "foo", Version: "1.0.0"}}},
		IndexIdentity: fx.identities["main"],
	}
	otherIdx := domain.RepositoryIndex{
		Packages:      map[string]map[string]domain.RepositoryVersion{"bar": {"2.0.0": {Package: "bar", Version: "2.0.0"}}},
		IndexIdentity: fx.identities["other"],
	}
	plan.Indexes[apt.RepositoryIndexCacheKey(fx.channels[0])] = mainIdx
	plan.Indexes[apt.RepositoryIndexCacheKey(fx.channels[1])] = otherIdx
	return plan
}

func (fx *p2Fixture) settingsWith(enabled []string) domain.Settings {
	s := config.CloneSettings(fx.settings)
	s.Channels = fx.channels
	s.Enabled = enabled
	return s
}

func (fx *p2Fixture) generationCount(t *testing.T) int {
	t.Helper()
	dir, err := profilefiles.Directory(fx.paths.Profiles, "work.toml")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestProfileSwitchSnapshotAndActivation(t *testing.T) {
	fx := p2Setup(t)
	oldSettings := fx.settingsWith(nil)
	newSettings := fx.settingsWith([]string{"foo#1.0.0"})
	plan := fx.plan(false, fx.foo)
	if err := commitPackagePlan(fx.paths, fx.db, plan, oldSettings, newSettings, oldSettings, newSettings, false); err != nil {
		t.Fatalf("commitPackagePlan: %v", err)
	}
	current, err := profilefiles.ReadCurrent(fx.paths.Profiles, "work.toml")
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if current == "" || current == fx.gen1 {
		t.Fatalf("selector did not move: gen1=%q current=%q", fx.gen1, current)
	}
	manifestPath, err := profilefiles.ManifestPath(fx.paths.Profiles, "work.toml", current)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := profilefiles.ReadManifest(manifestPath, "work.toml", current)
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	want := []domain.ChannelSnapshot{
		{Name: "main", URL: "https://example.invalid/apt", Format: "apt", IndexIdentity: fx.identities["main"]},
	}
	if len(generation.Channels) != len(want) {
		t.Fatalf("snapshot = %+v, want %+v (probed-only channel must be excluded)", generation.Channels, want)
	}
	for i := range want {
		if generation.Channels[i] != want[i] {
			t.Fatalf("snapshot[%d] = %+v, want %+v", i, generation.Channels[i], want[i])
		}
	}
	// Farm link points through .farm/current at the new generation's
	// launcher (ENV-ROOTS): string is profile-invariant, resolution
	// lands on the new-gen launcher via work's env root.
	linkTarget, err := os.Readlink(filepath.Join(fx.paths.Bin, "foo"))
	if err != nil {
		t.Fatalf("readlink foo: %v", err)
	}
	wantThrough := profilefiles.FarmLinkTarget(fx.paths.Profiles, "foo")
	if linkTarget != wantThrough {
		t.Fatalf("bin/foo -> %q, want farm through-current %q", linkTarget, wantThrough)
	}
	wantLauncher, err := profilefiles.LauncherPath(fx.paths.Profiles, "work.toml", current, "foo")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(fx.paths.Bin, "foo"))
	if err != nil {
		t.Fatalf("resolve bin/foo: %v", err)
	}
	if resolved != wantLauncher {
		t.Fatalf("bin/foo resolves to %q, want new-gen launcher %q", resolved, wantLauncher)
	}
}

func TestProfileSwitchPreSwitchFailureLeavesEverythingUntouched(t *testing.T) {
	fx := p2Setup(t)
	profileBefore, err := os.ReadFile(fx.profilePath)
	if err != nil {
		t.Fatal(err)
	}
	badFoo := fx.foo
	badFoo.Dependencies = []string{"bar (>= 1.0)"} // unsatisfiable: validation fails pre-journal
	oldSettings := fx.settingsWith(nil)
	newSettings := fx.settingsWith([]string{"foo#1.0.0"})
	plan := fx.plan(false, badFoo)
	if err := commitPackagePlan(fx.paths, fx.db, plan, oldSettings, newSettings, oldSettings, newSettings, false); err == nil {
		t.Fatal("commitPackagePlan with unsatisfiable dep: expected error, got nil")
	}
	if current, err := profilefiles.ReadCurrent(fx.paths.Profiles, "work.toml"); err != nil || current != fx.gen1 {
		t.Fatalf("selector moved on pre-switch failure: %q, %v (want %q)", current, err, fx.gen1)
	}
	profileAfter, err := os.ReadFile(fx.profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(profileBefore) != string(profileAfter) {
		t.Fatalf("profile file changed on pre-switch failure:\nbefore %q\nafter  %q", profileBefore, profileAfter)
	}
	if n := fx.generationCount(t); n != 1 {
		t.Fatalf("generation count = %d after pre-switch failure, want 1", n)
	}
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "foo")); !os.IsNotExist(err) {
		t.Fatalf("bin/foo exists after pre-switch failure (err=%v)", err)
	}
}

func TestProfileSwitchDryRunWritesNothing(t *testing.T) {
	fx := p2Setup(t)
	profileBefore, err := os.ReadFile(fx.profilePath)
	if err != nil {
		t.Fatal(err)
	}
	oldSettings := fx.settingsWith(nil)
	newSettings := fx.settingsWith([]string{"foo#1.0.0"})
	plan := fx.plan(true, fx.foo)
	if err := commitPackagePlan(fx.paths, fx.db, plan, oldSettings, newSettings, oldSettings, newSettings, false); err != nil {
		t.Fatalf("dry-run commitPackagePlan: %v", err)
	}
	if current, err := profilefiles.ReadCurrent(fx.paths.Profiles, "work.toml"); err != nil || current != fx.gen1 {
		t.Fatalf("dry-run moved selector: %q, %v", current, err)
	}
	if n := fx.generationCount(t); n != 1 {
		t.Fatalf("dry-run created generations: count=%d, want 1", n)
	}
	profileAfter, err := os.ReadFile(fx.profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(profileBefore) != string(profileAfter) {
		t.Fatalf("dry-run changed profile file:\nbefore %q\nafter  %q", profileBefore, profileAfter)
	}
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "foo")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created bin/foo (err=%v)", err)
	}
}

// Rollback to the pre-snapshot gen1 (written by InstallProfile
// without any Channels field) must work through the normal path.
func TestProfileSwitchRollbackToPreSnapshotGeneration(t *testing.T) {
	fx := p2Setup(t)
	oldSettings := fx.settingsWith(nil)
	newSettings := fx.settingsWith([]string{"foo#1.0.0"})
	if err := commitPackagePlan(fx.paths, fx.db, fx.plan(false, fx.foo), oldSettings, newSettings, oldSettings, newSettings, false); err != nil {
		t.Fatalf("commitPackagePlan: %v", err)
	}
	// Persist the committed DB (commitPackagePlan already saved it
	// via the journal; reload to be explicit for rollback).
	if err := RollbackProfileWithPlan(fx.paths, "work", fx.gen1, nil); err != nil {
		t.Fatalf("RollbackProfileWithPlan to pre-snapshot gen: %v", err)
	}
	current, err := profilefiles.ReadCurrent(fx.paths.Profiles, "work.toml")
	if err != nil || current != fx.gen1 {
		t.Fatalf("selector after rollback = %q, %v; want %q", current, err, fx.gen1)
	}
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "foo")); !os.IsNotExist(err) {
		t.Fatalf("bin/foo survived rollback (err=%v)", err)
	}
}

// Crash-window heal: selector already moved to the new generation
// but bin links were never re-applied (stale target). The next
// op's repair path (settings GenerationID from the pointer +
// ReconcileCommandLinks, as Bootstrap runs) re-derives links
// matching the selected generation.
func TestProfileSwitchHealReDerivesLinksFromSelectedGeneration(t *testing.T) {
	fx := p2Setup(t)
	oldSettings := fx.settingsWith(nil)
	newSettings := fx.settingsWith([]string{"foo#1.0.0"})
	// Phase 2: direct commitPackagePlan callers must declare explicit
	// named deltas to write the profile file (previously the internal
	// Enabled diff was persisted wholesale by commit itself).
	plan := fx.plan(false, fx.foo)
	plan.DeclarationDeltas = append(plan.DeclarationDeltas, profileDeclarationDelta{Name: "foo", Version: "1.0.0"})
	if err := commitPackagePlan(fx.paths, fx.db, plan, oldSettings, newSettings, oldSettings, newSettings, false); err != nil {
		t.Fatalf("commitPackagePlan: %v", err)
	}
	current, err := profilefiles.ReadCurrent(fx.paths.Profiles, "work.toml")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate links-not-applied: stale link straight at the store
	// payload instead of the selected generation's launcher.
	if err := os.Remove(filepath.Join(fx.paths.Bin, "foo")); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(fx.paths.Store, fx.foo.Dir, "payload", "bin", "foo")
	if err := platform.AtomicSymlink(stale, filepath.Join(fx.paths.Bin, "foo")); err != nil {
		t.Fatal(err)
	}
	settings, err := config.LoadNamedSettings(fx.paths, "work")
	if err != nil {
		t.Fatal(err)
	}
	if settings.GenerationID != current {
		t.Fatalf("loaded GenerationID = %q, want selected %q", settings.GenerationID, current)
	}
	db, err := store.LoadDatabase(fx.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReconcileCommandLinks(fx.paths, db, settings); err != nil {
		t.Fatalf("ReconcileCommandLinks heal: %v", err)
	}
	linkTarget, err := os.Readlink(filepath.Join(fx.paths.Bin, "foo"))
	if err != nil {
		t.Fatal(err)
	}
	wantThrough := profilefiles.FarmLinkTarget(fx.paths.Profiles, "foo")
	if linkTarget != wantThrough {
		t.Fatalf("healed bin/foo -> %q, want farm through-current %q", linkTarget, wantThrough)
	}
	wantLauncher, err := profilefiles.LauncherPath(fx.paths.Profiles, "work.toml", current, "foo")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(fx.paths.Bin, "foo"))
	if err != nil {
		t.Fatalf("resolve healed bin/foo: %v", err)
	}
	if resolved != wantLauncher {
		t.Fatalf("healed bin/foo resolves to %q, want selected generation launcher %q", resolved, wantLauncher)
	}
}
