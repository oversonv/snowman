package store

// ARCH-06 characterization / B1-lite winner tests.
//
// Originally pinned the triplicated profile state at base 1070531
// (TOML Enabled R1, store.json ProfileClosures/ProfileFrozen R2,
// generation manifests R3). Updated for the orchestrator D1 decision
// (B1-lite, worklog §10): R1+R2 are authoritative for current state,
// R3 divergence no longer bricks, but a missing R2 closure against a
// non-empty manifest still bricks. Do not weaken a pin without
// recording the semantic change in the ARCH-06 worklog.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
)

// writeArch06Generation seals and stores a generation manifest for
// settings.ProfileName and returns its ID (the .generation pointer
// target a strict load would use).
func writeArch06Generation(t *testing.T, paths platform.AppPaths, enabled []string, closure, frozen map[string]string, profile string) string {
	t.Helper()
	generation, err := profilefiles.NewGeneration(enabled, closure, frozen, profile)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, profile, generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return generation.ID
}

func arch06Err(t *testing.T, err error, wantSubstring string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", wantSubstring)
	}
	if appErr, ok := apperrors.As(err); !ok || appErr.Code != "invalid_database" {
		t.Fatalf("expected invalid_database error, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), wantSubstring) {
		t.Fatalf("error = %q, want substring %q", err.Error(), wantSubstring)
	}
}

// Pin: when all three copies agree, strict load passes (baseline every
// redesign must preserve).
func TestArch06CharacterizationAllThreeCopiesAgree(t *testing.T) {
	paths, db, settings, pkg := closureLightSetup(t)
	settings.GenerationID = writeArch06Generation(t, paths, settings.Enabled,
		db.ProfileClosures[settings.ProfileName], db.ProfileFrozen[settings.ProfileName],
		settings.ProfileName)
	_ = pkg
	if err := EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("agreeing triplicate must pass strict closure: %v", err)
	}
}

// Pin: GenerationID=="" skips the R3 cross-check entirely (today's
// authority is load-path-dependent: LoadProfileSettings sets the ID,
// the lenient read-only loader may not). A divergent manifest on disk
// is ignored and only R2 is validated.
func TestArch06CharacterizationNoGenerationIDSkipsManifestCheck(t *testing.T) {
	paths, db, settings, _ := closureLightSetup(t)
	// Divergent manifest exists on disk but is never referenced.
	writeArch06Generation(t, paths, []string{"ghost#9.9.9"},
		map[string]string{}, map[string]string{}, settings.ProfileName)
	if settings.GenerationID != "" {
		t.Fatalf("setup: GenerationID = %q, want empty", settings.GenerationID)
	}
	if err := EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("GenerationID=\"\" must skip manifest cross-check: %v", err)
	}
}

// B1-lite winner pin (replaces the pre-B1 hard-error pin): TOML/R2
// drift vs the sealed generation no longer bricks — R1 Enabled + R2
// are authoritative for current state and load proceeds. The manifest
// file is never mutated by load (strict or Light), and the internal
// R2 checks (roots ⊆ closure etc.) still apply to R1+R2.
func TestArch06B1EnabledDriftVsGenerationR2Wins(t *testing.T) {
	paths, db, settings, pkg := closureLightSetup(t)
	id := writeArch06Generation(t, paths, []string{"ghost#9.9.9"},
		map[string]string{}, map[string]string{}, settings.ProfileName)
	settings.GenerationID = id
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("B1: divergent manifest must not brick strict load: %v", err)
	}
	if err := EnsureProfileClosureLight(paths, &db, settings); err != nil {
		t.Fatalf("B1: divergent manifest must not brick light load: %v", err)
	}
	after, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("load must not mutate the sealed manifest:\nbefore=%s\nafter=%s", before, after)
	}
	packages := PackagesForProfile(db, settings.ProfileName)
	if packages["demo"].Dir != pkg.Dir {
		t.Fatalf("R2 must win for current state, got %+v", packages)
	}
}

