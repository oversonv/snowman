package cli

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
)

func TestConfirmProfileRemovalIO(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	cases := []struct {
		name        string
		opts        app.ExecutionOptions
		input       string
		interactive bool
		wantErr     bool
		wantPrompt  bool
		wantHint    string
	}{
		{name: "confirm y", input: "y\n", interactive: true, wantPrompt: true},
		{name: "confirm Y", input: "Y\n", interactive: true, wantPrompt: true},
		{name: "confirm yes", input: "yes\n", interactive: true, wantPrompt: true},
		{name: "confirm YES", input: "YES\n", interactive: true, wantPrompt: true},
		{name: "confirm y without newline", input: "y", interactive: true, wantPrompt: true},
		{name: "reject n", input: "n\n", interactive: true, wantErr: true, wantPrompt: true},
		{name: "reject other", input: "maybe\n", interactive: true, wantErr: true, wantPrompt: true},
		{name: "empty input cancels", input: "\n", interactive: true, wantErr: true, wantPrompt: true},
		{name: "eof cancels", input: "", interactive: true, wantErr: true, wantPrompt: true},
		{name: "non-terminal without yes errors", interactive: false, wantErr: true, wantHint: "non-interactive"},
		{name: "non-terminal with yes skips prompt", opts: app.ExecutionOptions{Yes: true}, interactive: false},
		{name: "terminal with yes skips prompt", opts: app.ExecutionOptions{Yes: true}, interactive: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := confirmProfileRemovalIO(tc.opts, strings.NewReader(tc.input), &out, tc.interactive)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if !isApplicationError(err, "operation_cancelled") {
					t.Fatalf("expected operation_cancelled error, got %v", err)
				}
				if tc.wantHint != "" && !strings.Contains(err.Error(), tc.wantHint) {
					t.Fatalf("expected error containing %q, got %q", tc.wantHint, err.Error())
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantPrompt {
				if !strings.Contains(out.String(), "Confirm profile deletion? y/N:") {
					t.Fatalf("expected y/N prompt, got %q", out.String())
				}
			} else if out.Len() != 0 {
				t.Fatalf("expected no prompt, got %q", out.String())
			}
		})
	}
}

func TestProfilesRemoveNonTerminal(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPaths(t)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	filename, err := config.ProfileFilename("work")
	if err != nil {
		t.Fatalf("resolve profile filename: %v", err)
	}
	profilePath, err := config.ProfilePath(paths, filename)
	if err != nil {
		t.Fatalf("resolve profile path: %v", err)
	}

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles", "remove", "work"})
	})
	if code == 0 {
		t.Fatalf("expected non-zero exit code without -y in non-terminal mode")
	}
	if !strings.Contains(stderr, "run with -y to confirm") {
		t.Fatalf("expected hint in stderr, got:\n%s", stderr)
	}
	if _, statErr := os.Stat(profilePath); statErr != nil {
		t.Fatalf("expected profile %s to still exist after refused removal: %v", profilePath, statErr)
	}

	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles", "remove", "-y", "work"})
	})
	if code != 0 {
		t.Fatalf("expected zero exit code with -y, got %d; stderr:\n%s", code, stderr)
	}
	if _, statErr := os.Stat(profilePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected profile %s to be removed with -y, statErr=%v", profilePath, statErr)
	}
}
