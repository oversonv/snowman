package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
