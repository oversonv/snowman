package profilefiles

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

// fixedTime is a deterministic timestamp for manually built generations.
var fixedTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func withDigest(t *testing.T, generation domain.ProfileGeneration) domain.ProfileGeneration {
	t.Helper()
	digest, err := Digest(generation)
	if err != nil {
		t.Fatalf("Digest: %v", err)
	}
	generation.Digest = digest
	return generation
}

func makeGeneration(t *testing.T, id, profile string, createdAt time.Time, closure, frozen map[string]string) domain.ProfileGeneration {
	t.Helper()
	if closure == nil {
		closure = map[string]string{}
	}
	if frozen == nil {
		frozen = map[string]string{}
	}
	return withDigest(t, domain.ProfileGeneration{
		SchemaVersion: SchemaVersion,
		ID:            id,
		Profile:       profile,
		CreatedAt:     createdAt,
		Enabled:       []string{"mypkg"},
		Closure:       closure,
		Frozen:        frozen,
	})
}

func assertAppErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %q, got nil", code)
	}
	appErr, ok := apperrors.As(err)
	if !ok {
		t.Fatalf("expected *AppError with code %q, got %T: %v", code, err, err)
	}
	if appErr.Code != code {
		t.Fatalf("expected error code %q, got %q (%v)", code, appErr.Code, err)
	}
}

func TestDigestStabilityAndDeterminism(t *testing.T) {
	generation := makeGeneration(t, "a1", "default.toml", fixedTime,
		map[string]string{"mypkg": "artifact1"}, map[string]string{"mypkg": "1.0"})

	first, err := Digest(generation)
	if err != nil {
		t.Fatalf("Digest: %v", err)
	}
	if first == "" {
		t.Fatal("Digest returned empty string")
	}
	second, err := Digest(generation)
	if err != nil {
		t.Fatalf("Digest (second call): %v", err)
	}
	if second != first {
		t.Fatalf("Digest not deterministic: %q != %q", first, second)
	}

	// Digest clears the stored Digest field, so a bogus stored value
	// must not affect the computed digest.
	stale := generation
	stale.Digest = "bogus-stored-digest"
	staleDigest, err := Digest(stale)
	if err != nil {
		t.Fatalf("Digest with stale stored digest: %v", err)
	}
	if staleDigest != first {
		t.Fatalf("Digest should ignore stored Digest field: %q != %q", staleDigest, first)
	}

	// Changing the closure must change the digest.
	changed := generation
	changed.Closure = map[string]string{"mypkg": "artifact2"}
	changedDigest, err := Digest(changed)
	if err != nil {
		t.Fatalf("Digest after closure change: %v", err)
	}
	if changedDigest == first {
		t.Fatalf("Digest unchanged after Closure change: %q", changedDigest)
	}
}

func TestEncodeValidatePayloadRoundTrip(t *testing.T) {
	// Fixture built via NewGeneration exercises the production constructor.
	generation, err := NewGeneration(
		[]string{"mypkg"},
		map[string]string{"mypkg": "artifact1"},
		map[string]string{"mypkg": "1.0"},
		"default.toml",
	)
	if err != nil {
		t.Fatalf("NewGeneration: %v", err)
	}
	if !ValidID(generation.ID) {
		t.Fatalf("NewGeneration ID %q does not match IDPattern", generation.ID)
	}

	raw, err := Encode(generation)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if err := ValidatePayload(raw, generation.Profile, generation.ID); err != nil {
		t.Fatalf("ValidatePayload rejected freshly encoded generation: %v", err)
	}

	var decoded domain.ProfileGeneration
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal encoded payload: %v", err)
	}
	if decoded.ID != generation.ID || decoded.Profile != generation.Profile ||
		decoded.SchemaVersion != generation.SchemaVersion || decoded.Digest != generation.Digest {
		t.Fatalf("round-trip metadata mismatch: got %+v, want %+v", decoded, generation)
	}
	if decoded.Closure["mypkg"] != "artifact1" || decoded.Frozen["mypkg"] != "1.0" {
		t.Fatalf("round-trip closure/frozen mismatch: %+v", decoded)
	}
	if len(decoded.Enabled) != 1 || decoded.Enabled[0] != "mypkg" {
		t.Fatalf("round-trip enabled mismatch: %+v", decoded.Enabled)
	}
	if !decoded.CreatedAt.Equal(generation.CreatedAt) {
		t.Fatalf("round-trip CreatedAt mismatch: %v != %v", decoded.CreatedAt, generation.CreatedAt)
	}

	// Encode must refuse a generation whose stored digest is stale.
	stale := generation
	stale.Digest = "bogus-stored-digest"
	if _, err := Encode(stale); err == nil {
		t.Fatal("Encode accepted generation with mismatched digest")
	} else {
		assertAppErrorCode(t, err, "invalid_database")
	}
}

