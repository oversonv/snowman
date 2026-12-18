package cli

import (
	"context"
	"os"
	"strings"
	"testing"
)

// channel list human output: compact two lines per channel —
// "Name: <name>" / "Repo: <url>" (truecolor label, bright value,
// single space, column zero, no blank lines). Format/Keyring are
// available via --json. Plain text is asserted with NO_COLOR (same
// pattern as the search render test), which exercises
// dispatchChannelCommand without a JSON run.
func TestChannelListHumanOutput(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	settings := Settings{Channels: []Channel{
		{Name: "termux", URL: "https://packages-cf.termux.dev/apt/termux-main", Keyring: "/data/data/com.termux/files/usr/share/termux-keyring"},
		{Name: "spkg", URL: "https://oversonv.github.io/snowpkg", Format: "spkg", Keyring: "/data/data/com.termux/files/usr/share/snowman/snowpkg.gpg"},
	}}
	code, out := captureOutputFile(t, &os.Stdout, func() int {
		return dispatchChannelCommand(context.Background(), "channel list", nil, settings, AppPaths{}, "", "", "", false)
	})
	if code != 0 {
		t.Fatalf("channel list exit = %d", code)
	}
	want := "Name: termux\n" +
		"Repo: https://packages-cf.termux.dev/apt/termux-main\n" +
		"Name: spkg\n" +
		"Repo: https://oversonv.github.io/snowpkg\n"
	if out != want {
		t.Fatalf("channel list output = %q, want %q", out, want)
	}

	// A channel without a keyring renders the same compact form;
	// Keyring/Format lines never appear in human output.
	settings.Channels = []Channel{
		{Name: "mine", URL: "https://example.org/repo"},
	}
	_, out = captureOutputFile(t, &os.Stdout, func() int {
		return dispatchChannelCommand(context.Background(), "channel list", nil, settings, AppPaths{}, "", "", "", false)
	})
	want = "Name: mine\nRepo: https://example.org/repo\n"
	if out != want {
		t.Fatalf("keyring-less channel list output = %q, want %q", out, want)
	}
	if strings.Contains(out, "Keyring") || strings.Contains(out, "Format") {
		t.Fatalf("output must omit Keyring/Format lines: %q", out)
	}
}
