package app

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

// Phase 7 (B8) deterministic-solver tests. Fixtures use the fake
// loader seam; single-channel indexes make selection purely a
// function of constraints, so any order dependence would come from
// the resolver itself.

func solverEntry(pkg, version, deps string) domain.RepositoryVersion {
	return domain.RepositoryVersion{
		Package:      pkg,
		Version:      version,
		SHA256:       strings.Repeat("a", 64),
		Size:         10,
		Architecture: "aarch64",
		Dependencies: deps,
	}
}

func solverSettings() domain.Settings {
	return domain.Settings{
		ProfileName: "default",
		Channels:    []domain.Channel{{Name: "main", URL: "https://example.invalid/main"}},
	}
}

func solverPlan() *PackagePlan {
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	plan.ParallelDownload = true
	return plan
}

func closureDirs(plan *PackagePlan) map[string]string {
	dirs := map[string]string{}
	for key, pkg := range plan.Resolved {
		dirs[key] = pkg.Dir + "@" + pkg.Version
	}
	return dirs
}

// Diamond: A→C (>=1.0.0), B→C (<3.0.0). Compatible constraints must
// resolve C once at 2.0.0 (highest satisfying BOTH) regardless of
// which root is visited first — the intersected-constraint rule.
func TestSolverDiamondDeterministicBothOrders(t *testing.T) {
	index := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{
		"a": {"1.0.0": solverEntry("a", "1.0.0", "c (>=1.0.0)")},
		"b": {"1.0.0": solverEntry("b", "1.0.0", "c (<3.0.0)")},
		"c": {
			"1.0.0": solverEntry("c", "1.0.0", ""),
			"2.0.0": solverEntry("c", "2.0.0", ""),
			"3.0.0": solverEntry("c", "3.0.0", ""),
		},
	}}
	swapRepositoryLoader(t, fakeRepositoryLoader{indexes: map[string]domain.RepositoryIndex{"main": index}})

	var firstDirs map[string]string
	for run, order := range [][2]string{{"a", "b"}, {"b", "a"}} {
		plan := solverPlan()
		for _, root := range order {
			if err := ResolvePackage(platform.AppPaths{}, solverSettings(), domain.Database{}, plan, "main", root, "1.0.0", false); err != nil {
				t.Fatalf("run %d resolve %s: %v", run, root, err)
			}
		}
		c := plan.Resolved["c"]
		if c.Version != "2.0.0" {
			t.Fatalf("run %d (order %v): c = %q, want 2.0.0 satisfying both >=1.0.0 and <3.0.0", run, order, c.Version)
		}
		if len(plan.Resolved) != 3 {
			t.Fatalf("run %d: resolved = %v, want exactly a,b,c with c once", run, plan.Resolved)
		}
		if len(plan.PendingDownloads) != 3 {
			t.Fatalf("run %d: pending downloads = %v, want a,b,c queued (downloads deferred, none started)", run, plan.PendingDownloads)
		}
		dirs := closureDirs(plan)
		if firstDirs != nil && dirs["c"] != firstDirs["c"] {
			t.Fatalf("order-dependent c selection: %q vs %q", dirs["c"], firstDirs["c"])
		}
		firstDirs = dirs
	}
}

