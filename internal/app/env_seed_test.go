package app

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	gversion "github.com/oversonv/snowman/internal/version"
)

// verifiedCacheKey replicates store.verifiedPackageKey's wire format so
// a test can pre-seed the invocation-wide verification cache the way
// EnsureProfileClosureStaged / EnsureProfileClosureForMutation would after hashing
// a valid artifact. If the store key format changes, the seeded-hit
// cases below fail loudly instead of silently verifying on disk.
func verifiedCacheKey(p domain.InstalledPackage) string {
	return strings.Join([]string{p.Dir, p.Name, p.Version, p.Hash, p.ManifestHash, p.ChecksumsHash}, "\x00")
}

func seedTestPlan() *PackagePlan {
	return newPackagePlanWithOptions(ExecutionOptions{DryRun: true})
}

func seedTestPkg(name, version, dir string, deps ...string) domain.InstalledPackage {
	return domain.InstalledPackage{Name: name, Version: version, Dir: dir, Source: "main", Dependencies: deps}
}

// A bumped stored spec (spec version != installed version) must NOT
// seed: the root keeps the index-resolution path, which surfaces the
// intended Update instead of silently keeping the installed copy.
func TestSeedInstalledRootClosureRejectsSpecMismatch(t *testing.T) {
	plan := seedTestPlan()
	db := domain.Database{Packages: map[string]domain.InstalledPackage{
		"pkga": seedTestPkg("pkga", "1.0.0", "pkga-1.0.0"),
	}}
	verified := map[string]error{verifiedCacheKey(db.Packages["pkga"]): nil}

	if seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, plan, db, "pkga", "2.0.0", verified) {
		t.Fatal("seeded root whose stored spec (2.0.0) differs from installed (1.0.0)")
	}
	if len(plan.Resolved) != 0 {
		t.Fatalf("plan mutated on rejected seed: %v", plan.Resolved)
	}
}

func TestSeedInstalledRootClosureRejectsMissingInstalled(t *testing.T) {
	plan := seedTestPlan()
	if seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, plan, domain.Database{}, "pkga", "1.0.0", map[string]error{}) {
		t.Fatal("seeded root with no installed package")
	}
}

// An explicit pin at a different version, or a replace mark, blocks
// seeding even when the spec matches the installed version.
func TestSeedInstalledRootClosureRejectsPinAndReplace(t *testing.T) {
	pkg := seedTestPkg("pkga", "1.0.0", "pkga-1.0.0")
	db := domain.Database{Packages: map[string]domain.InstalledPackage{"pkga": pkg}}
	verified := map[string]error{verifiedCacheKey(pkg): nil}

	pinned := seedTestPlan()
	pinned.ExplicitPins["pkga"] = explicitPin{Repo: "main", Name: "pkga", Version: "2.0.0"}
	if seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, pinned, db, "pkga", "1.0.0", verified) {
		t.Fatal("seeded root despite conflicting explicit pin")
	}

	replaced := seedTestPlan()
	replaced.Replace["pkga"] = true
	if seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, replaced, db, "pkga", "1.0.0", verified) {
		t.Fatal("seeded root marked for replacement")
	}
}

// An unverified artifact Dir (no cache success; nothing on disk) must
// not seed, so the index path can repair it.
func TestSeedInstalledRootClosureRejectsUnverified(t *testing.T) {
	plan := seedTestPlan()
	db := domain.Database{Packages: map[string]domain.InstalledPackage{
		"pkga": seedTestPkg("pkga", "1.0.0", "pkga-1.0.0"),
	}}
	if seedInstalledRootClosure(platform.AppPaths{Store: t.TempDir()}, domain.Settings{}, plan, db, "pkga", "1.0.0", map[string]error{}) {
		t.Fatal("seeded root with unverified artifact Dir")
	}
	if len(plan.Resolved) != 0 {
		t.Fatalf("plan mutated on rejected seed: %v", plan.Resolved)
	}
}