func TestValidatePayloadRejectsMismatches(t *testing.T) {
	generation := makeGeneration(t, "a1", "default.toml", fixedTime,
		map[string]string{"mypkg": "artifact1"}, map[string]string{"mypkg": "1.0"})

	raw, err := Encode(generation)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if err := ValidatePayload(raw, generation.Profile, generation.ID); err != nil {
		t.Fatalf("sanity: valid payload rejected: %v", err)
	}

	marshal := func(t *testing.T, g domain.ProfileGeneration) []byte {
		t.Helper()
		encoded, err := json.Marshal(g)
		if err != nil {
			t.Fatalf("marshal tampered generation: %v", err)
		}
		return encoded
	}

	tests := []struct {
		name    string
		raw     []byte
		profile string
		id      string
	}{
		{name: "wrong ID", raw: raw, profile: "default.toml", id: "b2"},
		{name: "wrong profile", raw: raw, profile: "other.toml", id: "a1"},
		{
			name:    "wrong schema version",
			raw:     marshal(t, withDigest(t, domain.ProfileGeneration{SchemaVersion: SchemaVersion + 1, ID: generation.ID, Profile: generation.Profile, CreatedAt: generation.CreatedAt, Enabled: generation.Enabled, Closure: generation.Closure, Frozen: generation.Frozen})),
			profile: "default.toml",
			id:      "a1",
		},
		{
			name:    "digest mismatch",
			raw:     marshal(t, domain.ProfileGeneration{SchemaVersion: generation.SchemaVersion, ID: generation.ID, Profile: generation.Profile, CreatedAt: generation.CreatedAt, Enabled: generation.Enabled, Closure: map[string]string{"mypkg": "artifact2"}, Frozen: generation.Frozen, Digest: generation.Digest}),
			profile: "default.toml",
			id:      "a1",
		},
		{
			name:    "stored digest does not match contents",
			raw:     marshal(t, domain.ProfileGeneration{SchemaVersion: generation.SchemaVersion, ID: generation.ID, Profile: generation.Profile, CreatedAt: generation.CreatedAt, Enabled: generation.Enabled, Closure: generation.Closure, Frozen: generation.Frozen, Digest: "0000000000000000000000000000000000000000000000000000000000000000"}),
			profile: "default.toml",
			id:      "a1",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePayload(tc.raw, tc.profile, tc.id)
			assertAppErrorCode(t, err, "invalid_database")
		})
	}
}

func TestValidateRejectsInvalidFrozenEntries(t *testing.T) {
	artifact := domain.InstalledPackage{Name: "mypkg", Version: "1.0", Dir: "artifact1"}

	valid := makeGeneration(t, "a1", "default.toml", fixedTime,
		map[string]string{"mypkg": "artifact1"}, map[string]string{"mypkg": "1.0"})
	artifacts := map[string]domain.InstalledPackage{"artifact1": artifact}
	if err := Validate(valid, artifacts); err != nil {
		t.Fatalf("Validate rejected valid generation: %v", err)
	}

	tests := []struct {
		name       string
		generation domain.ProfileGeneration
		artifacts  map[string]domain.InstalledPackage
	}{
		{
			name: "frozen entry not in closure",
			generation: makeGeneration(t, "a1", "default.toml", fixedTime,
				map[string]string{"mypkg": "artifact1"}, map[string]string{"otherpkg": "1.0"}),
			artifacts: artifacts,
		},
		{
			name: "frozen entry artifact missing",
			generation: makeGeneration(t, "a1", "default.toml", fixedTime,
				map[string]string{"mypkg": "artifact1"}, map[string]string{"mypkg": "1.0"}),
			artifacts: map[string]domain.InstalledPackage{},
		},
		{
			name: "frozen entry version mismatch",
			generation: makeGeneration(t, "a1", "default.toml", fixedTime,
				map[string]string{"mypkg": "artifact1"}, map[string]string{"mypkg": "1.0"}),
			artifacts: map[string]domain.InstalledPackage{
				"artifact1": {Name: "mypkg", Version: "2.0", Dir: "artifact1"},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertAppErrorCode(t, Validate(tc.generation, tc.artifacts), "invalid_database")
		})
	}
}

