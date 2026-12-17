package app

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	gversion "github.com/oversonv/snowman/internal/version"
)

// Lane F2 (spec 02 §A/§B.1) resolver tests, using the fake repository
// loader seam (repository_loader_test.go). Dry-run resolution parses
// dependencies from index metadata, which is exactly the metadata the
// parallel-download path consumes; the sequential path resolves the
// same dependency strings from the downloaded manifest, so both modes
// are exercised here and the parallel path is additionally covered by
// real installs in internal/cli.

func f2HelloPythonIndex() domain.RepositoryIndex {
	entry := func(pkg, version, deps string) domain.RepositoryVersion {
		return domain.RepositoryVersion{
			Package:      pkg,
			Version:      version,
			SHA256:       strings.Repeat("a", 64),
			Size:         10,
			Architecture: "aarch64",
			Dependencies: deps,
			Debian:       true,
		}
	}
	return domain.RepositoryIndex{
		Packages: map[string]map[string]domain.RepositoryVersion{
			"hello": {
				"1.0.0": entry("hello", "1.0.0", "python (< 3.14.10)"),
			},
			"python": {
				"3.11.0": entry("python", "3.11.0", ""),
				"3.13.0": entry("python", "3.13.0", ""),
				"3.15.0": entry("python", "3.15.0", ""),
			},
		},
		Provides: map[string][]string{},
	}
}

func f2Settings() domain.Settings {
	return domain.Settings{
		ProfileName: "default",
		Channels:    []domain.Channel{{Name: "main", URL: "https://example.invalid/main"}},
	}
}

func f2SwapLoader(t *testing.T) {
	t.Helper()
	swapRepositoryLoader(t, fakeRepositoryLoader{
		indexes: map[string]domain.RepositoryIndex{"main": f2HelloPythonIndex()},
	})
}

func f2PinPlan(parallel bool, pins map[string]string) *PackagePlan {
	plan := newPackagePlanWithOptions(ExecutionOptions{DryRun: true})
	plan.ParallelDownload = parallel
	for name, version := range pins {
		key := gversion.NormalizePackageName(name)
		plan.ExplicitPins[key] = explicitPin{Repo: "main", Name: name, Version: version}
		plan.ExplicitRoots[key] = true
	}
	return plan
}

// Explicit pin satisfying hello's python constraint wins over the
// newest satisfying index version, in both download modes.
func TestF2PinPrecedenceDryRun(t *testing.T) {
	f2SwapLoader(t)
	for _, parallel := range []bool{false, true} {
		plan := f2PinPlan(parallel, map[string]string{"python": "3.11.0"})
		settings := f2Settings()
		if err := ResolvePackage(platform.AppPaths{}, settings, domain.Database{}, plan, "main", "hello", "1.0.0", false); err != nil {
			t.Fatalf("parallel=%v resolve hello: %v", parallel, err)
		}
		python, ok := plan.Resolved["python"]
		if !ok || python.Version != "3.11.0" {
			t.Fatalf("parallel=%v resolved python = %+v (present=%v), want pinned 3.11.0, not newest satisfying 3.13.0", parallel, python, ok)
		}
		if len(plan.Resolved) != 2 {
			t.Fatalf("parallel=%v resolved = %v, want exactly hello+python (no extra python download)", parallel, plan.Resolved)
		}
	}
}

// Control: without an explicit pin, the newest satisfying version wins.
func TestF2PinControlNewestSatisfying(t *testing.T) {
	f2SwapLoader(t)
	plan := f2PinPlan(true, nil)
	if err := ResolvePackage(platform.AppPaths{}, f2Settings(), domain.Database{}, plan, "main", "hello", "1.0.0", false); err != nil {
		t.Fatalf("resolve hello: %v", err)
	}
	python, ok := plan.Resolved["python"]
	if !ok || python.Version != "3.13.0" {
		t.Fatalf("resolved python = %+v (present=%v), want newest satisfying <3.14.10 = 3.13.0", python, ok)
	}
}

