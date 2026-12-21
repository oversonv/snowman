package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/settingsformat"
)

func TestBrokenProfileDeclarationDoesNotBlockPhysicalCommands(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPaths(t)
	hello := makeTestPackage(t, "hello", "1.0.0", nil, []byte("#!/bin/sh\n"))
	extra := makeTestPackage(t, "extra", "1.0.0", nil, []byte("#!/bin/sh\n"))
	server := newTestRepository(t, map[string][]byte{"hello": hello, "extra": extra})
	defer server.Close()
	if err := config.SaveSettings(paths.Settings, domain.Settings{
		Channels: []domain.Channel{{Name: "main", URL: server.URL}},
		Enabled:  []string{},
	}); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"-y", "env", "install", "main#hello#latest"}); code != 0 {
		t.Fatalf("setup install exit = %d", code)
	}
	profilePath, err := config.ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	broken := []byte("[profile]\nenabled = [python]\n")
	if err := os.WriteFile(profilePath, broken, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"--json", "search", "hello"},
		{"--json", "env", "list"},
		{"--json", "env", "info", "main#hello#1.0.0"},
		{"--json", "env", "files", "hello#1.0.0"},
		{"--json", "env", "owns", "hello"},
		{"--json", "env", "why", "hello#1.0.0"},
		{"--json", "channel", "list"},
		{"--json", "profiles", "list"},
		{"--json", "profiles", "show", "default"},
		{"profiles", "generations", "default"},
		{"--json", "system", "doctor"},
		{"env", "catalogs"},
		{"store", "gc"},
	} {
		code, _, stderr := runCaptureBoth(t, args)
		if strings.Contains(stderr, "TOML line 2") || strings.Contains(stderr, "unsupported or invalid bare TOML") {
			t.Errorf("%v was blocked by the declaration parser: %s", args, stderr)
		}
		if code != 0 {
			t.Errorf("%v exit = %d, want 0 (stderr=%q)", args, code, stderr)
		}
	}

	code, _, stderr := runCaptureBoth(t, []string{"profiles", "update"})
	if code == 0 || !strings.Contains(stderr, "TOML line 2") {
		t.Fatalf("profiles update = (%d, %q), want a TOML parse refusal", code, stderr)
	}
	code, _, stderr = runCaptureBoth(t, []string{"-y", "env", "install", "main#extra#latest"})
	if code != 0 {
		t.Fatalf("env install on installed state exit = %d (stderr=%q)", code, stderr)
	}
	if !strings.Contains(stderr, "profiles update") || !strings.Contains(stderr, "unsupported or invalid bare TOML") {
		t.Fatalf("env install warning = %q, want declaration problem and profiles update guidance", stderr)
	}
	if got, err := os.ReadFile(profilePath); err != nil || string(got) != string(broken) {
		t.Fatalf("env install rewrote broken declaration: bytes=%q err=%v", got, err)
	}
	code, _, stderr = runCaptureBoth(t, []string{"-y", "env", "remove", "extra#latest"})
	if code != 0 {
		t.Fatalf("env remove on installed state exit = %d (stderr=%q)", code, stderr)
	}
	if got, err := os.ReadFile(profilePath); err != nil || string(got) != string(broken) {
		t.Fatalf("env remove rewrote broken declaration: bytes=%q err=%v", got, err)
	}

	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML(nil)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.CurrentProfile, []byte("ghost.toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--json", "env", "list"}, {"--json", "profiles", "list"}} {
		code, _, stderr := runCaptureBoth(t, args)
		if code != 0 {
			t.Errorf("%v with dangling selector exit = %d (stderr=%q)", args, code, stderr)
		}
	}
	code, stdout, stderr := runCaptureBoth(t, []string{"--json", "system", "doctor"})
	if code != 0 || !strings.Contains(stdout, "active profile is missing") || strings.Contains(stdout, "active profile (ghost)") {
		t.Fatalf("doctor with dangling selector = (%d, %q, %q)", code, stdout, stderr)
	}
	code, _, stderr = runCaptureBoth(t, []string{"profiles", "use", "default"})
	if code != 0 {
		t.Fatalf("profiles use did not repair selector: exit=%d stderr=%q", code, stderr)
	}
	if current, err := os.ReadFile(paths.CurrentProfile); err != nil || strings.TrimSpace(string(current)) != "default.toml" {
		t.Fatalf("current profile = %q, err=%v", current, err)
	}
}

func TestFreshEnvironmentListDoesNotWarn(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	code, _, stderr := runCaptureBoth(t, []string{"env", "list"})
	if code != 0 || stderr != "" {
		t.Fatalf("fresh env list = (%d, stderr=%q), want silent success", code, stderr)
	}
	if _, err := os.Stat(paths.Set); err == nil {
		t.Fatal("read-only env list created Snowman state")
	}
}
