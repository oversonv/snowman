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
		{"--json", "env", "info", "main#hello#1.0.0"},
		{"--json", "env", "files", "hello#1.0.0"},
		{"--json", "env", "owns", "hello"},
		{"--json", "env", "why", "hello#1.0.0"},
		{"--json", "channel", "list"},
		{"--json", "profiles", "list"},
		{"--json", "profiles", "show", "default"},
		{"profiles", "generations", "default"},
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

	// env list still prints installed state, but the warning is the
	// parse failure (fix the file, then profiles update) — not the
	// misleading staged-diff text.
	code, stdout, stderr := runCaptureBoth(t, []string{"--json", "env", "list"})
	if code != 0 || !strings.Contains(stdout, "hello") {
		t.Fatalf("env list on broken declaration = (%d, stdout=%q, stderr=%q), want installed state", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "Profile file cannot be parsed") || !strings.Contains(stderr, "TOML line 2") || !strings.Contains(stderr, "fix profiles/default.toml, then run 'snowman profiles update'") {
		t.Fatalf("env list warning = %q, want parse-accurate tree", stderr)
	}
	if strings.Contains(stderr, "enabled entries differ from current generation") || strings.Contains(stderr, "has unapplied changes") {
		t.Fatalf("env list warning = %q, must not claim a staged diff for a broken file", stderr)
	}

	// doctor reports the broken declaration as a failure (exit 1)
	// instead of [ok] on the declaration-independent closure.
	code, stdout, stderr = runCaptureBoth(t, []string{"system", "doctor"})
	if code != 1 {
		t.Fatalf("doctor on broken declaration exit = %d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "[fail] active profile declaration") || !strings.Contains(stdout, "TOML line 2") {
		t.Fatalf("doctor output = %q, want declaration fail item with parse detail", stdout)
	}
	code, stdout, _ = runCaptureBoth(t, []string{"--json", "system", "doctor"})
	if code != 1 || !strings.Contains(stdout, `"label": "active profile declaration"`) || !strings.Contains(stdout, `"failures": 1`) || !strings.Contains(stdout, "TOML line 2") {
		t.Fatalf("doctor --json on broken declaration = (%d, %q), want fail item with parse detail", code, stdout)
	}

	code, _, stderr = runCaptureBoth(t, []string{"profiles", "update"})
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
	code, stdout, stderr = runCaptureBoth(t, []string{"--json", "system", "doctor"})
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

// Rollback is the repair path for a broken declaration: it operates on
// sealed generations and rewrites the declaration from the target
// generation, healing the file. profiles use must likewise switch away
// from a broken current declaration without parsing it.
func TestRollbackAndUseOnBrokenDeclaration(t *testing.T) {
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
		t.Fatalf("setup install hello exit = %d", code)
	}
	settings, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	helloGen := settings.GenerationID
	sealedEnabled := append([]string(nil), settings.Enabled...)
	if helloGen == "" || len(sealedEnabled) == 0 {
		t.Fatalf("setup: hello generation = %q enabled=%v", helloGen, sealedEnabled)
	}
	if code := runCLI(context.Background(), []string{"-y", "env", "install", "main#extra#latest"}); code != 0 {
		t.Fatalf("setup install extra exit = %d", code)
	}
	if code := runCLI(context.Background(), []string{"profiles", "install", "work"}); code != 0 {
		t.Fatalf("setup create work profile exit = %d", code)
	}
	profilePath, err := config.ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	broken := []byte("bareword\n")
	if err := os.WriteFile(profilePath, broken, 0o644); err != nil {
		t.Fatal(err)
	}

	// Rollback to the previous (hello) generation succeeds on the
	// broken file and heals it to exactly the sealed Enabled.
	code, _, stderr := runCaptureBoth(t, []string{"-y", "profiles", "rollback", "default"})
	if code != 0 {
		t.Fatalf("rollback on broken declaration exit = %d (stderr=%q)", code, stderr)
	}
	healed, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	if want := settingsformat.EncodeProfileTOML(sealedEnabled); string(healed) != want {
		t.Fatalf("healed declaration = %q, want sealed Enabled encoding %q", healed, want)
	}
	settings, err = config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}
	if settings.GenerationID != helloGen {
		t.Fatalf("generation after rollback = %q, want %q", settings.GenerationID, helloGen)
	}
	if settings.ProfileDeclarationError != "" {
		t.Fatalf("declaration error after heal = %q, want cleared", settings.ProfileDeclarationError)
	}

	// env list is clean after the heal and profiles update works again.
	code, stdout, stderr := runCaptureBoth(t, []string{"env", "list"})
	if code != 0 || !strings.Contains(stdout, "hello#1.0.0") || strings.Contains(stdout, "extra") {
		t.Fatalf("env list after heal = (%d, stdout=%q, stderr=%q)", code, stdout, stderr)
	}
	if stderr != "" {
		t.Fatalf("env list after heal stderr = %q, want clean", stderr)
	}
	code, _, stderr = runCaptureBoth(t, []string{"profiles", "update"})
	if code != 0 {
		t.Fatalf("profiles update after heal exit = %d (stderr=%q)", code, stderr)
	}

	// profiles use switches away from a broken current declaration.
	if err := os.WriteFile(profilePath, broken, 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runCaptureBoth(t, []string{"profiles", "use", "work"})
	if code != 0 {
		t.Fatalf("profiles use on broken current exit = %d (stderr=%q)", code, stderr)
	}
	current, err := os.ReadFile(paths.CurrentProfile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(current)) != "work.toml" {
		t.Fatalf(".current = %q, want work.toml", current)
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
