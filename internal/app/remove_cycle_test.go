package app

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

// cycleFixturePkg builds an in-memory package record. Tests pass the same
// records as both `available` and `planned`, which is the update path's shape
// (update.go closureFromEnabledWithPlanned with plan.Resolved): planned
// packages skip store verification in the helper, so no on-disk artifacts are
// needed to exercise the traversal.
func cycleFixturePkg(name string, deps ...string) domain.InstalledPackage {
	return domain.InstalledPackage{
		Name: name, Version: "1.0.0", Dir: "fixture-" + name + "-1.0.0",
		Source: "fixture", Dependencies: deps,
	}
}

func closureForCycleTest(t *testing.T, enabled []string, pkgs ...domain.InstalledPackage) (map[string]domain.InstalledPackage, error) {
	t.Helper()
	available := map[string]domain.InstalledPackage{}
	for _, pkg := range pkgs {
		available[pkg.Name] = pkg
	}
	settings := domain.Settings{ProfileName: "default.toml", Enabled: enabled}
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	// planned == available mirrors update; traversal logic is identical on
	// the remove path (planned == nil only changes verification sourcing).
	return closureFromEnabledWithPlanned(paths, settings, available, available, nil)
}

func TestClosureFromEnabledRejectsDependencyCycles(t *testing.T) {
	cases := []struct {
		name    string
		enabled []string
		pkgs    []domain.InstalledPackage
	}{
		{
			name:    "two node cycle A-B",
			enabled: []string{"a#1.0.0"},
			pkgs: []domain.InstalledPackage{
				cycleFixturePkg("a", "b"),
				cycleFixturePkg("b", "a"),
			},
		},
		{
			name:    "self dependency",
			enabled: []string{"a#1.0.0"},
			pkgs: []domain.InstalledPackage{
				cycleFixturePkg("a", "a"),
			},
		},
		{
			name:    "three node cycle A-B-C-A",
			enabled: []string{"a#1.0.0"},
			pkgs: []domain.InstalledPackage{
				cycleFixturePkg("a", "b"),
				cycleFixturePkg("b", "c"),
				cycleFixturePkg("c", "a"),
			},
		},
		{
			name:    "cycle reached from second root",
			enabled: []string{"root#1.0.0", "a#1.0.0"},
			pkgs: []domain.InstalledPackage{
				cycleFixturePkg("root"),
				cycleFixturePkg("a", "b"),
				cycleFixturePkg("b", "a"),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			closure, err := closureForCycleTest(t, tc.enabled, tc.pkgs...)
			if err == nil {
				t.Fatalf("closure accepted dependency cycle: %v, want dependency_cycle", closure)
			}
			appErr, ok := apperrors.As(err)
			if !ok || appErr.Code != "dependency_cycle" {
				t.Fatalf("error = %T: %v, want dependency_cycle", err, err)
			}
		})
	}
}

// TestClosureFromEnabledDiamondIsNotACycle pins benign re-entry: a package
// reached again after its subtree finished (visiting cleared) must be accepted
// via the closure memo, not reported as a cycle.
func TestClosureFromEnabledDiamondIsNotACycle(t *testing.T) {
	closure, err := closureForCycleTest(t, []string{"a#1.0.0"},
		cycleFixturePkg("a", "b", "c"),
		cycleFixturePkg("b", "d"),
		cycleFixturePkg("c", "d"),
		cycleFixturePkg("d"),
	)
	if err != nil {
		t.Fatalf("diamond closure rejected: %v", err)
	}
	if len(closure) != 4 {
		t.Fatalf("diamond closure = %v, want 4 packages", closure)
	}
}

// TestClosureFromEnabledCycleThroughUnselectedAlternativeIsIgnored pins that
// only the SELECTED alternative counts: B would close a cycle back to A, but
// the dependency group selects C (B does not satisfy >= 2.0.0), so B is never
// traversed and its back-edge must not be reported.
func TestClosureFromEnabledCycleThroughUnselectedAlternativeIsIgnored(t *testing.T) {
	closure, err := closureForCycleTest(t, []string{"a#1.0.0"},
		cycleFixturePkg("a", "b>=2.0.0 | c"),
		cycleFixturePkg("b", "a"),
		cycleFixturePkg("c"),
	)
	if err != nil {
		t.Fatalf("closure with cycle only through unselected alternative rejected: %v", err)
	}
	if _, ok := closure["c"]; !ok {
		t.Fatalf("closure = %v, want selected alternative c present", closure)
	}
	if _, ok := closure["b"]; ok {
		t.Fatalf("closure = %v, want unselected alternative b absent", closure)
	}
}
