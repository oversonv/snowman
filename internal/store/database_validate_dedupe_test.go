package store

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/profilefiles"
)

func validValidatePkg() domain.InstalledPackage {
	hash := strings.Repeat("a", 64)
	return domain.InstalledPackage{
		Name: "demo", Version: "1.0.0", Hash: hash,
		ManifestHash: strings.Repeat("b", 64), ChecksumsHash: strings.Repeat("c", 64),
		Dir: PackageDirectory(hash, "demo", "1.0.0"), Source: "spkg",
		Dependencies: []string{"other>=1.0"}, Files: []string{"payload/bin/demo"},
		Entrypoints: []string{"payload/bin/demo"},
		Modes:       map[string]uint32{"payload/bin/demo": 0o755},
	}
}

// The same record in Packages and Artifacts (LoadDatabase copies the
// former into the latter) validates cleanly.
func TestValidateDatabaseAcceptsDuplicatedPackagesArtifactsRecord(t *testing.T) {
	pkg := validValidatePkg()
	db := EmptyDatabase()
	db.Packages["demo"] = pkg
	db.Artifacts[pkg.Dir] = pkg
	if err := validateDatabase(db, t.TempDir()); err != nil {
		t.Fatalf("duplicated valid record rejected: %v", err)
	}
}

// Dedupe must not skip the first pass: an invalid record duplicated
// across Packages+Artifacts is still rejected with the same error.
func TestValidateDatabaseRejectsInvalidDependencyInDuplicatedRecord(t *testing.T) {
	pkg := validValidatePkg()
	pkg.Dependencies = []string{">=1.0"}
	db := EmptyDatabase()
	db.Packages["demo"] = pkg
	db.Artifacts[pkg.Dir] = pkg
	err := validateDatabase(db, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "invalid dependency in package database") {
		t.Fatalf("invalid duplicated record error = %v, want invalid dependency", err)
	}
}

// Dedupe is keyed by the exact record, not Dir alone: a differing
// Artifacts record for the same Dir is fully validated.
func TestValidateDatabaseRejectsDifferingArtifactRecordSameDir(t *testing.T) {
	good := validValidatePkg()
	bad := good
	bad.Dependencies = []string{">=1.0"}
	bad.Files = []string{"payload/bin/other"}
	bad.Modes = map[string]uint32{"payload/bin/other": 0o755}
	db := EmptyDatabase()
	db.Packages["demo"] = good
	db.Artifacts[bad.Dir] = bad
	err := validateDatabase(db, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "invalid dependency in package database") {
		t.Fatalf("differing artifact record error = %v, want invalid dependency", err)
	}
}

// LEG-02: promoted legacy records live in Artifacts with Source=="legacy"
// and are exempt from the build-identity check (as under the old legacy
// sweep); the identical record with a non-legacy source must still fail.
func TestValidateDatabaseLegacySourceArtifactSkipsBuildIdentity(t *testing.T) {
	pkg := domain.InstalledPackage{
		Name: "demo", Version: "1.0.0", Hash: "not-a-sha256", Dir: "demo-dir",
		Source: "legacy", Dependencies: []string{}, Files: []string{}, Entrypoints: []string{},
	}
	db := EmptyDatabase()
	db.Artifacts[pkg.Dir] = pkg
	if err := validateDatabase(db, t.TempDir()); err != nil {
		t.Fatalf("legacy-source artifact rejected: %v", err)
	}
	pkg.Source = "spkg"
	db.Artifacts[pkg.Dir] = pkg
	err := validateDatabase(db, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "invalid package build identity") {
		t.Fatalf("artifact record error = %v, want invalid package build identity", err)
	}
}

// ValidateProfileGeneration validates against the generation's
// closure/frozen (not db's) without mutating db's maps.
func TestValidateProfileGenerationUsesGenerationWithoutMutatingDB(t *testing.T) {
	paths, db, _, pkg := closureLightSetup(t)
	// Stale db state that would fail validation if used directly.
	db.ProfileClosures["default.toml"] = map[string]string{"demo": "stale-dir"}
	db.ProfileFrozen["default.toml"] = map[string]string{"demo": "9.9.9"}

	generation, err := profilefiles.NewGeneration(
		[]string{"demo#1.0.0"},
		map[string]string{"demo": pkg.Dir},
		map[string]string{},
		"default.toml",
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateProfileGeneration(paths, generation, db); err != nil {
		t.Fatalf("generation validation: %v", err)
	}
	if got := db.ProfileClosures["default.toml"]["demo"]; got != "stale-dir" {
		t.Fatalf("db closure mutated by validation: %q", got)
	}
	if got := db.ProfileFrozen["default.toml"]["demo"]; got != "9.9.9" {
		t.Fatalf("db frozen mutated by validation: %q", got)
	}
	// Mutating the generation afterwards must not leak into db either.
	generation.Closure["demo"] = "evil-dir"
	if got := db.ProfileClosures["default.toml"]["demo"]; got != "stale-dir" {
		t.Fatalf("generation map aliases db closure: %q", got)
	}
}