// Version-dependent diamond (police must-fix): C1 deps=[d1], C2
// deps=[d2] (disjoint). Order X visits A first (selects C2, pulls
// d2), then B→C<2.0.0 evicts to C1 — d2 must be pruned with the
// evicted subtree. Order Y visits B first (C1 directly). Closures
// must be identical: {a,b,c=1.0.0,d1}, no d2 anywhere. Pre-fix,
// order X leaked d2 into Resolved/PendingDownloads.
func TestSolverDiamondVersionDependentDepsPrunedOnEviction(t *testing.T) {
	index := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{
		"a": {"1.0.0": solverEntry("a", "1.0.0", "c (>=1.0.0)")},
		"b": {"1.0.0": solverEntry("b", "1.0.0", "c (<2.0.0)")},
		"c": {
			"1.0.0": solverEntry("c", "1.0.0", "d1"),
			"2.0.0": solverEntry("c", "2.0.0", "d2"),
		},
		"d1": {"1.0.0": solverEntry("d1", "1.0.0", "")},
		"d2": {"1.0.0": solverEntry("d2", "1.0.0", "")},
	}}
	swapRepositoryLoader(t, fakeRepositoryLoader{indexes: map[string]domain.RepositoryIndex{"main": index}})

	var want map[string]string
	for run, order := range [][2]string{{"a", "b"}, {"b", "a"}} {
		plan := solverPlan()
		for _, root := range order {
			if err := ResolvePackage(platform.AppPaths{}, solverSettings(), domain.Database{}, plan, "main", root, "1.0.0", false); err != nil {
				t.Fatalf("run %d resolve %s: %v", run, root, err)
			}
		}
		got := closureDirs(plan)
		if got["c"] == "" || !strings.HasSuffix(got["c"], "@1.0.0") {
			t.Fatalf("run %d (order %v): c = %q, want version 1.0.0", run, order, got["c"])
		}
		if _, leaked := plan.Resolved["d2"]; leaked {
			t.Fatalf("run %d (order %v): stale d2 from evicted C2 leaked into Resolved: %v", run, order, got)
		}
		if _, leaked := plan.PendingDownloads["d2"]; leaked {
			t.Fatalf("run %d (order %v): stale d2 from evicted C2 leaked into PendingDownloads: %v", run, order, plan.PendingDownloads)
		}
		if _, ok := plan.Resolved["d1"]; !ok {
			t.Fatalf("run %d (order %v): d1 (dep of selected C1) missing: %v", run, order, got)
		}
		if len(got) != 4 {
			t.Fatalf("run %d (order %v): closure = %v, want exactly a,b,c,d1", run, order, got)
		}
		if want == nil {
			want = got
			continue
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("order-dependent closure[%s]: %q vs %q (visit-order leak)", k, got[k], v)
			}
		}
	}
}

// assertClosureConsistent: every resolved package's dependency
// groups are satisfied (by name) within the Resolved set — no
// dangling edges, i.e. no silently incomplete closure.
func assertClosureConsistent(t *testing.T, plan *PackagePlan) {
	t.Helper()
	for key, pkg := range plan.Resolved {
		for _, dep := range pkg.Dependencies {
			alts, err := store.ParseDependencyGroup(dep)
			if err != nil {
				t.Fatalf("resolved %s has unparseable dep %q: %v", key, dep, err)
			}
			satisfied := false
			for _, alt := range alts {
				if _, ok := plan.Resolved[gversion.NormalizePackageName(alt[0])]; ok {
					satisfied = true
					break
				}
			}
			if !satisfied {
				t.Errorf("closure inconsistent: %s (%s) depends on %q but no alternative is in Resolved %v", key, pkg.Version, dep, closureDirs(plan))
			}
		}
	}
}

// Enclosing alternatives rollback after an eviction+prune (police
// re-audit must-fix). Fixture: r → [s, p]; s pulls C2 (deps d2).
// p depends on "x | y". Alternative x → [b, missingx]; b evicts
// C2→C1 (pruning d2), then missingx fails, so the group rolls the
// x attempt back and resolves y → c. Rollback must restore C2 AND
// its pruned dep d2; on 4474e1a prune deletes were not journaled,
// so C2 came back without d2 — a silently broken closure.
func TestSolverAlternativesRollbackAfterEvictionPrune(t *testing.T) {
	index := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{
		"r": {"1.0.0": solverEntry("r", "1.0.0", "s, p")},
		"s": {"1.0.0": solverEntry("s", "1.0.0", "c (>=1.0.0)")},
		"p": {"1.0.0": solverEntry("p", "1.0.0", "x | y")},
		"x": {"1.0.0": solverEntry("x", "1.0.0", "b, missingx")},
		"b": {"1.0.0": solverEntry("b", "1.0.0", "c (<2.0.0)")},
		"y": {"1.0.0": solverEntry("y", "1.0.0", "c")},
		"c": {
			"1.0.0": solverEntry("c", "1.0.0", "d1"),
			"2.0.0": solverEntry("c", "2.0.0", "d2"),
		},
		"d1": {"1.0.0": solverEntry("d1", "1.0.0", "")},
		"d2": {"1.0.0": solverEntry("d2", "1.0.0", "")},
	}}
	swapRepositoryLoader(t, fakeRepositoryLoader{indexes: map[string]domain.RepositoryIndex{"main": index}})

	plan := solverPlan()
	if err := ResolvePackage(platform.AppPaths{}, solverSettings(), domain.Database{}, plan, "main", "r", "1.0.0", false); err != nil {
		t.Fatalf("resolve r: %v", err)
	}
	got := closureDirs(plan)
	want := map[string]bool{
		"r": true, "s": true, "p": true, "y": true, "d2": true,
	}
	for key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("closure missing %q: %v", key, got)
		}
	}
	if !strings.HasSuffix(got["c"], "@2.0.0") {
		t.Errorf("c = %q, want restored 2.0.0 (pre-x selection) after rollback", got["c"])
	}
	for _, stale := range []string{"x", "b", "d1"} {
		if _, ok := got[stale]; ok {
			t.Errorf("stale %q from rolled-back alternative x in closure: %v", stale, got)
		}
		if _, ok := plan.PendingDownloads[stale]; ok {
			t.Errorf("stale %q from rolled-back alternative x in PendingDownloads", stale)
		}
	}
	if _, ok := plan.Resolved["d2"]; !ok {
		t.Errorf("d2 (dep of restored C2) lost by rollback — prune deletions were not journaled: %v", got)
	}
	if _, ok := plan.PendingDownloads["d2"]; !ok {
		t.Errorf("d2 pending download lost by rollback: %v", plan.PendingDownloads)
	}
	assertClosureConsistent(t, plan)
}

