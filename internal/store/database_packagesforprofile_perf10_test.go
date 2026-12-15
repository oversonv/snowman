package store

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// PERF-10: PackagesForProfile dedupes normalisation internally; its
// observable result must be unchanged for canonical names, for
// non-canonical closure keys/artifact names that normalise equally,
// and it must still skip missing artifacts and name mismatches.
func TestPackagesForProfileNormalizationEquivalence(t *testing.T) {
	db := domain.Database{
		Artifacts: map[string]domain.InstalledPackage{
			"id-canonical": {Name: "foo-bar", Version: "1.0", Dir: "id-canonical"},
			"id-noncanon":  {Name: "Baz_Qux", Version: "2.0", Dir: "id-noncanon"},
			"id-mismatch":  {Name: "other", Version: "3.0", Dir: "id-mismatch"},
		},
		ProfileClosures: map[string]map[string]string{
			"p.toml": {
				"foo-bar":   "id-canonical",
				"baz.qux":   "id-noncanon", // normalises to baz-qux == Normalize("Baz_Qux")
				"mismatch":  "id-mismatch",
				"gone":      "id-missing",
				"Foo--Bar2": "id-canonical", // normalises to foo-bar2 != foo-bar: skipped, as before
			},
		},
	}
	got := PackagesForProfile(db, "p.toml")
	if len(got) != 2 {
		t.Fatalf("PackagesForProfile = %v keys, want 2 (canonical, noncanon)", keysOf(got))
	}
	if pkg, ok := got["foo-bar"]; !ok || pkg.Version != "1.0" {
		t.Errorf("foo-bar = %+v ok=%v, want version 1.0 present", pkg, ok)
	}
	if pkg, ok := got["baz-qux"]; !ok || pkg.Version != "2.0" {
		t.Errorf("baz-qux = %+v ok=%v, want version 2.0 present", pkg, ok)
	}
	if _, ok := got["mismatch"]; ok {
		t.Errorf("mismatched artifact name must be skipped, got %v", keysOf(got))
	}
	if empty := PackagesForProfile(db, ""); len(empty) != 0 {
		t.Errorf("empty profile must yield empty map, got %v", keysOf(empty))
	}
	if missing := PackagesForProfile(db, "absent.toml"); len(missing) != 0 {
		t.Errorf("absent profile must yield empty map, got %v", keysOf(missing))
	}
}

func keysOf(m map[string]domain.InstalledPackage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
