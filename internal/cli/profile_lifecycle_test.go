package cli

import (
	"fmt"
	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProfileLifecycleUseDefaultRemoveAndPrune(t *testing.T) {
	paths := platform.PathsForHome(t.TempDir())
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := config.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	if err := config.SetDefaultProfile(paths, "work"); err != nil {
		t.Fatalf("set work as default: %v", err)
	}
	if err := config.UseProfile(paths, "work", app.CommitConfigPlan); err != nil {
		t.Fatalf("load work profile: %v", err)
	}
	current, err := config.LoadSettings(paths)
	if err != nil || current.ProfileName != "work.toml" {
		t.Fatalf("current profile = %q, err=%v; want work.toml", current.ProfileName, err)
	}

	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("load profile database: %v", err)
	}
	profileSettings, err := config.LoadNamedSettings(paths, "work")
	if err != nil {
		t.Fatalf("load work settings: %v", err)
	}
	for index := 0; index < 3; index++ {
		generation, err := profilefiles.NewGeneration(profileSettings.Enabled, db.ProfileClosures["work.toml"], db.ProfileFrozen["work.toml"], "work.toml")
		if err != nil {
			t.Fatalf("create generation fixture %d: %v", index, err)
		}
		generation.ID = fmt.Sprintf("testgen%d", index)
		generation.CreatedAt = time.Now().UTC().Add(time.Duration(index+1) * time.Minute)
		generation.Digest, err = profilefiles.Digest(generation)
		if err != nil {
			t.Fatalf("digest generation fixture %d: %v", index, err)
		}
		content, err := profilefiles.Encode(generation)
		if err != nil {
			t.Fatalf("encode generation fixture %d: %v", index, err)
		}
		path, err := profilefiles.ManifestPath(paths.Profiles, "work.toml", generation.ID)
		if err != nil {
			t.Fatalf("resolve generation fixture path: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create generation directory: %v", err)
		}
		if err := platform.AtomicWriteFile(path, content, 0o644); err != nil {
			t.Fatalf("write generation fixture: %v", err)
		}
	}
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("testgen2\n"), 0o600); err != nil {
		t.Fatalf("select current generation: %v", err)
	}
	removed, err := config.PruneProfileGenerations(paths, "work", 2)
	if err != nil || removed != 2 {
		t.Fatalf("prune removed %d generations, err=%v; want 2", removed, err)
	}
	generations, currentID, err := config.ListProfileGenerations(paths, "work")
	if err != nil || len(generations) != 2 || currentID != "testgen2" {
		t.Fatalf("after prune generations=%d current=%q err=%v; want 2 and testgen2", len(generations), currentID, err)
	}
	if err := config.SetDefaultProfile(paths, "default"); err != nil {
		t.Fatalf("restore default fallback: %v", err)
	}
	if err := config.RemoveProfile(paths, "work"); err != nil {
		t.Fatalf("remove active work profile: %v", err)
	}
	current, err = config.LoadSettings(paths)
	if err != nil || current.ProfileName != "default.toml" {
		t.Fatalf("current profile after removing work = %q, err=%v; want default.toml", current.ProfileName, err)
	}
	if _, err := os.Stat(filepath.Join(paths.Profiles, "work.toml")); !os.IsNotExist(err) {
		t.Fatalf("work profile file still exists after removal: %v", err)
	}
}