// Happy path: verified root plus verified transitive dependency are
// seeded with their installed Dirs, no index involved.
func TestSeedInstalledRootClosureSeedsTransitiveClosure(t *testing.T) {
	root := seedTestPkg("pkga", "1.0.0", "pkga-1.0.0", "pkglib>=1.0.0")
	dep := seedTestPkg("pkglib", "1.2.0", "pkglib-1.2.0")
	db := domain.Database{Packages: map[string]domain.InstalledPackage{
		"pkga":   root,
		"pkglib": dep,
	}}
	verified := map[string]error{
		verifiedCacheKey(root): nil,
		verifiedCacheKey(dep):  nil,
	}
	plan := seedTestPlan()
	if !seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, plan, db, "pkga", "1.0.0", verified) {
		t.Fatal("did not seed verified root with verified dependency")
	}
	if got := plan.Resolved["pkga"]; got.Dir != "pkga-1.0.0" || got.Version != "1.0.0" {
		t.Fatalf("seeded pkga = %+v, want installed 1.0.0/pkga-1.0.0", got)
	}
	if got := plan.Resolved["pkglib"]; got.Dir != "pkglib-1.2.0" || got.Version != "1.2.0" {
		t.Fatalf("seeded pkglib = %+v, want installed 1.2.0/pkglib-1.2.0", got)
	}
	if _, ok := plan.Resolved[gversion.NormalizePackageName("pkga")]; !ok {
		t.Fatalf("resolved keys = %v, want normalized pkga present", plan.Resolved)
	}
}

// A legacy stored "latest" spec matches the installed concrete
// version: the root seeds from installed state instead of being
// silently upgraded to the index's newest version by an unrelated
// install.
func TestSeedInstalledRootClosureAcceptsLatestSpec(t *testing.T) {
	plan := seedTestPlan()
	root := seedTestPkg("pkga", "1.0.0", "pkga-1.0.0")
	db := domain.Database{Packages: map[string]domain.InstalledPackage{"pkga": root}}
	verified := map[string]error{verifiedCacheKey(root): nil}

	if !seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, plan, db, "pkga", "latest", verified) {
		t.Fatal("did not seed root with legacy stored latest spec")
	}
	if got := plan.Resolved["pkga"]; got.Version != "1.0.0" || got.Dir != "pkga-1.0.0" {
		t.Fatalf("seeded pkga = %+v, want installed 1.0.0/pkga-1.0.0", got)
	}
}

// A broken transitive dependency whose index repair is impossible
// (no channels configured) must fail the seed atomically: nothing is
// merged, so the caller keeps the index-resolution path and its
// original errors.
func TestSeedInstalledRootClosureRepairFailureRollsBack(t *testing.T) {
	root := seedTestPkg("pkga", "1.0.0", "pkga-1.0.0", "pkglib>=1.0.0")
	dep := seedTestPkg("pkglib", "1.2.0", "pkglib-1.2.0")
	db := domain.Database{Packages: map[string]domain.InstalledPackage{
		"pkga":   root,
		"pkglib": dep,
	}}
	// Root verifies (cache hit); the dependency does not (nothing on
	// disk under the temp store), so seeding attempts index repair
	// with no channels configured and must roll back completely.
	verified := map[string]error{verifiedCacheKey(root): nil}
	plan := seedTestPlan()

	if seedInstalledRootClosure(platform.AppPaths{Store: t.TempDir()}, domain.Settings{}, plan, db, "pkga", "1.0.0", verified) {
		t.Fatal("seeded root whose broken dependency could not be repaired")
	}
	if len(plan.Resolved) != 0 {
		t.Fatalf("plan.Resolved mutated on failed repair seed: %v", plan.Resolved)
	}
	if len(plan.PendingDownloads) != 0 || len(plan.Replace) != 0 {
		t.Fatalf("plan mutated on failed repair seed: pending=%v replace=%v", plan.PendingDownloads, plan.Replace)
	}
}

// A missing transitive dependency makes the whole seed ineligible and
// merges nothing (the caller falls through to index resolution).
func TestSeedInstalledRootClosureRejectsMissingDependencyAtomically(t *testing.T) {
	root := seedTestPkg("pkga", "1.0.0", "pkga-1.0.0", "pkglib>=1.0.0")
	db := domain.Database{Packages: map[string]domain.InstalledPackage{"pkga": root}}
	verified := map[string]error{verifiedCacheKey(root): nil}
	plan := seedTestPlan()
	if seedInstalledRootClosure(platform.AppPaths{}, domain.Settings{}, plan, db, "pkga", "1.0.0", verified) {
		t.Fatal("seeded root whose dependency is not installed")
	}
	if len(plan.Resolved) != 0 {
		t.Fatalf("partial seed merged into plan: %v", plan.Resolved)
	}
}
