package cli

import (
	"context"
	"os"
	"strings"
	"testing"
)

// channel list human output: compact two lines per channel —
// "Name: <name>" / "Repo: <url>" (truecolor label, bright value,
// single space, column zero, no blank lines). Keyring is
// available via --json. Plain text is asserted with NO_COLOR (same
// pattern as the search render test), which exercises
// dispatchChannelCommand without a JSON run.
func TestChannelListHumanOutput(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	settings := Settings{Channels: []Channel{
		{Name: "spkg", URL: "https://oversonv.github.io/snowpkg", Keyring: "/data/data/com.termux/files/usr/share/snowman/snowpkg.gpg"},
	}}
	code, out := captureOutputFile(t, &os.Stdout, func() int {
		return dispatchChannelCommandWithFlags(context.Background(), "channel list", nil, settings, AppPaths{}, "", "", false, false, false)
	})
	if code != 0 {
		t.Fatalf("channel list exit = %d", code)
	}
	want := "Name: spkg\n" +
		"Repo: https://oversonv.github.io/snowpkg\n"
	if out != want {
		t.Fatalf("channel list output = %q, want %q", out, want)
	}

	// A channel without a keyring renders the same compact form;
	// Keyring lines never appear in human output.
	settings.Channels = []Channel{
		{Name: "mine", URL: "https://example.org/repo"},
	}
	_, out = captureOutputFile(t, &os.Stdout, func() int {
		return dispatchChannelCommandWithFlags(context.Background(), "channel list", nil, settings, AppPaths{}, "", "", false, false, false)
	})
	want = "Name: mine\nRepo: https://example.org/repo\n"
	if out != want {
		t.Fatalf("keyring-less channel list output = %q, want %q", out, want)
	}
	if strings.Contains(out, "Keyring") {
		t.Fatalf("output must omit Keyring line: %q", out)
	}
}