// B1-lite winner pin: R2 closure drift vs the sealed generation
// loads with R2 winning (the manifest's bogus closure is not
// consulted for current state).
func TestArch06B1ClosureDriftVsGenerationR2Wins(t *testing.T) {
	paths, db, settings, pkg := closureLightSetup(t)
	settings.GenerationID = writeArch06Generation(t, paths, settings.Enabled,
		map[string]string{"demo": "bogus-old-artifact"}, nil, settings.ProfileName)
	if err := EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("B1: closure divergence must not brick load: %v", err)
	}
	if got := db.ProfileClosures[settings.ProfileName]["demo"]; got != pkg.Dir {
		t.Fatalf("R2 closure must be unchanged by load, got %q want %q", got, pkg.Dir)
	}
}

// B1-lite winner pin: R2 frozen drift vs the sealed generation
// loads with R2 frozen state winning.
func TestArch06B1FrozenDriftVsGenerationR2Wins(t *testing.T) {
	paths, db, settings, _ := closureLightSetup(t)
	settings.GenerationID = writeArch06Generation(t, paths, settings.Enabled,
		db.ProfileClosures[settings.ProfileName], map[string]string{"demo": "9.9.9"}, settings.ProfileName)
	db.ProfileFrozen[settings.ProfileName] = map[string]string{"demo": "1.0.0"}
	if err := EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("B1: frozen divergence must not brick load: %v", err)
	}
	if !IsPackageFrozen(db, settings.ProfileName, "demo", "1.0.0") {
		t.Fatalf("R2 frozen state must win, got %v", db.ProfileFrozen[settings.ProfileName])
	}
}

// B1-lite boundary pin (consult trigger): tolerating divergence must
// not silently load an empty profile — when R2's closure entry is
// absent but the pointed-at manifest records a non-empty profile,
// load still bricks invalid_database. (Empty Enabled here rules out
// the pre-existing missing-closure check, isolating the new guard.)
func TestArch06B1MissingStoreClosureWithNonemptyManifestStillBricks(t *testing.T) {
	paths, db, settings, pkg := closureLightSetup(t)
	_ = pkg
	settings.GenerationID = writeArch06Generation(t, paths, []string{"demo#1.0.0"},
		map[string]string{"demo": pkg.Dir}, nil, settings.ProfileName)
	settings.Enabled = []string{}
	delete(db.ProfileClosures, settings.ProfileName)
	arch06Err(t, EnsureProfileClosure(paths, &db, settings),
		"profile package closure is missing")
	arch06Err(t, EnsureProfileClosureLight(paths, &db, settings),
		"profile package closure is missing")
}

// Pin (LEG-03 interaction): a sealed pre-1.0.1 generation carrying
// name==version Enabled loads alongside canonical name#version TOML
// (under B1-lite the manifest is not compared at all on this path;
// ValidateProfileGeneration still canonicalizes for rollback), and
// sealed bytes are never rewritten.
func TestArch06CharacterizationLegacyEqualsSealedGenerationStillMatches(t *testing.T) {
	paths, db, settings, _ := closureLightSetup(t)
	id := writeArch06Generation(t, paths, []string{"demo==1.0.0"},
		db.ProfileClosures[settings.ProfileName], nil, settings.ProfileName)
	settings.GenerationID = id
	if err := EnsureProfileClosure(paths, &db, settings); err != nil {
		t.Fatalf("legacy == sealed generation must match canonical TOML: %v", err)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, settings.ProfileName, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "demo==1.0.0") {
		t.Fatalf("sealed manifest must remain untouched, got: %s", raw)
	}
}

