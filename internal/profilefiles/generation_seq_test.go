package profilefiles

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

func writeManifestFile(t *testing.T, profilesDir string, generation domain.ProfileGeneration) {
	t.Helper()
	raw, err := Encode(generation)
	if err != nil {
		t.Fatalf("Encode %s: %v", generation.ID, err)
	}
	path, err := ManifestPath(profilesDir, generation.Profile, generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func seqTestProfilesDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "default.toml"), []byte("[profile]\nenabled = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// B9: identical content reseals to the identical ID (A→B→A), regardless
// of Seq/CreatedAt; different content differs.
func TestContentDigestRepeatsForIdenticalContent(t *testing.T) {
	a1, err := NewGeneration([]string{"pkg#1.0.0"}, map[string]string{"pkg": "dir-a"}, nil, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewGeneration([]string{"pkg#2.0.0"}, map[string]string{"pkg": "dir-b"}, nil, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	a3, err := NewGeneration([]string{"pkg#1.0.0"}, map[string]string{"pkg": "dir-a"}, nil, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if a1.ID != a3.ID {
		t.Fatalf("A→B→A IDs differ: %q vs %q", a1.ID, a3.ID)
	}
	if a1.ID == b.ID {
		t.Fatalf("distinct contents share ID %q", a1.ID)
	}
	if a1.ID != a1.Digest {
		t.Fatalf("new seal ID %q != Digest %q, want ID == Digest == ContentDigest", a1.ID, a1.Digest)
	}
	// Seq and CreatedAt are excluded from the content digest.
	mutated := a1
	mutated.Seq = 42
	mutated.CreatedAt = a1.CreatedAt.Add(24 * time.Hour)
	if mutated.ID != a1.ID {
		t.Fatalf("SEQ/CreatedAt mutation changed identity inputs check: ID %q", mutated.ID)
	}
	cd, err := ContentDigest(mutated)
	if err != nil {
		t.Fatal(err)
	}
	if cd != a1.ID {
		t.Fatalf("ContentDigest with Seq/CreatedAt mutated = %q, want %q", cd, a1.ID)
	}
	// The resealed manifest (same ID, new Seq) still validates: Seq is
	// excluded from the content digest and the file may replace the old.
	mutated.Digest = a1.Digest
	mutated.ID = a1.ID
	if err := Validate(mutated, map[string]domain.InstalledPackage{}); err != nil {
		t.Fatalf("resealed A manifest must validate: %v", err)
	}
}

// B9 dual-read: legacy-scheme manifests (ID not content-derived,
// legacy Digest) validate exactly as before; tampered content fails.
func TestLegacyAndContentDigestValidation(t *testing.T) {
	legacy := makeGeneration(t, "legacy1", "default.toml", fixedTime,
		map[string]string{"mypkg": "artifact1"}, map[string]string{})
	if err := ValidatePayload(mustEncode(t, legacy), "default.toml", "legacy1"); err != nil {
		t.Fatalf("legacy manifest must validate: %v", err)
	}
	content, err := NewGeneration([]string{"mypkg"}, map[string]string{"mypkg": "artifact1"}, map[string]string{}, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePayload(mustEncode(t, content), "default.toml", content.ID); err != nil {
		t.Fatalf("content-digest manifest must validate: %v", err)
	}
	tampered := content
	tampered.Enabled = []string{"other#9.9.9"}
	raw, err := json.Marshal(tampered)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePayload(raw, "default.toml", content.ID); err == nil {
		t.Fatal("tampered content manifest validated, want digest failure")
	}
}

func mustEncode(t *testing.T, generation domain.ProfileGeneration) []byte {
	t.Helper()
	raw, err := Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// B9 ordering: legacy generations (Seq absent) get virtual seqs in
// chronological order; the first post-upgrade seal continues after the
// derived maximum, and List order follows effective seq throughout.
func TestListAssignsVirtualSeqsAndNextSeqContinues(t *testing.T) {
	profilesDir := seqTestProfilesDir(t)
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	writeManifestFile(t, profilesDir, makeGeneration(t, "legacy2", "default.toml", base.Add(2*time.Minute),
		map[string]string{"mypkg": "artifact2"}, map[string]string{}))
	writeManifestFile(t, profilesDir, makeGeneration(t, "legacy1", "default.toml", base.Add(time.Minute),
		map[string]string{"mypkg": "artifact1"}, map[string]string{}))
	pointerPath, err := PointerPath(profilesDir, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointerPath, []byte("legacy2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gens, _, err := List(profilesDir, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 2 || gens[0].ID != "legacy1" || gens[1].ID != "legacy2" {
		t.Fatalf("legacy list order = %+v, want [legacy1 legacy2]", gens)
	}
	if gens[0].Seq != 1 || gens[1].Seq != 2 {
		t.Fatalf("virtual seqs = %d,%d, want 1,2", gens[0].Seq, gens[1].Seq)
	}

	next, err := NextSeq(profilesDir, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if next != 3 {
		t.Fatalf("NextSeq = %d, want 3 (after derived legacy max)", next)
	}

	fresh, err := NewGeneration([]string{"mypkg#2.0.0"}, map[string]string{"mypkg": "artifact3"}, map[string]string{}, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	fresh.Seq = next
	writeManifestFile(t, profilesDir, fresh)

	gens, _, err = List(profilesDir, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 3 || gens[2].ID != fresh.ID || gens[2].Seq != 3 {
		t.Fatalf("mixed list = %+v, want fresh seal last with seq 3", gens)
	}
	next, err = NextSeq(profilesDir, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if next != 4 {
		t.Fatalf("NextSeq after persisted seal = %d, want 4", next)
	}
}
