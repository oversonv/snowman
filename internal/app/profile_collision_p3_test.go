package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
)

// PROFILE-P3 fixtures: foo and bar are distinct source packages whose
// entrypoints claim the same destination bin/tool, plus a
// non-colliding baz for the shared-directory / unrelated-remove cases.

func collisionPkg(name, version string, entrypoints, files []string) domain.InstalledPackage {
	hashFill := byte('a')
	switch name {
	case "bar":
		hashFill = 'd'
	case "baz":
		hashFill = 'e'
	}
	hash := strings.Repeat(string(hashFill), 64)
	return domain.InstalledPackage{
		Name: name, Version: version, Hash: hash,
		ManifestHash: strings.Repeat("b", 64), ChecksumsHash: strings.Repeat("c", 64),
		Dir:          store.PackageDirectory(hash, name, version),
		Source:       "main",
		Files:        files,
		Entrypoints:  entrypoints,
		Dependencies: []string{},
	}
}

func collisionPlan(dryRun bool, pkgs ...domain.InstalledPackage) *PackagePlan {
	plan := newPackagePlanWithOptions(ExecutionOptions{DryRun: dryRun})
	for _, pkg := range pkgs {
		plan.Resolved[pkg.Name] = pkg
	}
	return plan
}

func assertBinaryConflict(t *testing.T, err error, wantPath string, wantPkgs ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected binary_conflict for %s, got nil", wantPath)
	}
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "binary_conflict" {
		t.Fatalf("error = %v, want code binary_conflict", err)
	}
	for _, want := range append([]string{wantPath}, wantPkgs...) {
		if !strings.Contains(appErr.Detail, want) {
			t.Fatalf("detail %q does not contain %q (full: %v)", appErr.Detail, want, err)
		}
	}
}

func collisionSelector(t *testing.T, fx *p2Fixture) string {
	t.Helper()
	current, err := profilefiles.ReadCurrent(fx.paths.Profiles, "work.toml")
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	return current
}