// Pin: ValidateProfileGeneration (rollback validation) treats the
// MANIFEST as authoritative — it overrides R2 for that profile in a
// throwaway view, so a valid sealed generation validates even when
// the current R2 entry is stale/wrong. Rollback then materializes
// R2+R1 from the manifest at commit (profiles.go RollbackProfileWithPlan).
func TestArch06CharacterizationValidateGenerationOverridesStoreClosure(t *testing.T) {
	paths, db, settings, _ := closureLightSetup(t)
	generation, err := profilefiles.NewGeneration(settings.Enabled,
		db.ProfileClosures[settings.ProfileName], nil, settings.ProfileName)
	if err != nil {
		t.Fatal(err)
	}
	db.ProfileClosures[settings.ProfileName] = map[string]string{} // stale R2
	db.ProfileFrozen[settings.ProfileName] = map[string]string{"demo": "0.0.1"}
	if err := ValidateProfileGeneration(paths, generation, db); err != nil {
		t.Fatalf("valid sealed generation must validate over stale R2: %v", err)
	}
	// And the caller's DB is not mutated by validation.
	if len(db.ProfileClosures[settings.ProfileName]) != 0 {
		t.Fatalf("validation must not mutate caller closure: %v", db.ProfileClosures[settings.ProfileName])
	}
}

// Pin: with no generation pointer and non-empty Enabled, a missing R2
// closure entry is the (only) hard error naming the rebuild remedy.
func TestArch06CharacterizationMissingClosureWithoutGenerationRejected(t *testing.T) {
	paths, db, settings, _ := closureLightSetup(t)
	delete(db.ProfileClosures, settings.ProfileName)
	arch06Err(t, EnsureProfileClosure(paths, &db, settings),
		"profile package closure is missing")
}

// Pin (INT-08 constraint on any future design): store.json carrying
// profile_closures/profile_frozen keys must decode under the CURRENT
// strict loader. Removing either field from domain.Database would
// turn this into invalid_database (unknown field) and brick existing
// DBs — the LEG-02 tombstone problem. A demotion design must keep
// the fields decode-compatible.
func TestArch06CharacterizationStoreClosuresKeysDecodeStrictly(t *testing.T) {
	db := EmptyDatabase()
	db.ProfileClosures["default.toml"] = map[string]string{}
	db.ProfileFrozen["default.toml"] = map[string]string{}
	raw, err := json.Marshal(db)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"profile_closures"`) || !strings.Contains(string(raw), `"profile_frozen"`) {
		t.Fatalf("fixture must carry both keys: %s", raw)
	}
	path, _ := writeStoreJSON(t, string(raw))
	loaded, err := LoadDatabaseWithOptions(path, true)
	if err != nil {
		t.Fatalf("DB with profile_closures/profile_frozen must load: %v", err)
	}
	if _, ok := loaded.ProfileClosures["default.toml"]; !ok {
		t.Fatalf("profile_closures lost on load: %+v", loaded.ProfileClosures)
	}
	if _, ok := loaded.ProfileFrozen["default.toml"]; !ok {
		t.Fatalf("profile_frozen lost on load: %+v", loaded.ProfileFrozen)
	}
}

// Pin: SetProfileClosure (the R2 writer used by commitPackagePlan)
// prunes frozen entries not selected at the frozen version — an
// R2-internal authority rule baked into today's write path.
func TestArch06CharacterizationSetProfileClosurePrunesStaleFrozen(t *testing.T) {
	_, db, settings, pkg := closureLightSetup(t)
	db.ProfileFrozen[settings.ProfileName] = map[string]string{
		"demo":  "1.0.0", // selected at frozen version -> kept
		"ghost": "2.0.0", // not selected -> pruned
	}
	SetProfileClosure(&db, settings.ProfileName, map[string]domain.InstalledPackage{"demo": pkg})
	frozen := db.ProfileFrozen[settings.ProfileName]
	if frozen["demo"] != "1.0.0" {
		t.Fatalf("selected frozen entry must be kept: %v", frozen)
	}
	if _, stale := frozen["ghost"]; stale {
		t.Fatalf("unselected frozen entry must be pruned: %v", frozen)
	}
}
