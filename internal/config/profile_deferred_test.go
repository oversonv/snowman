package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/profilefiles"
)

func TestDeferredProfileLoadUsesSealedStateOnDeclarationErrors(t *testing.T) {
	for _, profile := range []string{
		"[profile]\nenabled = [python]\n",
		"[profile]\nenabled = [\"jq\"]\n",
		"[profile]\nenabled = [\"#1.0\"]\n",
	} {
		paths := matrixPaths(t, true)
		if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.test/repo")}); err != nil {
			t.Fatal(err)
		}
		writeMatrixProfile(t, paths, "default.toml", nil)
		profilePath, err := ProfilePath(paths, "default.toml")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(profilePath, []byte(profile), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.CurrentProfile, []byte("default.toml\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		settings, err := LoadSettingsWithOptions(paths, true)
		if err != nil {
			t.Fatalf("deferred load rejected %q: %v", profile, err)
		}
		if settings.ProfileDeclarationError == "" || len(settings.Enabled) != 0 {
			t.Fatalf("deferred settings = %+v, want invalid declaration and empty installed state", settings)
		}
		if _, err := LoadProfileSettings(paths, "default.toml"); err == nil {
			t.Fatalf("strict profile load accepted %q", profile)
		}
	}
}

func TestMissingSelectedProfileUsesGenerationAndLists(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.test/repo")}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.CurrentProfile, []byte("ghost.toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	generation, err := profilefiles.NewGeneration([]string{"pkg#1.0.0"}, map[string]string{}, nil, "ghost.toml")
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, "ghost.toml", generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	pointerPath, err := profilefiles.PointerPath(paths.Profiles, "ghost.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointerPath, []byte(generation.ID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	settings, err := LoadSettingsWithOptions(paths, true)
	if err != nil {
		t.Fatalf("load missing selected profile: %v", err)
	}
	if !settings.ProfileMissing || settings.ProfileName != "ghost.toml" || settings.GenerationID != generation.ID || len(settings.Enabled) != 1 || settings.Enabled[0] != "pkg#1.0.0" {
		t.Fatalf("settings = %+v, want sealed generation from missing selected profile", settings)
	}
	filenames, _, current, err := ListProfilesWithOptions(paths, true)
	if err != nil {
		t.Fatalf("list profiles with dangling current: %v", err)
	}
	if len(filenames) != 0 || current != "ghost.toml" {
		t.Fatalf("profiles = %v current=%q", filenames, current)
	}
}

func TestChannelsRemainFatalWithBrokenProfileDeclaration(t *testing.T) {
	paths := matrixPaths(t, true)
	writeMatrixProfile(t, paths, "default.toml", nil)
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte("[profile]\nenabled = [python]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Channels, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettingsWithOptions(paths, true); err == nil || strings.Contains(err.Error(), "python") {
		t.Fatalf("broken channels must remain fatal independently of declaration: %v", err)
	}
}

func TestWritableBootstrapDefersBrokenDeclarationDuringLegacyMigration(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.test/repo")}); err != nil {
		t.Fatal(err)
	}
	writeMatrixProfile(t, paths, "default.toml", nil)
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte("[profile]\nenabled = [python]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ProfilesLock, []byte("default.toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.CurrentProfile, []byte("default.toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Settings, []byte("channels = []\nenabled = [\"legacy#1.0\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	settings, err := LoadSettings(paths)
	if err != nil {
		t.Fatalf("writable command load: %v", err)
	}
	if settings.ProfileDeclarationError == "" || len(settings.Enabled) != 0 {
		t.Fatalf("settings = %+v, want deferred error and empty installed state", settings)
	}
	if _, err := os.Stat(paths.Settings); err != nil {
		t.Fatalf("legacy declaration was archived despite the broken profile: %v", err)
	}
}

func TestDeclarationFallbackDoesNotRewriteProfileOnRead(t *testing.T) {
	paths := matrixPaths(t, true)
	if err := WriteChannels(paths.Channels, []domain.Channel{matrixChannel("main", "https://example.test/repo")}); err != nil {
		t.Fatal(err)
	}
	writeMatrixProfile(t, paths, "default.toml", []string{"pkg#1.0.0"})
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	broken := []byte("[profile]\nenabled = [python]\n")
	if err := os.WriteFile(profilePath, broken, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettingsWithOptions(paths, true); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(profilePath)
	if err != nil || string(got) != string(broken) {
		t.Fatalf("read-only deferred load rewrote declaration: %q, %v", got, err)
	}
}