func TestFilenameValidation(t *testing.T) {
	valid := map[string]string{
		"default":      "default.toml",
		"a":            "a.toml",
		"my-profile_1": "my-profile_1.toml",
		"Profile2":     "Profile2.toml",
	}
	for name, want := range valid {
		got, err := Filename(name)
		if err != nil {
			t.Fatalf("Filename(%q): %v", name, err)
		}
		if got != want {
			t.Fatalf("Filename(%q) = %q, want %q", name, got, want)
		}
	}

	invalid := []string{"../x", "a/b", "", "profiles.lock", "   ", ".hidden", "-leading", "_leading", "a b", "a.toml", "a/b.toml"}
	for _, name := range invalid {
		if got, err := Filename(name); err == nil {
			t.Fatalf("Filename(%q) = %q, want error", name, got)
		}
	}
}

func TestProfilePathValidation(t *testing.T) {
	profilesDir := t.TempDir()

	valid := []string{"default.toml", "my-profile_1.toml", "a.toml"}
	for _, filename := range valid {
		path, err := ProfilePath(profilesDir, filename)
		if err != nil {
			t.Fatalf("ProfilePath(%q): %v", filename, err)
		}
		if want := filepath.Join(profilesDir, filename); path != want {
			t.Fatalf("ProfilePath(%q) = %q, want %q", filename, path, want)
		}
	}

	invalid := []string{"../x", "a/b", "", "profiles.lock", "../x.toml", "a/b.toml", "x.txt", ".toml", "a b.toml", "no-suffix"}
	for _, filename := range invalid {
		if path, err := ProfilePath(profilesDir, filename); err == nil {
			t.Fatalf("ProfilePath(%q) = %q, want error", filename, path)
		}
	}
}

func TestIDPatternAndValidID(t *testing.T) {
	valid := []string{"a1", "b2", "abc123", "0", "18d3f2a1b0", "zzzz"}
	for _, id := range valid {
		if !ValidID(id) {
			t.Fatalf("ValidID(%q) = false, want true", id)
		}
		if !IDPattern.MatchString(id) {
			t.Fatalf("IDPattern.MatchString(%q) = false, want true", id)
		}
	}

	invalid := []string{"", "A1", "ABC", "a-1", "a_1", "a/b", "../x", "a.b", " a1", "a1 ", "a! "}
	for _, id := range invalid {
		if ValidID(id) {
			t.Fatalf("ValidID(%q) = true, want false", id)
		}
		if IDPattern.MatchString(id) {
			t.Fatalf("IDPattern.MatchString(%q) = true, want false", id)
		}
	}
}

// --- List fixtures -------------------------------------------------------

func writeProfileFile(t *testing.T, profilesDir, name string) {
	t.Helper()
	filename, err := Filename(name)
	if err != nil {
		t.Fatalf("Filename(%q): %v", name, err)
	}
	path := filepath.Join(profilesDir, filename)
	if err := os.WriteFile(path, []byte("# profile\n"), 0o644); err != nil {
		t.Fatalf("write profile file: %v", err)
	}
}

func writeGenerationManifest(t *testing.T, profilesDir string, generation domain.ProfileGeneration) {
	t.Helper()
	raw, err := Encode(generation)
	if err != nil {
		t.Fatalf("Encode generation %q: %v", generation.ID, err)
	}
	path, err := ManifestPath(profilesDir, generation.Profile, generation.ID)
	if err != nil {
		t.Fatalf("ManifestPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create generation dir: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write generation manifest: %v", err)
	}
}