// Two independent unsatisfiable deps must surface in ONE error
// listing both (sorted), with no pending downloads left queued.
func TestSolverMultiConflictReportsAllNoDownloads(t *testing.T) {
	index := domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{
		"root": {"1.0.0": solverEntry("root", "1.0.0", "missing1, missing2")},
	}}
	swapRepositoryLoader(t, fakeRepositoryLoader{indexes: map[string]domain.RepositoryIndex{"main": index}})

	plan := solverPlan()
	err := ResolvePackage(platform.AppPaths{}, solverSettings(), domain.Database{}, plan, "main", "root", "1.0.0", false)
	if err == nil {
		t.Fatal("expected unsatisfiable-dependency error")
	}
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "dependency_not_found" {
		t.Fatalf("error = %T: %v, want dependency_not_found (existing code, no new codes)", err, err)
	}
	msg := err.Error()
	i1, i2 := strings.Index(msg, "missing1"), strings.Index(msg, "missing2")
	if i1 < 0 || i2 < 0 {
		t.Fatalf("error %q does not list BOTH conflicts", msg)
	}
	if i1 > i2 {
		t.Fatalf("error %q lists conflicts unsorted", msg)
	}
	if !strings.Contains(msg, "root requires missing1") || !strings.Contains(msg, "root requires missing2") {
		t.Fatalf("error %q does not name the requirer for each conflict", msg)
	}
	if len(plan.PendingDownloads) != 0 {
		t.Fatalf("failed resolve left pending downloads queued: %v", plan.PendingDownloads)
	}
	if len(plan.Artifacts) != 0 {
		t.Fatalf("failed resolve produced artifacts (downloads started): %v", plan.Artifacts)
	}
}

// Permutation invariance: permuting declared dependency order in
// the fixture, root visitation order, and repeating resolution
// (fresh Go map iteration each run) yields an identical closure.
func TestSolverPermutationInvariance(t *testing.T) {
	build := func(topDeps string) domain.RepositoryIndex {
		return domain.RepositoryIndex{Packages: map[string]map[string]domain.RepositoryVersion{
			"top": {"1.0.0": solverEntry("top", "1.0.0", topDeps)},
			"a":   {"1.0.0": solverEntry("a", "1.0.0", "c")},
			"b":   {"1.0.0": solverEntry("b", "1.0.0", "c")},
			"c": {
				"1.0.0": solverEntry("c", "1.0.0", ""),
				"2.0.0": solverEntry("c", "2.0.0", ""),
			},
		}}
	}

	var want map[string]string
	for _, topDeps := range []string{"a, b", "b, a"} {
		swapRepositoryLoader(t, fakeRepositoryLoader{indexes: map[string]domain.RepositoryIndex{"main": build(topDeps)}})
		for run := 0; run < 5; run++ {
			plan := solverPlan()
			if err := ResolvePackage(platform.AppPaths{}, solverSettings(), domain.Database{}, plan, "main", "top", "1.0.0", false); err != nil {
				t.Fatalf("deps %q run %d: %v", topDeps, run, err)
			}
			got := closureDirs(plan)
			if got["c"] != plan.Resolved["c"].Dir+"@2.0.0" {
				t.Fatalf("deps %q run %d: c closure = %v, want version 2.0.0", topDeps, run, got)
			}
			if want == nil {
				want = got
				continue
			}
			if len(got) != len(want) {
				t.Fatalf("deps %q run %d: closure %v differs from %v", topDeps, run, got, want)
			}
			for k, v := range want {
				if got[k] != v {
					t.Fatalf("deps %q run %d: closure[%s] = %q, want %q (permutation-dependent selection)", topDeps, run, k, got[k], v)
				}
			}
		}
	}
}