// Explicit pin violating the constraint is a dependency_conflict naming
// the requiring package, the constraint, and the pinned version —
// regardless of whether the pin resolves before or after hello.
func TestF2PinConflict(t *testing.T) {
	f2SwapLoader(t)
	settings := f2Settings()

	assertConflict := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected dependency_conflict, got nil")
		}
		appErr, ok := apperrors.As(err)
		if !ok || appErr.Code != "dependency_conflict" {
			t.Fatalf("error = %T: %v, want dependency_conflict", err, err)
		}
		for _, want := range []string{"hello", "python", "3.15.0", "3.14.10"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("conflict %q does not name %q", err.Error(), want)
			}
		}
	}

	t.Run("hello first", func(t *testing.T) {
		plan := f2PinPlan(true, map[string]string{"python": "3.15.0"})
		assertConflict(t, ResolvePackage(platform.AppPaths{}, settings, domain.Database{}, plan, "main", "hello", "1.0.0", false))
	})

	t.Run("pinned root first", func(t *testing.T) {
		plan := f2PinPlan(true, map[string]string{"python": "3.15.0"})
		if err := ResolvePackage(platform.AppPaths{}, settings, domain.Database{}, plan, "main", "python", "3.15.0", false); err != nil {
			t.Fatalf("resolve pinned python root: %v", err)
		}
		assertConflict(t, ResolvePackage(platform.AppPaths{}, settings, domain.Database{}, plan, "main", "hello", "1.0.0", false))
	})
}

// --no-deps resolves the named package alone; its manifest dependencies
// stay recorded as metadata but nothing is pulled in.
func TestF2NoDepsDryRun(t *testing.T) {
	f2SwapLoader(t)
	plan := newPackagePlanWithOptions(ExecutionOptions{DryRun: true, NoDeps: true})
	plan.ParallelDownload = true
	if err := ResolvePackage(platform.AppPaths{}, f2Settings(), domain.Database{}, plan, "main", "hello", "1.0.0", false); err != nil {
		t.Fatalf("resolve hello --no-deps: %v", err)
	}
	hello, ok := plan.Resolved["hello"]
	if !ok {
		t.Fatalf("resolved = %v, want hello present", plan.Resolved)
	}
	if _, pulled := plan.Resolved["python"]; pulled {
		t.Fatalf("--no-deps pulled in python: %v", plan.Resolved)
	}
	if len(hello.Dependencies) != 1 || !strings.Contains(hello.Dependencies[0], "python") {
		t.Fatalf("hello dependencies = %v, want recorded python constraint as metadata", hello.Dependencies)
	}
}

// --force bypasses the downgrade guard only; without it the same
// request stays downgrade_requires_set_update.
func TestF2ForceDowngradeGuard(t *testing.T) {
	f2SwapLoader(t)
	settings := f2Settings()
	db := domain.Database{
		Packages: map[string]domain.InstalledPackage{
			"python": {Name: "python", Version: "3.15.0", Dir: "python-3.15.0", Source: "main"},
		},
	}

	plan := newPackagePlanWithOptions(ExecutionOptions{DryRun: true})
	err := ResolvePackage(platform.AppPaths{}, settings, db, plan, "main", "python", "3.11.0", false)
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "downgrade_requires_set_update" {
		t.Fatalf("without --force error = %v, want downgrade_requires_set_update", err)
	}

	forced := newPackagePlanWithOptions(ExecutionOptions{DryRun: true, Force: true})
	if err := ResolvePackage(platform.AppPaths{}, settings, db, forced, "main", "python", "3.11.0", false); err != nil {
		t.Fatalf("with --force: %v", err)
	}
	if got := forced.Resolved["python"]; got.Version != "3.11.0" {
		t.Fatalf("forced resolved python = %+v, want downgraded 3.11.0", got)
	}
}
