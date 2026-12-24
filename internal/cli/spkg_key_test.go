package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

func TestHasPinnedPrimaryFingerprint(t *testing.T) {
	valid := []byte("pub:-:255:22:76A4DEFDF813BE35::::::scSC:::::ed25519:::0:\nfpr:::::::::" + spkgKeyFingerprint + ":\n")
	if !hasPinnedPrimaryFingerprint(valid) {
		t.Fatal("expected pinned Snowpkg primary fingerprint to be accepted")
	}
	wrong := []byte("pub:-:255:22:76A4DEFDF813BE35::::::scSC:::::ed25519:::0:\nfpr:::::::::0000000000000000000000000000000000000000:\n")
	if hasPinnedPrimaryFingerprint(wrong) {
		t.Fatal("unexpected fingerprint was accepted")
	}
	multiple := append(append([]byte(nil), valid...), valid...)
	if hasPinnedPrimaryFingerprint(multiple) {
		t.Fatal("keyring with multiple primary keys was accepted")
	}
}

func TestSpkgKeyringPath(t *testing.T) {
	linux, err := spkgKeyringPath("/home/user", "", "linux")
	if err != nil || linux != "/home/user/.local/share/snowman/snowpkg.gpg" {
		t.Fatalf("linux keyring path = %q, %v", linux, err)
	}
	android, err := spkgKeyringPath("/home/user", "/data/data/com.termux/files/usr", "android")
	if err != nil || android != "/data/data/com.termux/files/usr/share/snowman/snowpkg.gpg" {
		t.Fatalf("Android keyring path = %q, %v", android, err)
	}
	if _, err := spkgKeyringPath("/home/user", "", "android"); err == nil || !strings.Contains(err.Error(), "PREFIX") {
		t.Fatalf("Android path without PREFIX error = %v", err)
	}
}

func TestSpkgKeyDownloadNetworkClassification(t *testing.T) {
	// Closed httptest server: connection refused at transport phase.
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	// Live server returning an HTTP error status.
	statusServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer statusServer.Close()

	cases := []struct {
		name string
		url  string
	}{
		{"closed server", closedURL},
		{"invalid url", "://not-a-url"},
		{"http error status", statusServer.URL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := downloadSpkgKeyringFrom(context.Background(), tc.url)
			if err == nil {
				t.Fatal("expected download error")
			}
			appErr, ok := apperrors.As(err)
			if !ok {
				t.Fatalf("error %v is not a coded AppError", err)
			}
			if appErr.Code != "network_error" {
				t.Fatalf("code=%q detail=%q, want network_error", appErr.Code, appErr.Detail)
			}
			if appErr.Headline() == "Failed to read or write files or directories." {
				t.Fatalf("network failure misreported as io_error headline: %v", err)
			}
			// The classifier keeps the underlying cause reachable.
			if tc.name == "closed server" && appErr.Cause == nil {
				t.Fatal("closed-server error lost its underlying cause")
			}
			// spkgKeyUserError must pass network classification through.
			if got := spkgKeyUserError(err); got != err {
				t.Fatalf("spkgKeyUserError(%v) = %v, want passthrough", err, got)
			}
		})
	}
}

func TestSpkgKeyLocalFailureStaysIOError(t *testing.T) {
	// Genuine local failures (read-only target, temp/write errors)
	// arrive uncoded and classify as io_error.
	plain := fmt.Errorf("install Snowpkg keyring: %w", errors.New("permission denied"))
	got := spkgKeyUserError(plain)
	appErr, ok := apperrors.As(got)
	if !ok || appErr.Code != "io_error" {
		t.Fatalf("spkgKeyUserError(plain) = %v (ok=%v), want io_error", got, ok)
	}
	if appErr.Headline() != "Failed to read or write files or directories." {
		t.Fatalf("headline=%q, want io_error headline", appErr.Headline())
	}
	// context.Canceled passes through for the interrupted path.
	if got := spkgKeyUserError(context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("spkgKeyUserError(canceled) = %v, want context.Canceled", got)
	}
}

// Audit D6: spkg-key flows through the generic contract path — its
// definition fields (Mutating/Quiet) are consulted by the standard
// gates instead of a hand-rolled pre-dispatch.
func TestSpkgKeyContractGating(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	definition, ok := cliDefinition("system spkg-key")
	if !ok || !definition.Mutating || !definition.Quiet || definition.JSON || definition.Yes || definition.DryRun {
		t.Fatalf("system spkg-key definition = %#v,%t", definition, ok)
	}
	rejected := []struct {
		argv []string
		want string
	}{
		{[]string{"--json", "spkg-key"}, "--json is unavailable"},
		{[]string{"--dry-run", "system", "spkg-key"}, "--dry-run is unavailable"},
		{[]string{"--quiet", "spkg-key", "extra"}, "Too many CLI arguments"},
	}
	for _, tc := range rejected {
		code, _, stderr := runCaptureBoth(t, tc.argv)
		if code != 2 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v exit=%d stderr=%q want containing %q", tc.argv, code, stderr, tc.want)
		}
	}
	// --yes is harmless-flag warn-continue on spkg-key too: it warns,
	// then the extra argument fails on arity (no network attempted).
	code, _, stderr := runCaptureBoth(t, []string{"--yes", "spkg-key", "extra"})
	if code != 2 || !strings.Contains(stderr, "Flag --yes is not supported for this command") || strings.Contains(stderr, "--yes is unavailable") {
		t.Errorf("--yes spkg-key extra exit=%d stderr=%q want warning + arity refusal", code, stderr)
	}
	// Per-command help lists it with its real flag set.
	code, stdout, _ := runCaptureBoth(t, []string{"help", "system", "spkg-key"})
	if code != 0 || !strings.Contains(stdout, "Usage: snowman system spkg-key") || !strings.Contains(stdout, "-q, --quiet") || strings.Contains(stdout, "--json") {
		t.Fatalf("help system spkg-key exit=%d stdout=%q", code, stdout)
	}
}

// Dispatch smoke through the normal path (bare spelling rewrite):
// a fake gpg that reports the pinned fingerprint makes the existing
// keyring valid, so no download is attempted.
func TestSpkgKeyDispatchSmoke(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	prefix := os.Getenv("PREFIX")
	if prefix == "" {
		t.Skip("sandboxPathsForHome did not set PREFIX")
	}
	gpgDir := filepath.Join(prefix, "bin")
	if err := os.MkdirAll(gpgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\nprintf 'pub:-:255:22:X::::::scSC:::::ed25519:::0:\\nfpr:::::::::" + spkgKeyFingerprint + ":\\n'\n"
	if err := os.WriteFile(filepath.Join(gpgDir, "gpg"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	keyring, err := spkgKeyringPathForHome(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(keyring), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyring, []byte("fake-keyring"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = paths
	code, _, stderr := runCaptureBoth(t, []string{"spkg-key"})
	if code != 0 {
		t.Fatalf("bare spkg-key dispatch exit=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runCaptureBoth(t, []string{"system", "spkg-key"})
	if code != 0 {
		t.Fatalf("system spkg-key dispatch exit=%d stderr=%q", code, stderr)
	}
}

func TestSpkgKeyHelpAndCompletion(t *testing.T) {
	definition, ok := resolveHelpCommand([]string{"spkg-key"})
	if !ok || definition.Name != "system spkg-key" {
		t.Fatalf("help definition = %#v, %t", definition, ok)
	}
	found := false
	for _, command := range cliTopLevelCompletionWords() {
		if command == "spkg-key" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("spkg-key is missing from top-level completion")
	}
}
