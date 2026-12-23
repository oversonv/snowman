package cli

import (
	"os"
	"testing"
)

// Package listings are plain `name#version` lines (white when colored);
// no profile wording, no decoration. The empty-state message lives in
// dispatch ("No packages are installed.").
func TestRenderPackageListingPlainNameVersionLines(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	var out string
	code, captured := captureOutputFile(t, &os.Stdout, func() int {
		renderPackageListing([]string{"foo#1.0.0", "bar#2.0 [frozen]"})
		return 0
	})
	_ = code
	out = captured
	want := "foo#1.0.0\nbar#2.0 [frozen]\n"
	if out != want {
		t.Fatalf("listing = %q, want %q", out, want)
	}
}

func TestPackageListingUsesHelpBlueAndBrightVersion(t *testing.T) {
	want := "\033[" + colorUsageHeading + "mfoo\033[0m\033[" + colorUsageBright + "m#1.0.0\033[0m \033[37m[frozen]\033[0m"
	if got := formatPackageListingLine("foo#1.0.0 [frozen]", true); got != want {
		t.Fatalf("colored package listing = %q, want %q", got, want)
	}
	if got := formatPackageListingLine("foo#1.0.0", false); got != "foo#1.0.0" {
		t.Fatalf("plain package listing = %q, want package ref unchanged", got)
	}
}

// env info: aligned fields (no bold in tty mode; plain here), and
// Dependencies/Versions as one item per indented line.
func TestRenderPackageInfoFieldsAndLists(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_, out := captureOutputFile(t, &os.Stdout, func() int {
		renderPackageInfo(PackageInfo{
			Channel:           "termux",
			Name:              "python",
			Version:           "3.15.2",
			Architecture:      "aarch64",
			Size:              1024 * 1024,
			Dependencies:      "libc6 (>= 2.17), libssl3, zlib1g | libz",
			HostDependencies:  []string{"ca-certificates"},
			InstalledVersion:  "3.15.2",
			MaintainerScripts: []string{"postinst", "postrm"},
			AvailableVersions: []string{"3.14.0", "3.15.2"},
			Description:       "Line one.\n\nLine two.",
		})
		return 0
	})
	want := "Package: python\n" +
		"Version: 3.15.2\n" +
		"Channel: termux\n" +
		"Architecture: aarch64\n" +
		"Size: 1.00 MiB\n" +
		"Status: installed (3.15.2)\n" +
		"Depends: libc6 (>= 2.17), libssl3, zlib1g | libz\n" +
		"Maintainer scripts: postinst, postrm (never executed)\n" +
		"Versions: 3.14.0, 3.15.2\n" +
		"Description: Line one.\n" +
		"Line two.\n"
	if out != want {
		t.Fatalf("info = %q\nwant %q", out, want)
	}
}