func writeCurrentPointer(t *testing.T, profilesDir, profileFilename, id string) {
	t.Helper()
	path, err := PointerPath(profilesDir, profileFilename)
	if err != nil {
		t.Fatalf("PointerPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create profile dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(id+"\n"), 0o600); err != nil {
		t.Fatalf("write generation pointer: %v", err)
	}
}

func TestListMissingProfile(t *testing.T) {
	profilesDir := t.TempDir()
	generations, current, err := List(profilesDir, "missing")
	assertAppErrorCode(t, err, "profile_not_found")
	if generations != nil || current != "" {
		t.Fatalf("expected nil generations and empty current, got %v / %q", generations, current)
	}
}

func TestListGenerationsWithoutPointer(t *testing.T) {
	profilesDir := t.TempDir()
	writeProfileFile(t, profilesDir, "main")
	generation := makeGeneration(t, "a1", "main.toml", fixedTime,
		map[string]string{"mypkg": "artifact1"}, map[string]string{})
	writeGenerationManifest(t, profilesDir, generation)
	// Deliberately no .generation pointer.

	_, _, err := List(profilesDir, "main")
	assertAppErrorCode(t, err, "invalid_database")
}

func TestListSkipsCorruptManifestAndKeepsHealthyGeneration(t *testing.T) {
	profilesDir := t.TempDir()
	writeProfileFile(t, profilesDir, "default")
	healthy := makeGeneration(t, "healthy1", "default.toml", fixedTime, map[string]string{}, map[string]string{})
	writeGenerationManifest(t, profilesDir, healthy)
	corruptPath := filepath.Join(profilesDir, "default", "generations", "corrupt1.json")
	if err := os.WriteFile(corruptPath, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeCurrentPointer(t, profilesDir, "default.toml", healthy.ID)

	generations, current, err := List(profilesDir, "default")
	if err != nil {
		t.Fatalf("List with one corrupt manifest: %v", err)
	}
	if current != healthy.ID || len(generations) != 1 || generations[0].ID != healthy.ID {
		t.Fatalf("List = %#v current=%q", generations, current)
	}
}

func TestReferencedArtifactIDsIncludesOrphanProfileGenerations(t *testing.T) {
	profilesDir := t.TempDir()
	orphan := makeGeneration(t, "orphan1", "orphan.toml", fixedTime, map[string]string{"pkg": "artifact-orphan"}, map[string]string{})
	writeGenerationManifest(t, profilesDir, orphan)

	referenced, err := ReferencedArtifactIDs(profilesDir)
	if err != nil {
		t.Fatalf("ReferencedArtifactIDs: %v", err)
	}
	if !referenced["artifact-orphan"] {
		t.Fatalf("orphan generation artifact was not rooted: %v", referenced)
	}
}

func TestListHappyPathSortedWithCurrent(t *testing.T) {
	profilesDir := t.TempDir()
	writeProfileFile(t, profilesDir, "main")

	earlier := fixedTime
	later := fixedTime.Add(time.Hour)
	genA := makeGeneration(t, "a1", "main.toml", earlier,
		map[string]string{"mypkg": "artifact1"}, map[string]string{})
	genB := makeGeneration(t, "b2", "main.toml", later,
		map[string]string{"mypkg": "artifact2"}, map[string]string{})

	// Write in reverse chronological order so the result proves sorting.
	writeGenerationManifest(t, profilesDir, genB)
	writeGenerationManifest(t, profilesDir, genA)
	writeCurrentPointer(t, profilesDir, "main.toml", "b2")

	generations, current, err := List(profilesDir, "main")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if current != "b2" {
		t.Fatalf("current = %q, want %q", current, "b2")
	}
	if len(generations) != 2 {
		t.Fatalf("expected 2 generations, got %d: %+v", len(generations), generations)
	}
	if generations[0].ID != "a1" || generations[1].ID != "b2" {
		t.Fatalf("generations not sorted by CreatedAt: [%q %q]", generations[0].ID, generations[1].ID)
	}
	if !generations[0].CreatedAt.Before(generations[1].CreatedAt) {
		t.Fatalf("generations not in chronological order: %v, %v", generations[0].CreatedAt, generations[1].CreatedAt)
	}
}

func TestArtifactReferencedByGenerations(t *testing.T) {
	profilesDir := t.TempDir()

	writeProfileFile(t, profilesDir, "alpha")
	writeProfileFile(t, profilesDir, "beta")

	alphaGen := makeGeneration(t, "a1", "alpha.toml", fixedTime,
		map[string]string{"pkgalpha": "art-alpha"}, map[string]string{})
	writeGenerationManifest(t, profilesDir, alphaGen)
	writeCurrentPointer(t, profilesDir, "alpha.toml", "a1")

	betaGen := makeGeneration(t, "b2", "beta.toml", fixedTime,
		map[string]string{"pkgbeta": "art-beta"}, map[string]string{})
	writeGenerationManifest(t, profilesDir, betaGen)
	writeCurrentPointer(t, profilesDir, "beta.toml", "b2")

	tests := []struct {
		artifactID string
		want       bool
	}{
		{artifactID: "art-alpha", want: true},
		{artifactID: "art-beta", want: true},
		{artifactID: "art-missing", want: false},
		{artifactID: "", want: false},
	}
	for _, tc := range tests {
		got, err := ArtifactReferencedByGenerations(profilesDir, tc.artifactID)
		if err != nil {
			t.Fatalf("ArtifactReferencedByGenerations(%q): %v", tc.artifactID, err)
		}
		if got != tc.want {
			t.Fatalf("ArtifactReferencedByGenerations(%q) = %v, want %v", tc.artifactID, got, tc.want)
		}
	}
}

// TestReferencedArtifactIDsMatchesPerArtifactAPI is the PERF-01 equivalence
// reproduction: on a multi-profile, multi-generation fixture the single-pass
// set must agree with calling the old per-artifact API for every probe ID,
// including IDs referenced only by non-current generations.
func TestReferencedArtifactIDsMatchesPerArtifactAPI(t *testing.T) {
	profilesDir := t.TempDir()
	writeProfileFile(t, profilesDir, "alpha")
	writeProfileFile(t, profilesDir, "beta")

	const generationsPerProfile = 30
	want := map[string]bool{"shared-art": true}
	for _, profile := range []string{"alpha", "beta"} {
		for i := 0; i < generationsPerProfile; i++ {
			id := fmt.Sprintf("g%02d", i)
			unique := fmt.Sprintf("art-%s-%02d", profile, i)
			want[unique] = true
			generation := makeGeneration(t, id, profile+".toml", fixedTime.Add(time.Duration(i)*time.Minute),
				map[string]string{"mypkg": unique, "shared": "shared-art"}, map[string]string{})
			writeGenerationManifest(t, profilesDir, generation)
		}
		writeCurrentPointer(t, profilesDir, profile+".toml", fmt.Sprintf("g%02d", generationsPerProfile-1))
	}

	got, err := ReferencedArtifactIDs(profilesDir)
	if err != nil {
		t.Fatalf("ReferencedArtifactIDs: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("ReferencedArtifactIDs returned %d ids, want %d: %v", len(got), len(want), got)
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("ReferencedArtifactIDs missing %q", id)
		}
	}

	probes := []string{"shared-art", "art-alpha-00", "art-alpha-29", "art-beta-07", "art-beta-29", "art-missing", ""}
	for _, probe := range probes {
		perArtifact, err := ArtifactReferencedByGenerations(profilesDir, probe)
		if err != nil {
			t.Fatalf("ArtifactReferencedByGenerations(%q): %v", probe, err)
		}
		if got[probe] != perArtifact {
			t.Fatalf("probe %q: ReferencedArtifactIDs=%v, ArtifactReferencedByGenerations=%v", probe, got[probe], perArtifact)
		}
	}
}

func TestReferencedArtifactIDsSurfacesBrokenManifest(t *testing.T) {
	profilesDir := t.TempDir()
	writeProfileFile(t, profilesDir, "alpha")
	writeProfileFile(t, profilesDir, "beta")

	alphaGen := makeGeneration(t, "a1", "alpha.toml", fixedTime,
		map[string]string{"mypkg": "art-alpha"}, map[string]string{})
	writeGenerationManifest(t, profilesDir, alphaGen)
	writeCurrentPointer(t, profilesDir, "alpha.toml", "a1")

	betaGen := makeGeneration(t, "b2", "beta.toml", fixedTime,
		map[string]string{"mypkg": "art-beta"}, map[string]string{})
	writeGenerationManifest(t, profilesDir, betaGen)
	writeCurrentPointer(t, profilesDir, "beta.toml", "b2")

	manifestPath, err := ManifestPath(profilesDir, "beta.toml", "b2")
	if err != nil {
		t.Fatalf("ManifestPath: %v", err)
	}
	if err := os.WriteFile(manifestPath, []byte("{broken"), 0o644); err != nil {
		t.Fatalf("corrupt manifest: %v", err)
	}

	if _, err := ReferencedArtifactIDs(profilesDir); err == nil {
		t.Fatal("ReferencedArtifactIDs accepted a broken generation manifest")
	}
	// The per-artifact API likewise errors for an ID not found before the
	// broken profile; the single-pass API must not silently skip it.
	if _, err := ArtifactReferencedByGenerations(profilesDir, "art-missing"); err == nil {
		t.Fatal("ArtifactReferencedByGenerations accepted a broken generation manifest")
	}
}
