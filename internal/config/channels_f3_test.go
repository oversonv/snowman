package config

import (
	"strings"
	"testing"

	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
)

func testChannelPaths(t *testing.T) platform.AppPaths {
	t.Helper()
	return platform.PathsForHome(t.TempDir())
}

func TestChannelRemoveRejectsDefaultChannels(t *testing.T) {
	paths := testChannelPaths(t)
	defaults := settingsformat.DefaultSettings().Channels
	if len(defaults) == 0 {
		t.Skip("no default channels on this platform")
	}
	name := defaults[0].Name
	for _, force := range []bool{false, true} {
		_, err := ChannelRemoveManyWithOptions(paths, []string{name}, force, false)
		if err == nil {
			t.Fatalf("ChannelRemoveManyWithOptions(%q, force=%v) succeeded, want error", name, force)
		}
		appErr, ok := apperrors.As(err)
		if !ok || appErr.Code != apperrors.CodeInvalidArgs || !strings.Contains(appErr.Detail, "default channel") {
			t.Fatalf("unexpected error for %q (force=%v): %v", name, force, err)
		}
	}
	// Case-insensitive match.
	if _, err := ChannelRemoveManyWithOptions(paths, []string{strings.ToUpper(name)}, false, true); err == nil {
		t.Fatalf("ChannelRemoveManyWithOptions(%q) dry-run succeeded, want error", strings.ToUpper(name))
	}
}

func TestChannelInstallWithSuite(t *testing.T) {
	paths := testChannelPaths(t)
	added, _, err := ChannelInstallManyWithSuiteForceDryRun(paths, []string{"https://archive.ubuntu.com/ubuntu"}, "", "ubuntu", "apt", "noble", false, false)
	if err != nil {
		t.Fatalf("ChannelInstallManyWithSuiteForceDryRun: %v", err)
	}
	if len(added) != 1 || added[0].Distribution != "noble" {
		t.Fatalf("added = %#v, want distribution noble", added)
	}
	settings, err := LoadSettingsWithOptions(paths, true)
	if err != nil {
		t.Fatalf("LoadSettingsWithOptions: %v", err)
	}
	found := false
	for _, ch := range settings.Channels {
		if ch.Name == "ubuntu" {
			found = true
			if ch.Distribution != "noble" {
				t.Fatalf("loaded ubuntu distribution = %q, want noble", ch.Distribution)
			}
		}
	}
	if !found {
		t.Fatalf("ubuntu channel not found in %#v", settings.Channels)
	}

	if _, _, err := ChannelInstallManyWithSuiteForceDryRun(paths, []string{"https://archive.ubuntu.com/ubuntu"}, "", "ubuntu2", "apt", "bad suite", false, true); err == nil {
		t.Fatal("invalid suite accepted, want error")
	}
}
