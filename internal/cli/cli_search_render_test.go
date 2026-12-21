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
			{Channel: "spkg", Name: "iat", Version: "0.1.7"},
			{Channel: "termux", Name: "ripgrep", Version: "14.1.0", Installed: true},
		})
		return 0
	})
	want := "Termux channel:\npython#3.15.2\nripgrep#14.1.0 [installed]\nSpkg channel:\niat#0.1.7\n"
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

func TestChannelScopedSearchQuery(t *testing.T) {
	settings := Settings{Channels: []Channel{{Name: "termux"}, {Name: "spkg"}}}
	scoped, query, channel, err := channelScopedSearch(settings, "spkg#python")
	if err != nil {
		t.Fatalf("scoped search: %v", err)
	}
	if query != "python" || channel != "spkg" || len(scoped.Channels) != 1 || scoped.Channels[0].Name != "spkg" {
		t.Fatalf("scoped search = channels %v, query %q, selected %q", scoped.Channels, query, channel)
	}

	all, query, channel, err := channelScopedSearch(settings, "python tools")
	if err != nil {
		t.Fatalf("all-channel search: %v", err)
	}
	if query != "python tools" || channel != "" || len(all.Channels) != 2 {
		t.Fatalf("all-channel search = channels %v, query %q, selected %q", all.Channels, query, channel)
	}
	if _, _, _, err := channelScopedSearch(settings, "missing#python"); err == nil {
		t.Fatal("unknown search channel should fail")
	}
}

func TestSearchResultUsesWhitePackageText(t *testing.T) {
	got := formatSearchResultLine(SearchResult{Name: "python", Version: "3.14.11", Installed: true}, true)
	want := "\033[" + colorUsageBright + "mpython#3.14.11\033[0m \033[" + colorUsageGray + "m[installed]\033[0m"
	if got != want {
		t.Fatalf("colored search result = %q, want %q", got, want)
	}
}