// Install foo (bin/tool), then install bar (also bin/tool): the second
// commit must refuse before any generation switch or write.
func TestProfileCollisionSecondInstallRefusedAtomically(t *testing.T) {
	fx := p2Setup(t)
	foo := collisionPkg("foo", "1.0.0", []string{"payload/bin/tool"}, []string{"payload/bin/tool"})
	bar := collisionPkg("bar", "1.0.0", []string{"payload/bin/tool"}, []string{"payload/bin/tool"})
	db := store.CloneDatabase(fx.db)
	db.Artifacts[foo.Dir] = foo
	db.Artifacts[bar.Dir] = bar

	empty := fx.settingsWith(nil)
	oneFoo := fx.settingsWith([]string{"foo#1.0.0"})
	if err := commitPackagePlan(fx.paths, db, collisionPlan(false, foo), empty, oneFoo, empty, oneFoo, false); err != nil {
		t.Fatalf("install foo: %v", err)
	}
	selectorBefore := collisionSelector(t, fx)
	profileBefore, err := os.ReadFile(fx.profilePath)
	if err != nil {
		t.Fatal(err)
	}
	genCountBefore := fx.generationCount(t)
	// commitPackagePlan saved the DB itself; reload so the second
	// commit starts from the persisted post-foo state. (Capture the
	// on-disk bytes after the reload, which may itself persist.)
	db, err = store.LoadDatabase(fx.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	db.Artifacts[bar.Dir] = bar
	dbBefore, err := os.ReadFile(fx.paths.Database)
	if err != nil {
		t.Fatal(err)
	}

	both := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0"})
	err = commitPackagePlan(fx.paths, db, collisionPlan(false, foo, bar), oneFoo, both, oneFoo, both, false)
	assertBinaryConflict(t, err, "bin/tool", "foo#1.0.0", "bar#1.0.0")

	if got := collisionSelector(t, fx); got != selectorBefore {
		t.Fatalf("selector moved on collision refusal: %q -> %q", selectorBefore, got)
	}
	if n := fx.generationCount(t); n != genCountBefore {
		t.Fatalf("generation count = %d after refusal, want %d", n, genCountBefore)
	}
	profileAfter, err := os.ReadFile(fx.profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(profileBefore) != string(profileAfter) {
		t.Fatal("profile file changed on collision refusal")
	}
	dbAfter, err := os.ReadFile(fx.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(dbBefore) != string(dbAfter) {
		t.Fatal("database changed on collision refusal")
	}
	// bin/tool still belongs solely to foo's generation launcher: farm
	// string is through-current (ENV-ROOTS), resolution lands on it.
	linkTarget, err := os.Readlink(filepath.Join(fx.paths.Bin, "tool"))
	if err != nil {
		t.Fatalf("bin/tool missing after refusal: %v", err)
	}
	if wantThrough := profilefiles.FarmLinkTarget(fx.paths.Profiles, "tool"); linkTarget != wantThrough {
		t.Fatalf("bin/tool -> %q after refusal, want farm through-current %q", linkTarget, wantThrough)
	}
	wantLauncher, err := profilefiles.LauncherPath(fx.paths.Profiles, "work.toml", selectorBefore, "tool")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(fx.paths.Bin, "tool"))
	if err != nil {
		t.Fatalf("resolve bin/tool: %v", err)
	}
	if resolved != wantLauncher {
		t.Fatalf("bin/tool resolves to %q after refusal, want %q", resolved, wantLauncher)
	}
}

// Dry-run reports the collision without writing anything.
func TestProfileCollisionDryRunReportsWithoutWrites(t *testing.T) {
	fx := p2Setup(t)
	foo := collisionPkg("foo", "1.0.0", []string{"payload/bin/tool"}, []string{"payload/bin/tool"})
	bar := collisionPkg("bar", "1.0.0", []string{"payload/bin/tool"}, []string{"payload/bin/tool"})
	db := store.CloneDatabase(fx.db)
	db.Artifacts[foo.Dir] = foo
	db.Artifacts[bar.Dir] = bar

	empty := fx.settingsWith(nil)
	both := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0"})
	err := commitPackagePlan(fx.paths, db, collisionPlan(true, foo, bar), empty, both, empty, both, false)
	assertBinaryConflict(t, err, "bin/tool", "foo#1.0.0", "bar#1.0.0")

	if got := collisionSelector(t, fx); got != fx.gen1 {
		t.Fatalf("dry-run moved selector to %q, want %q", got, fx.gen1)
	}
	if n := fx.generationCount(t); n != 1 {
		t.Fatalf("dry-run created generations: count=%d, want 1", n)
	}
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "tool")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created bin/tool (err=%v)", err)
	}
}

// No false positives: shared payload DIRECTORY paths (and even the
// same relative payload file path, which is namespaced per package
// in the store and never a shared destination) do not collide; only
// bin/ link destinations do. A package listing its own entrypoint
// twice is also not a collision.
func TestProfileCollisionSharedDirectoriesAndDuplicateEntrypointAllowed(t *testing.T) {
	fx := p2Setup(t)
	sharedFiles := []string{
		"payload/bin/tool",
		"payload/share/doc",
		"payload/share/doc/data.txt",
		"payload/lib/foo.so",
	}
	foo := collisionPkg("foo", "1.0.0", []string{"payload/bin/tool", "payload/bin/tool"}, sharedFiles)
	barFiles := append([]string{}, sharedFiles...)
	barFiles[0] = "payload/bin/bar"
	bar := collisionPkg("bar", "1.0.0", []string{"payload/bin/bar"}, barFiles)
	db := store.CloneDatabase(fx.db)
	db.Artifacts[foo.Dir] = foo
	db.Artifacts[bar.Dir] = bar

	empty := fx.settingsWith(nil)
	both := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0"})
	if err := commitPackagePlan(fx.paths, db, collisionPlan(false, foo, bar), empty, both, empty, both, false); err != nil {
		t.Fatalf("non-colliding multi-package commit: %v", err)
	}
	for _, bin := range []string{"tool", "bar"} {
		if _, err := os.Lstat(filepath.Join(fx.paths.Bin, bin)); err != nil {
			t.Fatalf("bin/%s missing after successful commit: %v", bin, err)
		}
	}
}

