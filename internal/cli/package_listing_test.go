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
