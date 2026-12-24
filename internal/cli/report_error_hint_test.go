package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

// captureReportError runs reportError with stderr captured to a pipe
// (non-tty -> plain rendering) and returns (exit code, stderr text).
func captureReportError(t *testing.T, err error) (int, string) {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	return captureOutputFile(t, &os.Stderr, func() int {
		return reportError(context.Background(), err)
	})
}

// TestReportErrorHints (A28): each hinted code renders error+hint, exit 1.
func TestReportErrorHints(t *testing.T) {
	cases := []struct{ code, headline, hint string }{
		{"network_error", "Could not reach GitHub.", "check your internet connection, then try again"},
		{"timeout", "The request timed out.", "your connection may be slow; try again in a few minutes"},
		{"not_found", "The requested resource was not found.", "check the name and version, or try again later"},
		{"http_error", "The server returned an error.", "wait a few minutes, then try again"},
		{"redirect_rejected", "The update was stopped for safety.", "do not retry on this network; try again on a trusted connection"},
		{"checksum_mismatch", "The downloaded file failed its integrity check.", "the download may have been corrupted; try again"},
		{"invalid_json", "Failed to parse JSON response.", "try again in a few minutes"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			code, stderr := captureReportError(t, appError(tc.code, "detail"))
			want := "Error: " + tc.headline + "\n  Cause: detail\n    Correction: " + tc.hint + "\n"
			if stderr != want {
				t.Fatalf("stderr = %q, want %q", stderr, want)
			}
			if code != 1 {
				t.Fatalf("exit = %d, want 1", code)
			}
		})
	}
}

// TestReportErrorBinaryConflictHint (PROFILE-P3): package-vs-package
// destination collisions (detail "bin/x owned by a#p, b#v") render the
// remove/fix hint; bare-name foreign-file conflicts keep no hint.
func TestReportErrorBinaryConflictHint(t *testing.T) {
	code, stderr := captureReportError(t, appError("binary_conflict", "bin/tool owned by bar#1.0.0, foo#1.0.0"))
	want := "Error: A binary with this name is already owned by another file or package.\n" +
		"  Cause: bin/tool owned by bar#1.0.0, foo#1.0.0\n" +
		"    Correction: remove one of the conflicting packages from the profile, or fix the package that ships the same file\n"
	if stderr != want || code != 1 {
		t.Fatalf("collision stderr = %q code=%d, want %q code=1", stderr, code, want)
	}
	code, stderr = captureReportError(t, appError("binary_conflict", "tool"))
	want = "Error: A binary with this name is already owned by another file or package.\n  Cause: tool\n"
	if stderr != want || code != 1 {
		t.Fatalf("foreign-file stderr = %q code=%d, want %q code=1", stderr, code, want)
	}
}

// TestReportErrorNoHint (A29): unsupported_platform and io_error get no
// hint line, exit 1.
func TestReportErrorNoHint(t *testing.T) {
	cases := []struct{ code, headline string }{
		{"unsupported_platform", "No Snowman build for this system."},
		{"io_error", "Failed to read or write files or directories."},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			code, stderr := captureReportError(t, appError(tc.code, "detail"))
			want := "Error: " + tc.headline + "\n  Cause: detail\n"
			if stderr != want {
				t.Fatalf("stderr = %q, want %q", stderr, want)
			}
			if code != 1 {
				t.Fatalf("exit = %d, want 1", code)
			}
		})
	}
}

// TestReportErrorUsageUnchanged (A30/A32): usage branch precedence, exit 2.
func TestReportErrorUsageUnchanged(t *testing.T) {
	code, stderr := captureReportError(t, appError("missing_args", "detail"))
	if want := "Error: Missing required CLI arguments.\n  Cause: detail\n    Correction: run 'snowman help' for usage\n"; stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	code, stderr = captureReportError(t, appError("invalid_package_spec", "detail"))
	if want := "Error: Package must be specified as [<repo>#]<package>#<concrete-version>.\n  Cause: detail\n    Correction: expected format: [repo#]package#version\n"; stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
}

// TestReportErrorCancelled (A32): context.Canceled -> Interrupted + 130.
func TestReportErrorCancelled(t *testing.T) {
	code, stderr := captureReportError(t, context.Canceled)
	if stderr != "Error: Interrupted.\n" {
		t.Fatalf("stderr = %q, want Interrupted.", stderr)
	}
	if code != 130 {
		t.Fatalf("exit = %d, want 130", code)
	}
	// Wrapped cancel also passes through.
	code, stderr = captureReportError(t, fmt.Errorf("download: %w", context.Canceled))
	if code != 130 || stderr != "Error: Interrupted.\n" {
		t.Fatalf("wrapped cancel = (%d, %q)", code, stderr)
	}
}

