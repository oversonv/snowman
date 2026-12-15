package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
)

// LEG-12: superseded top-level forms stay wired but warn once per invocation
// (stderr only) naming the canonical grouped form; canonical forms never warn.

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

func TestDeprecatedTopLevelFormsWarnOnce(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_ = sandboxPathsForHome(t, t.TempDir())

	cases := []struct {
		name      string
		argv      []string
		wantForm  string
		wantCanon string
	}{
		{"env shortcut list", []string{"--json", "list"}, "list", "env list"},
		{"bare doctor", []string{"--json", "doctor"}, "doctor", "system doctor"},
		{"top-level shellenv", []string{"shellenv", "bash"}, "shellenv", "env shellenv"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCaptureBoth(t, tc.argv)
			if code != 0 {
				t.Fatalf("%v exit code = %d, want 0 (stderr=%q)", tc.argv, code, stderr)
			}
			want := "deprecated form \"" + tc.wantForm + "\": use \"" + tc.wantCanon + "\" instead"
			if !strings.Contains(stderr, want) {
				t.Fatalf("%v stderr missing %q; got %q", tc.argv, want, stderr)
			}
			if !strings.Contains(stderr, "removed in the next major version") {
				t.Fatalf("%v stderr missing removal horizon; got %q", tc.argv, stderr)
			}
			if n := strings.Count(stderr, "deprecated form \""); n != 1 {
				t.Fatalf("%v warned %d times, want exactly once: %q", tc.argv, n, stderr)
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

	// Canonical grouped forms never warn.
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

	// LEG-12: doctor/clean previously rewrote only when alone, so an extra
	// arg produced unknown_command. Now they rewrite like
	// self-update/shellenv and the grouped arity check rejects the extra arg.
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

func TestEnvShowRdependsWarnTowardsInfoWhy(t *testing.T) {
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
	if code := runCLI(context.Background(), []string{"-y", "env", "install", "main#hello#latest"}); code != 0 {
		t.Fatalf("setup install failed with code %d", code)
	}

	cases := []struct {
		name      string
		argv      []string
		wantForm  string
		wantCanon string
	}{
		{"env show", []string{"--json", "env", "show", "main#hello#1.0.0"}, "env show", "env info"},
		{"env rdepends", []string{"--json", "env", "rdepends", "hello#1.0.0"}, "env rdepends", "env why"},
		{"top-level show synonym", []string{"--json", "show", "main#hello#1.0.0"}, "show", "env info"},
		{"top-level rdepends synonym", []string{"--json", "rdepends", "hello#1.0.0"}, "rdepends", "env why"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCaptureBoth(t, tc.argv)
			if code != 0 {
				t.Fatalf("%v exit code = %d, want 0 (stderr=%q)", tc.argv, code, stderr)
			}
			want := "deprecated form \"" + tc.wantForm + "\": use \"" + tc.wantCanon + "\" instead"
			if !strings.Contains(stderr, want) {
				t.Fatalf("%v stderr missing %q; got %q", tc.argv, want, stderr)
			}
			if n := strings.Count(stderr, "deprecated form \""); n != 1 {
				t.Fatalf("%v warned %d times, want exactly once: %q", tc.argv, n, stderr)
			}
			if strings.Contains(stdout, "deprecated") {
				t.Fatalf("%v stdout polluted by warning: %q", tc.argv, stdout)
			}
		})
	}

	// Canonical env info/env why stay silent.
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
