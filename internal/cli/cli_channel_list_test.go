package cli

import (
	"context"
	"os"
	"strings"
	"testing"
)

// channel list human output follows the info/search demo style: blue
// "<Name> channel:" heading per channel, then "Label: value" field
// lines (blue label, bright value, single space, column zero, no blank
// lines). Format appears only for spkg; Keyring only when set. Plain
// text is asserted with NO_COLOR (same pattern as the search render
// test), which exercises dispatchChannelCommand without a JSON run.
func TestChannelListHumanOutput(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	settings := Settings{Channels: []Channel{
		{Name: "termux", URL: "https://packages-cf.termux.dev/apt/termux-main", Keyring: "/data/data/com.termux/files/usr/share/termux-keyring"},
		{Name: "snowpkg", URL: "https://oversonv.github.io/snowpkg", Format: "spkg", Keyring: "/data/data/com.termux/files/usr/share/snowman/snowpkg.gpg"},
	}}
	code, out := captureOutputFile(t, &os.Stdout, func() int {
		return dispatchChannelCommand(context.Background(), "channel list", nil, settings, AppPaths{}, "", "", "", false)
	})
	if code != 0 {
		t.Fatalf("channel list exit = %d", code)
	}
	want := "Termux channel:\n" +
		"URL: https://packages-cf.termux.dev/apt/termux-main\n" +
		"Keyring: /data/data/com.termux/files/usr/share/termux-keyring\n" +
		"Snowpkg channel:\n" +
		"URL: https://oversonv.github.io/snowpkg\n" +
		"Format: spkg\n" +
		"Keyring: /data/data/com.termux/files/usr/share/snowman/snowpkg.gpg\n"
	if out != want {
		t.Fatalf("channel list output = %q, want %q", out, want)
	}

	// A channel without a keyring omits the Keyring line entirely, and
	// an apt channel omits the Format line.
	settings.Channels = []Channel{
		{Name: "mine", URL: "https://example.org/repo"},
	}
	_, out = captureOutputFile(t, &os.Stdout, func() int {
		return dispatchChannelCommand(context.Background(), "channel list", nil, settings, AppPaths{}, "", "", "", false)
	})
	want = "Mine channel:\nURL: https://example.org/repo\n"
	if out != want {
		t.Fatalf("keyring-less channel list output = %q, want %q", out, want)
	}
	if strings.Contains(out, "Keyring") || strings.Contains(out, "Format") {
		t.Fatalf("output must omit Keyring/Format lines: %q", out)
	}
}
