package app

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
)

// PERF-09: a failed dependency alternative must roll back every map write
// its attempt made (including a nested dependency that resolved fine before
// a later sibling failed), exactly as the old clone-and-discard did.
func TestResolveAlternativeFailureRollsBackAttempt(t *testing.T) {
	entry := func(name, deps string) domain.RepositoryVersion {
		return domain.RepositoryVersion{
			Package:      name,
			Version:      "1.0.0",
			SHA256:       strings.Repeat("c", 64),
			Size:         7,
			Architecture: "aarch64",
			Dependencies: deps,
		}
	}
	index := domain.RepositoryIndex{
		Packages: map[string]map[string]domain.RepositoryVersion{
			"top":  {"1.0.0": entry("top", "bad | good")},
			"bad":  {"1.0.0": entry("bad", "leaf, missingdep")},
			"leaf": {"1.0.0": entry("leaf", "")},
			"good": {"1.0.0": entry("good", "")},
			// "missingdep" deliberately absent: resolving it fails.
		},
		Provides: map[string][]string{},
	}
	swapRepositoryLoader(t, fakeRepositoryLoader{indexes: map[string]domain.RepositoryIndex{"main": index}})

	plan := newPackagePlanWithOptions(ExecutionOptions{DryRun: true})
	settings := domain.Settings{
		ProfileName: "default",
		Channels:    []domain.Channel{{Name: "main", URL: "https://example.invalid/main"}},
	}
	if err := ResolvePackage(platform.AppPaths{}, settings, domain.Database{}, plan, "main", "top", "latest", false); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if _, ok := plan.Resolved["leaf"]; ok {
		t.Fatalf("leaf from failed 'bad' attempt leaked into Resolved: %+v", plan.Resolved)
	}
	if _, ok := plan.Resolved["bad"]; ok {
		t.Fatalf("bad from failed attempt leaked into Resolved: %+v", plan.Resolved)
	}
	if _, ok := plan.DownloadSizes["bad"]; ok {
		t.Fatalf("DownloadSizes[bad] from failed attempt not rolled back: %+v", plan.DownloadSizes)
	}
	if _, ok := plan.DownloadSizes["leaf"]; ok {
		t.Fatalf("DownloadSizes[leaf] from failed attempt not rolled back: %+v", plan.DownloadSizes)
	}
	if len(plan.Resolving) != 0 {
		t.Fatalf("Resolving not empty after resolve: %+v", plan.Resolving)
	}
	for _, want := range []string{"top", "good"} {
		if _, ok := plan.Resolved[want]; !ok {
			t.Fatalf("Resolved missing %q: %+v", want, plan.Resolved)
		}
	}
	if len(plan.Resolved) != 2 {
		t.Fatalf("Resolved = %+v, want exactly top+good", plan.Resolved)
	}
}

// PERF-09: rollback must restore overwritten pre-existing values, not just
// delete added keys (re-resolving an unsatisfied key overwrites Resolved).
func TestPlanUndoJournalRestoresOverwrites(t *testing.T) {
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	plan.Resolved["x"] = domain.InstalledPackage{Name: "x", Version: "1.0.0"}
	plan.DownloadSizes["x"] = 11

	plan.undoMark()
	plan.putResolved("x", domain.InstalledPackage{Name: "x", Version: "2.0.0"})
	plan.putResolved("y", domain.InstalledPackage{Name: "y", Version: "1.0.0"})
	plan.putDownloadSize("x", 99)
	plan.putDownloadSize("y", 5)
	plan.putReplace("x")
	plan.putResolving("y")
	plan.undoRollback()

	if got := plan.Resolved["x"].Version; got != "1.0.0" {
		t.Fatalf("Resolved[x] = %q after rollback, want restored 1.0.0", got)
	}
	if _, ok := plan.Resolved["y"]; ok {
		t.Fatalf("Resolved[y] survived rollback")
	}
	if got := plan.DownloadSizes["x"]; got != 11 {
		t.Fatalf("DownloadSizes[x] = %d after rollback, want restored 11", got)
	}
	if _, ok := plan.DownloadSizes["y"]; ok {
		t.Fatalf("DownloadSizes[y] survived rollback")
	}
	if len(plan.Replace) != 0 || len(plan.Resolving) != 0 {
		t.Fatalf("Replace/Resolving not rolled back: %v %v", plan.Replace, plan.Resolving)
	}

	// Successful outermost attempt retains writes and empties the journal.
	plan.undoMark()
	plan.putResolved("z", domain.InstalledPackage{Name: "z", Version: "1.0.0"})
	plan.undoSuccess()
	if _, ok := plan.Resolved["z"]; !ok {
		t.Fatalf("Resolved[z] lost after successful attempt")
	}
	if plan.undo == nil || len(plan.undo.marks) != 0 || len(plan.undo.resolved) != 0 {
		t.Fatalf("journal not emptied after outermost success: %+v", plan.undo)
	}
}

// PERF-09: artifact index groups by normalized name and rebuilds when the
// db.Artifacts map identity changes.
func TestArtifactCandidatesIndex(t *testing.T) {
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	db := domain.Database{Artifacts: map[string]domain.InstalledPackage{
		"d1": {Name: "Foo", Version: "1.0.0", Dir: "d1"},
		"d2": {Name: "foo", Version: "2.0.0", Dir: "d2"},
		"d3": {Name: "bar", Version: "1.0.0", Dir: "d3"},
	}}
	if got := plan.artifactCandidates(db, "foo"); len(got) != 2 {
		t.Fatalf("candidates(foo) = %v, want 2 entries", got)
	}
	if got := plan.artifactCandidates(db, "baz"); got != nil {
		t.Fatalf("candidates(baz) = %v, want nil", got)
	}
	db.Artifacts = map[string]domain.InstalledPackage{
		"d9": {Name: "foo", Version: "3.0.0", Dir: "d9"},
	}
	if got := plan.artifactCandidates(db, "foo"); len(got) != 1 || got[0].Dir != "d9" {
		t.Fatalf("candidates(foo) after db swap = %v, want rebuilt [d9]", got)
	}
}
