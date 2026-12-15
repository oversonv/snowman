package config

import (
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/settingsformat"
)

// QUAL-11 pocket 1: config warnings must be capturable via an injected
// sink without swapping the process-global os.Stderr, and restoring the
// sink must return to the default stderr writer byte-for-byte.
func TestWarningSinkCapturesProfileConflictWarning(t *testing.T) {
	paths := duplicateTestPaths(t)
	channels := []domain.Channel{{Name: "main", URL: "https://example.org/repo", Distribution: "stable", Component: "main", Architecture: "amd64"}}
	if err := WriteChannels(paths.Channels, channels); err != nil {
		t.Fatal(err)
	}
	profilePath, err := ProfilePath(paths, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(settingsformat.EncodeProfileTOML([]string{"python#3.14", "python#3.15"})), 0o644); err != nil {
		t.Fatal(err)
	}

	var captured []string
	restore := SetWarningSink(func(message string) { captured = append(captured, message) })
	loaded, loadErr := LoadProfileSettings(paths, "default.toml")
	restore()
	if loadErr != nil {
		t.Fatalf("load with sink: %v", loadErr)
	}
	if len(loaded.Enabled) != 1 || loaded.Enabled[0] != "python#3.15" {
		t.Fatalf("newer enabled version should win: %#v", loaded.Enabled)
	}
	if len(captured) != 1 || !strings.Contains(captured[0], "conflicting versions for python") || !strings.Contains(captured[0], "newer version python#3.15 takes priority") {
		t.Fatalf("sink should capture the conflict warning verbatim: %q", captured)
	}

	// After restore, the default sink writes to stderr again (existing
	// captureStderr-based tests rely on this).
	warning, err := captureStderr(t, func() error {
		ReportWarning("post-restore probe")
		return nil
	})
	if err != nil {
		t.Fatalf("post-restore ReportWarning: %v", err)
	}
	if !strings.Contains(warning, "warning: post-restore probe\n") {
		t.Fatalf("default stderr sink not restored: %q", warning)
	}
}