// legacyCollidingState persists a pre-P3 world (bypassing commit
// validation): foo and bar both installed, both enabled, both
// claiming bin/tool, plus non-colliding baz.
func legacyCollidingState(t *testing.T, fx *p2Fixture) (foo, bar, baz domain.InstalledPackage, db domain.Database) {
	t.Helper()
	foo = collisionPkg("foo", "1.0.0", []string{"payload/bin/tool"}, []string{"payload/bin/tool"})
	bar = collisionPkg("bar", "1.0.0", []string{"payload/bin/tool"}, []string{"payload/bin/tool"})
	baz = collisionPkg("baz", "1.0.0", []string{"payload/bin/baz"}, []string{"payload/bin/baz"})
	db = store.CloneDatabase(fx.db)
	db.Artifacts[foo.Dir] = foo
	db.Artifacts[bar.Dir] = bar
	db.Artifacts[baz.Dir] = baz
	store.SetProfileClosure(&db, "work.toml", map[string]domain.InstalledPackage{
		"foo": foo, "bar": bar, "baz": baz,
	})
	if err := store.SaveDatabase(fx.paths.Database, db); err != nil {
		t.Fatalf("persist legacy colliding DB: %v", err)
	}
	return foo, bar, baz, db
}

// Remove-repair: removing one collider shrinks the collision set, so
// the commit proceeds even though the pre-commit closure collides.
func TestProfileCollisionRemoveRepairAllowed(t *testing.T) {
	fx := p2Setup(t)
	foo, bar, _, db := legacyCollidingState(t, fx)
	_ = bar

	before := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0", "baz#1.0.0"})
	after := fx.settingsWith([]string{"foo#1.0.0", "baz#1.0.0"})
	plan := collisionPlan(false, foo, collisionPkg("baz", "1.0.0", []string{"payload/bin/baz"}, []string{"payload/bin/baz"}))
	plan.RemoveArtifacts = []domain.InstalledPackage{bar}
	if err := commitPackagePlan(fx.paths, db, plan, before, after, before, after, false); err != nil {
		t.Fatalf("remove-repair commit (collision shrinks to empty): %v", err)
	}
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "tool")); err != nil {
		t.Fatalf("bin/tool missing after repair: %v", err)
	}
}

// legacyCollidersState persists a legacy closure of exactly the
// given packages (all typically claiming one bin path), bypassing
// commit validation as legacyCollidingState does.
func legacyCollidersState(t *testing.T, fx *p2Fixture, pkgs ...domain.InstalledPackage) domain.Database {
	t.Helper()
	db := store.CloneDatabase(fx.db)
	closure := map[string]domain.InstalledPackage{}
	for _, pkg := range pkgs {
		db.Artifacts[pkg.Dir] = pkg
		closure[pkg.Name] = pkg
	}
	store.SetProfileClosure(&db, "work.toml", closure)
	if err := store.SaveDatabase(fx.paths.Database, db); err != nil {
		t.Fatalf("persist legacy colliding DB: %v", err)
	}
	return db
}

func toolCollider(name string) domain.InstalledPackage {
	return collisionPkg(name, "1.0.0", []string{"payload/bin/tool"}, []string{"payload/bin/tool"})
}

