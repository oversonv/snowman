package profilefiles

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
)

// PROFILE-P2: the channel lock snapshot round-trips, and pre-P2
// manifests (no "channels" field) still validate/load/list — the
// additive omitempty field must not change their digest bytes.
func TestGenerationChannelSnapshotRoundTripAndLegacyFixture(t *testing.T) {
	// Legacy shape: generation without Channels encodes without the
	// field at all and validates.
	legacy := makeGeneration(t, "a1", "default.toml", fixedTime,
		map[string]string{"mypkg": "artifact1"}, map[string]string{})
	rawLegacy, err := Encode(legacy)
	if err != nil {
		t.Fatalf("Encode legacy: %v", err)
	}
	if strings.Contains(string(rawLegacy), `"channels"`) {
		t.Fatalf("legacy manifest unexpectedly carries channels field: %s", rawLegacy)
	}
	if err := ValidatePayload(rawLegacy, "default.toml", "a1"); err != nil {
		t.Fatalf("ValidatePayload legacy: %v", err)
	}

	// Snapshot shape: persists and loads back equal (passed through
	// the on-disk List/ReadCurrent path, not just in-memory).
	snapshotted := makeGeneration(t, "b2", "default.toml", fixedTime.Add(3600_000_000_000),
		map[string]string{"mypkg": "artifact1"}, map[string]string{})
	snapshotted.Channels = []domain.ChannelSnapshot{
		{Name: "main", URL: "https://example.invalid/repo", Format: "spkg", IndexIdentity: "abc123"},
		{Name: "spkgchan", URL: "https://example.invalid/spkg", Format: "spkg", IndexIdentity: "def456"},
	}
	snapshotted = withDigest(t, snapshotted)
	raw, err := Encode(snapshotted)
	if err != nil {
		t.Fatalf("Encode snapshotted: %v", err)
	}
	if err := ValidatePayload(raw, "default.toml", "b2"); err != nil {
		t.Fatalf("ValidatePayload snapshotted: %v", err)
	}
	var decoded domain.ProfileGeneration
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(decoded.Channels) != 2 || decoded.Channels[0] != snapshotted.Channels[0] || decoded.Channels[1] != snapshotted.Channels[1] {
		t.Fatalf("round-trip channels mismatch: got %+v want %+v", decoded.Channels, snapshotted.Channels)
	}

	profilesDir := t.TempDir()
	writeProfileFile(t, profilesDir, "default")
	writeGenerationManifest(t, profilesDir, legacy)
	writeGenerationManifest(t, profilesDir, snapshotted)
	writeCurrentPointer(t, profilesDir, "default.toml", "b2")
	generations, current, err := List(profilesDir, "default")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if current != "b2" || len(generations) != 2 {
		t.Fatalf("List current=%q n=%d, want b2/2", current, len(generations))
	}
	if generations[0].Channels != nil {
		t.Fatalf("legacy generation decoded with channels: %+v", generations[0].Channels)
	}
	if len(generations[1].Channels) != 2 {
		t.Fatalf("snapshotted generation lost channels on List: %+v", generations[1].Channels)
	}
}

func TestGenerationChannelSnapshotRejectsUnsorted(t *testing.T) {
	generation := makeGeneration(t, "a1", "default.toml", fixedTime,
		map[string]string{"mypkg": "artifact1"}, map[string]string{})
	generation.Channels = []domain.ChannelSnapshot{
		{Name: "zeta", URL: "https://example.invalid/z", Format: "spkg", IndexIdentity: "1"},
		{Name: "alpha", URL: "https://example.invalid/a", Format: "spkg", IndexIdentity: "2"},
	}
	generation = withDigest(t, generation)
	if _, err := Encode(generation); err == nil {
		t.Fatal("Encode accepted unsorted channel snapshot")
	}
	raw, err := json.Marshal(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePayload(raw, "default.toml", "a1"); err == nil {
		t.Fatal("ValidatePayload accepted unsorted channel snapshot")
	}
}
