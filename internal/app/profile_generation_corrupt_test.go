package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
)

func TestRollbackSkipsCorruptGenerationAndRestoresHealthyOne(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	if err := config.EnsureConfiguration(paths); err != nil {
		t.Fatal(err)
	}
	profilePath, err := config.ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML(nil)), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := profilefiles.NewGeneration(nil, map[string]string{}, nil, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	// B9: generation IDs are content digests, so first and current must
	// carry distinct content to produce two separate manifest files.
	current, err := profilefiles.NewGeneration([]string{"pkg#1.0.0"}, map[string]string{}, map[string]string{"pkg": "1.0.0"}, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	for _, generation := range []domain.ProfileGeneration{first, current} {
		raw, encodeErr := profilefiles.Encode(generation)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		manifest, pathErr := profilefiles.ManifestPath(paths.Profiles, "default.toml", generation.ID)
		if pathErr != nil {
			t.Fatal(pathErr)
		}
		if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifest, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	corruptPath := filepath.Join(paths.Profiles, "default", "generations", "corrupt1.json")
	if err := os.WriteFile(corruptPath, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	pointer, err := profilefiles.PointerPath(paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointer, []byte(current.ID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	generations, _, err := config.ListProfileGenerations(paths, "default")
	if err != nil || len(generations) != 2 {
		t.Fatalf("generation list = %d, %v; want two valid generations", len(generations), err)
	}
	if err := RollbackProfileWithPlan(paths, "default", "corrupt1", nil); err == nil || !strings.Contains(err.Error(), "corrupt1") {
		t.Fatal("rollback accepted a corrupt generation manifest")
	}
	if err := RollbackProfileWithPlan(paths, "default", first.ID, nil); err != nil {
		t.Fatalf("rollback to healthy generation: %v", err)
	}
	got, err := profilefiles.ReadCurrentID(paths.Profiles, "default.toml")
	if err != nil || got != first.ID {
		t.Fatalf("current generation = %q, %v; want %q", got, err, first.ID)
	}
}
