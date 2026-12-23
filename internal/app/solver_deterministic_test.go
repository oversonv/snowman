package app

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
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
