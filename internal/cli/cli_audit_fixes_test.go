package cli

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/version"
)

func TestCLIUsageExitCodesForInvalidArgs(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	cases := [][]string{
		{"env", "shellenv", "powershell"},
		{"channel", "install", ""},
		{"channel", "remove", "bad/name"},
		{"profiles", "install", "bad name"},
		{"profiles", "rollback", "default", "abc!"},
		{"profiles", "prune", "default", "0"},
		{"env", "files", "foo#latest"},
		{"env", "why", "a#b#c"},
	}
	for _, argv := range cases {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), argv)
		})
		if code != 2 {
			t.Errorf("%v: exit code = %d, want 2; stderr=%s", argv, code, stderr)
		}
		if !strings.Contains(stderr, "Correction:") {
			t.Errorf("%v: missing usage hint in stderr: %s", argv, stderr)
		}
	}
}

func TestCLIHelpAndVersionContextualFlags(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"env", "--help"})
	})
	if code != 0 || !strings.Contains(stdout, "Usage: snowman env <action> [argument]") {
		t.Fatalf("env --help failed: code=%d stdout=%s", code, stdout)
	}

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--version", "--bogus"})
	})
	if code != 2 || !strings.Contains(stderr, "Unknown flag") {
		t.Fatalf("--version --bogus should fail with unknown flag: code=%d stderr=%s", code, stderr)
	}

	code, stdout = captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--version", "--json"})
	})
	if code != 0 {
		t.Fatalf("--version --json code=%d", code)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("--version --json invalid JSON: %v\nout=%s", err, stdout)
	}
}

func TestBareSystemGroupUsage(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"system"})
	})
	if code != 2 {
		t.Fatalf("snowman system exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "Usage: snowman system <action> [argument]") {
		t.Fatalf("expected system group usage, got: %s", stderr)
	}
}

func TestChannelDisambiguationParsers(t *testing.T) {
	for _, invalid := range []string{"termux", "termux#fastfetch", "a#b#c#d"} {
		if _, _, _, err := version.ParseInstallSpec(invalid); err == nil {
			t.Errorf("expected strict repository specification error for %q", invalid)
		} else if appErr, ok := apperrors.As(err); !ok || appErr.Code != "invalid_env_install_format" {
			t.Errorf("%q error code = %v, want invalid_env_install_format", invalid, err)
		}
	}
	repo, name, ver, err := version.ParseInstallSpec("termux#fastfetch#latest")
	if err != nil || repo != "termux" || name != "fastfetch" || ver != "latest" {
		t.Fatalf("unexpected strict parse: (%q,%q,%q,%v)", repo, name, ver, err)
	}
	for _, invalid := range []string{"termux", "termux#all"} {
		if _, _, err := version.ParseUpdateSpec(invalid); err == nil {
			t.Errorf("expected strict update specification error for %q", invalid)
		}
	}
	uRepo, uName, err := version.ParseUpdateSpec("termux#all#latest")
	if err != nil || uRepo != "termux" || uName != "all" {
		t.Fatalf("unexpected update parse: (%q,%q,%v)", uRepo, uName, err)
	}
}

func TestCrossComponentConsistencyFixes(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	// X-01: completion bad shell returns exit 2
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"completion", "pwsh"})
	})
	if code != 2 || !strings.Contains(stderr, "Correction: run 'snowman help' for usage") {
		t.Fatalf("completion pwsh should exit 2 with hint: code=%d stderr=%s", code, stderr)
	}

	// X-03: invalid --profile returns exit 2 without double wrapping
	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--profile", "bad name", "env", "list"})
	})
	if code != 2 || strings.Contains(stderr, "Snowman configuration or profile is invalid") {
		t.Fatalf("--profile bad name failed: code=%d stderr=%s", code, stderr)
	}

	// X-04: version extra arg -> too_many_args; help --json -> unsupported_output
	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"version", "extra"})
	})
	if code != 2 || !strings.Contains(stderr, "Too many CLI arguments") {
		t.Fatalf("version extra should fail with too_many_args: code=%d stderr=%s", code, stderr)
	}
	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--help", "--json"})
	})
	if code != 2 || !strings.Contains(stderr, "Invalid CLI argument") {
		t.Fatalf("--help --json should fail: code=%d stderr=%s", code, stderr)
	}

	// X-05: -n on read-only command and --installed outside env search
	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"env", "list", "-n"})
	})
	if code != 2 {
		t.Fatalf("env list -n should exit 2: code=%d stderr=%s", code, stderr)
	}
	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"env", "list", "--installed"})
	})
	if code != 2 {
		t.Fatalf("env list --installed should exit 2: code=%d stderr=%s", code, stderr)
	}

	// X-07: formatGroupUsage includes profiles use (the former
	// profiles switch duplicate definition is gone) and doctor->system.
	if !strings.Contains(formatGroupUsage("profiles", false), "profiles use <name>") {
		t.Fatalf("profiles group usage missing profiles use")
	}
	if strings.Contains(formatGroupUsage("profiles", false), "profiles switch") {
		t.Fatalf("profiles group usage still lists removed profiles switch")
	}
	if !strings.Contains(formatGroupUsage("doctor", false), "Usage: snowman system <action> [argument]") {
		t.Fatalf("doctor group usage should map to system")
	}
}
