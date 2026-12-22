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

func TestChannelInstallSPKGOnly(t *testing.T) {
	paths := testChannelPaths(t)
	added, _, err := ChannelInstallManyWithForceDryRun(paths, []string{"https://example.invalid/snowpkg"}, "", "snowpkg", false, false)
	if err != nil {
		t.Fatalf("SPKG channel install: %v", err)
	}
	if len(added) != 1 || added[0].URL != "https://example.invalid/snowpkg" {
		t.Fatalf("added = %#v, want SPKG channel", added)
	}
}
