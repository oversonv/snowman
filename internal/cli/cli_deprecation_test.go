package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
)

// Top-level forms (bare doctor/clean/self-update/shellenv and the env
// shortcuts, incl. bare show/rdepends) are ordinary commands: they work,
// never warn, and produce byte-identical stdout to their grouped
// counterparts. The duplicate grouped definitions env show / env
// rdepends / profiles switch / system clean are removed (canonical:
// env info, env why, profiles use, store gc); bare clean rewrites to
// store gc.

func runCaptureBoth(t *testing.T, argv []string) (int, string, string) {
	t.Helper()
	var stdout string
	var code int
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		var inner int
		inner, stdout = captureOutputFile(t, &os.Stdout, func() int {
			return runCLI(context.Background(), argv)
		})
		return inner
	})
	return code, stdout, stderr
}

func TestTopLevelFormsWorkWithoutWarning(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_ = sandboxPathsForHome(t, t.TempDir())

	cases := []struct {
		name string
		argv []string
	}{
		{"env shortcut frozen", []string{"--json", "frozen"}},
		{"bare doctor", []string{"--json", "doctor"}},
		{"bare self-update check form", []string{"shellenv", "bash"}},
		{"bare clean dry-run", []string{"--dry-run", "clean"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCaptureBoth(t, tc.argv)
			if code != 0 {
				t.Fatalf("%v exit code = %d, want 0 (stderr=%q)", tc.argv, code, stderr)
			}
			if strings.Contains(stderr, "deprecated form") {
				t.Fatalf("%v warned about deprecation: %q", tc.argv, stderr)
			}
			if strings.Contains(stdout, "deprecated") {
				t.Fatalf("%v stdout polluted by warning: %q", tc.argv, stdout)
			}
		})
	}

	// Stdout purity for the eval'd form: bare shellenv output must be
	// byte-identical to the canonical grouped form.
	_, bareOut, _ := runCaptureBoth(t, []string{"shellenv", "bash"})
	_, canonOut, canonErr := runCaptureBoth(t, []string{"env", "shellenv", "bash"})
	if bareOut != canonOut {
		t.Fatalf("bare shellenv stdout differs from env shellenv:\nbare=%q\ncanon=%q", bareOut, canonOut)
	}
	if strings.Contains(canonErr, "deprecated form") {
		t.Fatalf("canonical env shellenv warned: %q", canonErr)
	}

	// Grouped forms also never warn.
	for _, argv := range [][]string{{"--json", "env", "list"}, {"--json", "system", "doctor"}} {
		code, _, stderr := runCaptureBoth(t, argv)
		if code != 0 {
			t.Fatalf("%v exit code = %d, want 0 (stderr=%q)", argv, code, stderr)
		}
		if strings.Contains(stderr, "deprecated form") {
			t.Fatalf("canonical %v warned: %q", argv, stderr)
		}
	}
}

func TestBareDoctorCleanRewriteIsArgCountConsistent(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_ = sandboxPathsForHome(t, t.TempDir())

	// doctor/clean rewrite at any arg count like self-update/shellenv;
	// the grouped arity check rejects the extra arg (not unknown_command).
	for _, argv := range [][]string{{"doctor", "extra"}, {"clean", "extra"}} {
		code, _, stderr := runCaptureBoth(t, argv)
		if code != 2 {
			t.Fatalf("%v exit code = %d, want 2 (stderr=%q)", argv, code, stderr)
		}
		if strings.Contains(stderr, "Unknown command") {
			t.Fatalf("%v still reports unknown_command: %q", argv, stderr)
		}
	}
}

func TestRemovedDuplicateDefinitions(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	artifact := makeTestPackage(t, "hello", "1.0.0", nil, []byte("#!/bin/sh\necho hi\n"))
	server := newTestRepository(t, map[string][]byte{"hello": artifact})
	defer server.Close()
	settings := Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}
	if err := config.SaveSettings(paths.Settings, settings); err != nil {
		t.Fatal(err)
	}
	if code := runCLI(context.Background(), []string{"env", "install", "main#hello#latest"}); code != 0 {
		t.Fatalf("setup install failed with code %d", code)
	}

	// Removed grouped duplicates are unknown subcommands now.
	for _, argv := range [][]string{
		{"--json", "env", "show", "main#hello#1.0.0"},
		{"--json", "env", "rdepends", "hello#1.0.0"},
		{"profiles", "switch", "default"},
		{"system", "clean"},
	} {
		code, _, stderr := runCaptureBoth(t, argv)
		if code != 2 || !strings.Contains(stderr, "Unknown subcommand") {
			t.Fatalf("removed definition %v exit=%d stderr=%q, want unknown_subcommand", argv, code, stderr)
		}
	}
	// help all / group help no longer list the removed definitions.
	for _, argv := range [][]string{{"help", "all"}, {"help", "env"}, {"help", "profiles"}, {"help", "system"}} {
		code, stdout, _ := runCaptureBoth(t, argv)
		if code != 0 {
			t.Fatalf("%v exit=%d", argv, code)
		}
		for _, banned := range []string{"env show", "env rdepends", "profiles switch", "system clean"} {
			if strings.Contains(stdout, banned) {
				t.Fatalf("%v still lists removed definition %q:\n%s", argv, banned, stdout)
			}
		}
	}

	cases := []struct {
		name string
		argv []string
	}{
		{"top-level show synonym", []string{"--json", "show", "main#hello#1.0.0"}},
		{"top-level rdepends synonym", []string{"--json", "rdepends", "hello#1.0.0"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCaptureBoth(t, tc.argv)
			if code != 0 {
				t.Fatalf("%v exit code = %d, want 0 (stderr=%q)", tc.argv, code, stderr)
			}
			if strings.Contains(stderr, "deprecated form") {
				t.Fatalf("%v warned about deprecation: %q", tc.argv, stderr)
			}
			if strings.Contains(stdout, "deprecated") {
				t.Fatalf("%v stdout polluted by warning: %q", tc.argv, stdout)
			}
		})
	}

	// env info/env why also stay silent.
	for _, argv := range [][]string{
		{"--json", "env", "info", "main#hello#1.0.0"},
		{"--json", "env", "why", "hello#1.0.0"},
	} {
		code, _, stderr := runCaptureBoth(t, argv)
		if code != 0 {
			t.Fatalf("%v exit code = %d, want 0 (stderr=%q)", argv, code, stderr)
		}
		if strings.Contains(stderr, "deprecated form") {
			t.Fatalf("canonical %v warned: %q", argv, stderr)
		}
	}
}