// TestJSONSelfUpdateErrorPurity (A33): --json failure keeps stdout empty;
// error+hint go to stderr only; no JSON error envelope. Uses the SG2 seam
// pointed at a closed local port.
func TestJSONSelfUpdateErrorPurity(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	orig := selfUpdateAPIBaseURL
	defer func() { selfUpdateAPIBaseURL = orig }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	selfUpdateAPIBaseURL = "http://" + addr
	code, stdout, stderr := runCaptureBoth(t, []string{"--json", "system", "self-update", "--check"})
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty on --json error", stdout)
	}
	if !strings.Contains(stderr, "Error: Could not reach GitHub.") {
		t.Fatalf("stderr = %q, want network error line", stderr)
	}
	if !strings.Contains(stderr, "Correction: check your internet connection, then try again\n") {
		t.Fatalf("stderr = %q, want hint line", stderr)
	}
	if strings.Contains(stdout+stderr, "\"error\"") {
		t.Fatalf("unexpected JSON error envelope in output: stdout=%q stderr=%q", stdout, stderr)
	}
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
}

// TestOriginalPasteRegression is the category-coherence regression for the
// original paste: a DNS failure during the self-update latest-release
// fetch used to render the io_error FILE headline with a raw dial/lookup
// network detail. Headline and detail must now come from the SAME
// (network) category, with the raw Go text confined to the wrapped cause.
// This test FAILS on the pre-fix base (bf5dfaf) by construction: there
// fetchLatestReleaseTag returned appError("io_error", "...: "+raw dial
// text), so the stderr assertions below (network headline, no
// "files or directories", no "dial tcp", hint present) all fail.
func TestOriginalPasteRegression(t *testing.T) {
	// The original failure, exactly shaped: *url.Error wrapping a
	// *net.OpError/dial wrapping a *net.DNSError for api.github.com.
	raw := &url.Error{Op: "Get", URL: "https://api.github.com/repos/oversonv/snowman/releases/latest",
		Err: &net.OpError{Op: "dial", Err: &net.DNSError{Name: "api.github.com", IsNotFound: true}}}
	if !strings.Contains(raw.Error(), "dial tcp") && !strings.Contains(raw.Error(), "lookup") {
		t.Fatalf("synthetic raw error should look like the original: %v", raw)
	}
	classified := classifiedTransportError(raw, "api.github.com", phaseTransport)
	appErr, ok := apperrors.As(classified)
	if !ok || appErr.Code != "network_error" {
		t.Fatalf("classified = %#v, want network_error", appErr)
	}
	if appErr.Detail != "DNS lookup for api.github.com failed" {
		t.Fatalf("detail = %q", appErr.Detail)
	}
	if appErr.Cause == nil || !errors.Is(classified, raw) {
		t.Fatalf("raw cause not preserved for debug log")
	}
	code, stderr := captureReportError(t, classified)
	want := "Error: Could not reach GitHub.\n" +
		"  Cause: DNS lookup for api.github.com failed\n" +
		"    Correction: check your internet connection, then try again\n"
	if stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	for _, bad := range []string{"files or directories", "dial tcp", "no such host", "latest release request failed"} {
		if strings.Contains(stderr, bad) {
			t.Fatalf("stderr %q contains original-bug remnant %q", stderr, bad)
		}
	}

	// Integration half: the same coherence through the real fetch path
	// (SG2 seam -> closed local port = transport failure on the fetch).
	origBase := selfUpdateAPIBaseURL
	defer func() { selfUpdateAPIBaseURL = origBase }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	selfUpdateAPIBaseURL = "http://" + addr
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, ferr := fetchLatestReleaseTag(ctx)
	if ferr == nil {
		t.Fatal("fetch to closed port unexpectedly succeeded")
	}
	fapp, ok := apperrors.As(ferr)
	if !ok || fapp.Code != "network_error" {
		t.Fatalf("fetch error = %#v, want network_error (category coherence)", fapp)
	}
	code, stderr = captureReportError(t, ferr)
	if !strings.HasPrefix(stderr, "Error: Could not reach GitHub.\n") {
		t.Fatalf("fetch stderr headline is not the network headline: %q", stderr)
	}
	if !strings.Contains(stderr, "Correction: check your internet connection, then try again\n") {
		t.Fatalf("fetch stderr missing network correction: %q", stderr)
	}
	for _, bad := range []string{"files or directories", "dial tcp", "lookup", "Get \"http"} {
		if strings.Contains(stderr, bad) {
			t.Fatalf("fetch stderr %q contains %q", stderr, bad)
		}
	}
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	if fapp.Cause == nil {
		t.Fatalf("fetch transport error must preserve raw cause for debug log (A27)")
	}
}