// PROFILE-P3 police must-fix (3-way repair): removing ONE collider
// from a 3-way bin/tool collision (A,B,C → A,B) is repair progress
// and must succeed as an intermediate step, even though the
// resulting closure still collides.
func TestProfileCollisionThreeWayRemoveOneAllowed(t *testing.T) {
	fx := p2Setup(t)
	foo, bar, baz := toolCollider("foo"), toolCollider("bar"), toolCollider("baz")
	db := legacyCollidersState(t, fx, foo, bar, baz)

	before := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0", "baz#1.0.0"})
	after := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0"})
	plan := collisionPlan(false, foo, bar)
	plan.RemoveArtifacts = []domain.InstalledPackage{baz}
	if err := commitPackagePlan(fx.paths, db, plan, before, after, before, after, false); err != nil {
		t.Fatalf("3-way remove-one repair commit: %v", err)
	}
	if got := collisionSelector(t, fx); got == fx.gen1 {
		t.Fatal("3-way repair commit did not seal a new generation")
	}
	// First claimant (Enabled order after NormalizeSettings) owns the link.
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "tool")); err != nil {
		t.Fatalf("bin/tool missing after 3-way repair: %v", err)
	}
}

// Guard: removing an unrelated package while a 3-way collision
// persists unchanged makes no repair progress: refused, and the
// detail says the collision is pre-existing.
func TestProfileCollisionThreeWayUnrelatedRemoveRefused(t *testing.T) {
	fx := p2Setup(t)
	foo, bar, baz := toolCollider("foo"), toolCollider("bar"), toolCollider("baz")
	qux := collisionPkg("qux", "1.0.0", []string{"payload/bin/qux"}, []string{"payload/bin/qux"})
	db := legacyCollidersState(t, fx, foo, bar, baz, qux)

	before := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0", "baz#1.0.0", "qux#1.0.0"})
	after := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0", "baz#1.0.0"})
	plan := collisionPlan(false, foo, bar, baz)
	plan.RemoveArtifacts = []domain.InstalledPackage{qux}
	err := commitPackagePlan(fx.paths, db, plan, before, after, before, after, false)
	assertBinaryConflict(t, err, "bin/tool", "foo#1.0.0", "bar#1.0.0", "baz#1.0.0")
	if appErr, ok := apperrors.As(err); !ok || !strings.Contains(appErr.Detail, "pre-existing collision") {
		t.Fatalf("detail %v does not say the unchanged collision is pre-existing", err)
	}
	if got := collisionSelector(t, fx); got != fx.gen1 {
		t.Fatalf("selector moved on unrelated-remove refusal: %q, want %q", got, fx.gen1)
	}
}

// Guard: ADDING an owner to an already-colliding path is never
// repair progress, even though the path itself pre-exists.
func TestProfileCollisionAddingOwnerToCollidingPathRefused(t *testing.T) {
	fx := p2Setup(t)
	foo, bar, baz := toolCollider("foo"), toolCollider("bar"), toolCollider("baz")
	db := legacyCollidersState(t, fx, foo, bar)

	before := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0"})
	after := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0", "baz#1.0.0"})
	err := commitPackagePlan(fx.paths, db, collisionPlan(false, foo, bar, baz), before, after, before, after, false)
	assertBinaryConflict(t, err, "bin/tool", "foo#1.0.0", "bar#1.0.0", "baz#1.0.0")
	if got := collisionSelector(t, fx); got != fx.gen1 {
		t.Fatalf("selector moved on add-owner refusal: %q, want %q", got, fx.gen1)
	}
}

// Removing an unrelated package while the pre-existing collision
// persists unchanged does not shrink the set: refused.
func TestProfileCollisionUnrelatedRemoveRefusedWhileCollisionStays(t *testing.T) {
	fx := p2Setup(t)
	foo, bar, baz, db := legacyCollidingState(t, fx)

	before := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0", "baz#1.0.0"})
	after := fx.settingsWith([]string{"foo#1.0.0", "bar#1.0.0"})
	plan := collisionPlan(false, foo, bar)
	plan.RemoveArtifacts = []domain.InstalledPackage{baz}
	err := commitPackagePlan(fx.paths, db, plan, before, after, before, after, false)
	assertBinaryConflict(t, err, "bin/tool", "foo#1.0.0", "bar#1.0.0")
	if got := collisionSelector(t, fx); got != fx.gen1 {
		t.Fatalf("selector moved on unrelated-remove refusal: %q, want %q", got, fx.gen1)
	}
}
