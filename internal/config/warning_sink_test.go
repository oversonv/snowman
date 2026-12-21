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
	if !strings.Contains(warning, "Warning: post-restore probe\n") {
		t.Fatalf("default stderr sink not restored: %q", warning)
	}
}

// QUAL-11 police V1: restores must be safe out of order and idempotent.
// Installs form a stack; each restore removes only its own entry.
// Sequence pinned here: install A, install B, restoreA() (out of order)
// leaves B current; restoreA() again is a no-op; restoreB() then
// returns to the default stderr writer (A already removed, so none of
// the stale-sink leak the old unconditional assignment allowed);
// restoreB() again is a no-op.
func TestWarningSinkOutOfOrderAndDoubleRestore(t *testing.T) {
	var aMsgs, bMsgs []string
	restoreA := SetWarningSink(func(message string) { aMsgs = append(aMsgs, message) })
	restoreB := SetWarningSink(func(message string) { bMsgs = append(bMsgs, message) })
	// LIFO cleanup on any early failure path below.
	defer restoreB()
	defer restoreA()

	// Out-of-order restore: A goes away, B must stay current.
	restoreA()
	ReportWarning("out-of-order probe")
	if len(aMsgs) != 0 {
		t.Fatalf("restored sink A still received warnings: %q", aMsgs)
	}
	if len(bMsgs) != 1 || bMsgs[0] != "out-of-order probe" {
		t.Fatalf("sink B should still be current after out-of-order restoreA: %q", bMsgs)
	}

	// Double restore of A is a no-op.
	restoreA()
	ReportWarning("double-restore probe")
	if len(bMsgs) != 2 {
		t.Fatalf("double restoreA disturbed sink B: a=%q b=%q", aMsgs, bMsgs)
	}

	// Restoring B now returns to the default (A already removed).
	restoreB()
	warning, err := captureStderr(t, func() error {
		ReportWarning("post-out-of-order probe")
		return nil
	})
	if err != nil {
		t.Fatalf("post-restoreB ReportWarning: %v", err)
	}
	if !strings.Contains(warning, "Warning: post-out-of-order probe\n") {
		t.Fatalf("expected default stderr writer after restoreB, got stderr=%q a=%q b=%q", warning, aMsgs, bMsgs)
	}
	if len(aMsgs) != 0 || len(bMsgs) != 2 {
		t.Fatalf("stale sink received a warning after restoreB: a=%q b=%q", aMsgs, bMsgs)
	}

	// Double restore of B is a no-op (still default).
	restoreB()
	warning, err = captureStderr(t, func() error {
		ReportWarning("double-restore-b probe")
		return nil
	})
	if err != nil {
		t.Fatalf("double restoreB ReportWarning: %v", err)
	}
	if !strings.Contains(warning, "Warning: double-restore-b probe\n") {
		t.Fatalf("expected default stderr writer after double restoreB, got %q", warning)
	}
}
