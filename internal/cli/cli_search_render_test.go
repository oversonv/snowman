package cli

import (
	"os"
	"testing"
)

// env search human output is grouped by channel: blue heading per
// channel, then bright `name#version` lines (plain when not a tty).
func TestRenderSearchResultsGroupedByChannel(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_, out := captureOutputFile(t, &os.Stdout, func() int {
		renderSearchResults([]SearchResult{
			{Channel: "termux", Name: "python", Version: "3.15.2", Description: "drop me"},
			{Channel: "snowpkg", Name: "iat", Version: "0.1.7"},
			{Channel: "termux", Name: "ripgrep", Version: "14.1.0", Installed: true},
		})
		return 0
	})
	want := "Termux channel:\n  python#3.15.2\n  ripgrep#14.1.0 [installed]\nSnowpkg channel:\n  iat#0.1.7\n"
	if out != want {
		t.Fatalf("search listing = %q, want %q", out, want)
	}

	_, out = captureOutputFile(t, &os.Stdout, func() int {
		renderSearchResults(nil)
		return 0
	})
	if out != "No matching packages found.\n" {
		t.Fatalf("empty search = %q", out)
	}
}
