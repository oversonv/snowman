package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

func TestDownloadBytesRejectsRedirectToPlainHTTP(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/target", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("payload"))
	})
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	_, err := downloadBytes(context.Background(), srv.URL+"/redir", 1<<20)
	if err == nil {
		t.Fatal("downloadBytes followed a redirect to plain http / non-allowlisted host; want error")
	}
	appErr, ok := apperrors.As(err)
	if !ok || appErr.Code != "redirect_rejected" {
		t.Fatalf("redirect error = %#v, want redirect_rejected", appErr)
	}
	if appErr.Detail != "GitHub redirected the request to an unexpected address" {
		t.Fatalf("detail = %q", appErr.Detail)
	}
	if strings.Contains(appErr.Detail, "127.0.0.1") {
		t.Fatalf("detail %q echoes redirect target host", appErr.Detail)
	}
}

func TestGitHubRedirectPolicy(t *testing.T) {
	via := []*http.Request{{URL: mustURL("https://github.com/oversonv/snowman/releases/download/v1.0.0/x")}}
	cases := []struct {
		url string
		ok  bool
	}{
		{"https://objects.githubusercontent.com/abc", true},
		{"https://release-assets.githubusercontent.com/abc", true},
		{"https://github.com/other", true},
		{"http://objects.githubusercontent.com/abc", false},
		{"https://example.com/abc", false},
		{"https://github.com.evil.example/abc", false},
		{"https://release-assets.githubusercontent.com.evil.example/abc", false},
		{"https://user@objects.githubusercontent.com/abc", false},
	}
	for _, tc := range cases {
		req := &http.Request{URL: mustURL(tc.url)}
		err := githubRedirectPolicy(req, via)
		if tc.ok && err != nil {
			t.Errorf("%s: unexpectedly rejected: %v", tc.url, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: unexpectedly accepted", tc.url)
		}
		if !tc.ok && err != nil && !errors.Is(err, errRedirectRejected) {
			t.Errorf("%s: rejection does not wrap errRedirectRejected: %v", tc.url, err)
		}
	}
	// The too-many-redirects branch also wraps the sentinel (A23).
	longVia := make([]*http.Request, 10)
	for i := range longVia {
		longVia[i] = &http.Request{URL: mustURL("https://github.com/x")}
	}
	if err := githubRedirectPolicy(&http.Request{URL: mustURL("https://github.com/x")}, longVia); !errors.Is(err, errRedirectRejected) {
		t.Errorf("too-many-redirects branch = %v, want errRedirectRejected wrap", err)
	}
}

func TestSafeHTTPErrorTextStripsSignedURL(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "https://release-assets.githubusercontent.com/x?sig=SECRETJWT", Err: errors.New("connection aborted")}
	got := safeHTTPErrorText(err)
	if got != "connection aborted" || strings.Contains(got, "SECRET") || strings.Contains(got, "http") {
		t.Fatalf("safeHTTPErrorText = %q, want bare cause without signed URL", got)
	}
}

func TestValidateReleaseTag(t *testing.T) {
	valid := []string{"v1.3.12", "v0.0.1", "v1.2.3-beta.1", "v1.2.3+build"}
	for _, tag := range valid {
		if err := validateReleaseTag(tag); err != nil {
			t.Errorf("%q unexpectedly rejected: %v", tag, err)
		}
	}
	invalid := []string{"", "1.2.3", "v1/../../evil", "v1.2", "v1.2.3/x", "v1.2.3?x=1", "v1.2.3-beta_x", "latest", "v1.2.3\nx"}
	for _, tag := range invalid {
		err := validateReleaseTag(tag)
		if err == nil {
			t.Errorf("%q unexpectedly accepted", tag)
			continue
		}
		appErr, ok := apperrors.As(err)
		if !ok || appErr.Code != "invalid_json" {
			t.Errorf("%q: error = %#v, want invalid_json", tag, appErr)
		}
		// The exact-template assertion below proves the rejected tag is
		// never echoed (a plain Contains check false-positives on the
		// English word "latest" in the template for tag "latest").
		if tag != "" && tag != "latest" && strings.Contains(appErr.Detail, tag) {
			t.Errorf("%q: detail %q echoes the rejected tag", tag, appErr.Detail)
		}
		if appErr.Detail != "The latest release tag was not in the expected format" {
			t.Errorf("%q: detail = %q", tag, appErr.Detail)
		}
	}
}

func TestIsUpdateAvailable(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"1.3.13", "1.3.12", true},
		{"1.3.12", "1.3.12", false},
		{"1.3.11", "1.3.12", false}, // INT-15 bonus: no downgrade loop
		{"2.0.0", "1.3.12", true},
	}
	for _, tc := range cases {
		if got := isUpdateAvailable(tc.latest, tc.current); got != tc.want {
			t.Errorf("isUpdateAvailable(%q,%q)=%v want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func codeAndDetail(t *testing.T, err error) (string, string) {
	t.Helper()
	appErr, ok := apperrors.As(err)
	if !ok {
		t.Fatalf("error %v is not an AppError", err)
	}
	return appErr.Code, appErr.Detail
}

func statusServer(status int, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

// TestDownloadBytesRefusedClosedPort (A15/A27): real refused connection ->
// network_error with refused detail and preserved cause; same-category
// coherence (network headline, no file-IO headline).
func TestDownloadBytesRefusedClosedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	_, err = downloadBytes(context.Background(), "http://"+addr+"/snowman-linux-arm64", 1<<20)
	if err == nil {
		t.Fatal("download from closed port unexpectedly succeeded")
	}
	code, detail := codeAndDetail(t, err)
	if code != "network_error" {
		t.Fatalf("code = %q, want network_error (err=%v)", code, err)
	}
	if !strings.HasSuffix(detail, "was refused") {
		t.Fatalf("detail = %q, want refused suffix", detail)
	}
	if strings.Contains(err.Error(), "files or directories") || strings.Contains(detail, "dial tcp") {
		t.Fatalf("coherence violation: %q", err.Error())
	}
	appErr, _ := apperrors.As(err)
	if appErr.Cause == nil {
		t.Fatal("transport error must preserve cause (A27)")
	}
}

func TestDownloadBytesStatusCodes(t *testing.T) {
	cases := []struct {
		name, code, detail string
		status             int
	}{
		{"404", "not_found", "HTTP 404 for snowman-linux-arm64", 404},
		{"500", "http_error", "HTTP 500 for snowman-linux-arm64", 500},
		{"429", "http_error", "HTTP 429 for snowman-linux-arm64", 429},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(tc.status, "nope")
			defer srv.Close()
			_, err := downloadBytes(context.Background(), srv.URL+"/snowman-linux-arm64", 1<<20)
			if err == nil {
				t.Fatal("unexpected success")
			}
			code, detail := codeAndDetail(t, err)
			if code != tc.code || detail != tc.detail {
				t.Fatalf("= (%q, %q), want (%q, %q)", code, detail, tc.code, tc.detail)
			}
		})
	}
}

func TestDownloadBytesExceedsSizeLimit(t *testing.T) {
	srv := statusServer(200, strings.Repeat("x", 1024))
	defer srv.Close()
	_, err := downloadBytes(context.Background(), srv.URL+"/snowman-linux-arm64", 16)
	if err == nil {
		t.Fatal("oversize download unexpectedly succeeded")
	}
	code, detail := codeAndDetail(t, err)
	if code != "io_error" || detail != "Download of snowman-linux-arm64 exceeded the size limit" {
		t.Fatalf("= (%q, %q)", code, detail)
	}
}

func TestExpectedChecksumMissingEntry(t *testing.T) {
	_, err := expectedChecksum([]byte("abc  other\n"), "snowman-linux-arm64")
	if err == nil {
		t.Fatal("unexpected success")
	}
	code, detail := codeAndDetail(t, err)
	if code != "checksum_mismatch" || detail != "SHA256SUMS has no entry for snowman-linux-arm64" {
		t.Fatalf("= (%q, %q)", code, detail)
	}
}

// TestVerifyBinaryChecksum (A20, SG5 seam): mismatch and match at the
// extracted install-gate helper.
func TestVerifyBinaryChecksum(t *testing.T) {
	binary := []byte("fake binary")
	sum := sha256.Sum256(binary)
	sums := []byte(hex.EncodeToString(sum[:]) + "  snowman-linux-arm64\n")
	if err := verifyBinaryChecksum(sums, binary, "snowman-linux-arm64"); err != nil {
		t.Fatalf("matching checksum rejected: %v", err)
	}
	err := verifyBinaryChecksum(sums, []byte("tampered"), "snowman-linux-arm64")
	if err == nil {
		t.Fatal("mismatched checksum accepted")
	}
	code, detail := codeAndDetail(t, err)
	if code != "checksum_mismatch" || detail != "Checksum mismatch for snowman-linux-arm64" {
		t.Fatalf("= (%q, %q)", code, detail)
	}
}

// TestDownloadBytesTimeout (A22/SG3): short-deadline ctx against a blocking
// handler -> timeout code (parent deadline is NOT a cancellation).
func TestDownloadBytesTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := downloadBytes(ctx, srv.URL+"/snowman-linux-arm64", 1<<20)
	if err == nil {
		t.Fatal("unexpected success against blocking handler")
	}
	code, detail := codeAndDetail(t, err)
	if code != "timeout" {
		t.Fatalf("code = %q detail %q, want timeout", code, detail)
	}
	if detail != "No answer from 127.0.0.1 in time" {
		t.Fatalf("detail = %q", detail)
	}
}

// TestDownloadBytesCancelledPassthrough (A14/SG3): context.Canceled stays
// bare (never classified/Wrap) so reportError yields Interrupted/130.
func TestDownloadBytesCancelledPassthrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := downloadBytes(ctx, srv.URL+"/snowman-linux-arm64", 1<<20)
	if err == nil {
		t.Fatal("unexpected success")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if _, ok := apperrors.As(err); ok {
		t.Fatalf("cancelled error must pass through unwrapped, got AppError: %v", err)
	}
}

// TestFetchLatestReleaseTagViaSeam (SG2/A21): fetch-path status, JSON, and
// empty-tag mapping through the selfUpdateAPIBaseURL httptest seam.
func TestFetchLatestReleaseTagViaSeam(t *testing.T) {
	orig := selfUpdateAPIBaseURL
	defer func() { selfUpdateAPIBaseURL = orig }()
	cases := []struct {
		name, body, wantCode, wantDetail string
		status                           int
	}{
		{"Status404", "{}", "not_found", "HTTP 404 from api.github.com", 404},
		{"Status500", "{}", "http_error", "HTTP 500 from api.github.com", 500},
		{"Status429", "{}", "http_error", "HTTP 429 from api.github.com", 429},
		{"BadJSON", "not json", "invalid_json", "Could not read the latest-release info from api.github.com", 200},
		{"EmptyTag", `{"tag_name":""}`, "invalid_json", "Could not read the latest-release info from api.github.com", 200},
		{"WhitespaceTag", `{"tag_name":"  "}`, "invalid_json", "Could not read the latest-release info from api.github.com", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(tc.status, tc.body)
			defer srv.Close()
			selfUpdateAPIBaseURL = srv.URL
			_, err := fetchLatestReleaseTag(context.Background())
			if err == nil {
				t.Fatal("unexpected success")
			}
			code, detail := codeAndDetail(t, err)
			if code != tc.wantCode || detail != tc.wantDetail {
				t.Fatalf("= (%q, %q), want (%q, %q)", code, detail, tc.wantCode, tc.wantDetail)
			}
		})
	}
	t.Run("Valid", func(t *testing.T) {
		srv := statusServer(200, `{"tag_name":"v1.4.0"}`)
		defer srv.Close()
		selfUpdateAPIBaseURL = srv.URL
		tag, err := fetchLatestReleaseTag(context.Background())
		if err != nil || tag != "v1.4.0" {
			t.Fatalf("tag=%q err=%v", tag, err)
		}
	})
}

// TestFetchLatestReleaseTagBadTagViaSeam: bad tag format -> invalid_json,
// rejected tag never echoed in detail.
func TestFetchLatestReleaseTagBadTagViaSeam(t *testing.T) {
	orig := selfUpdateAPIBaseURL
	defer func() { selfUpdateAPIBaseURL = orig }()
	srv := statusServer(200, fmt.Sprintf(`{"tag_name":%q}`, "v1/../../evil"))
	defer srv.Close()
	selfUpdateAPIBaseURL = srv.URL
	_, err := fetchLatestReleaseTag(context.Background())
	if err == nil {
		t.Fatal("unexpected success")
	}
	code, detail := codeAndDetail(t, err)
	if code != "invalid_json" || detail != "The latest release tag was not in the expected format" {
		t.Fatalf("= (%q, %q)", code, detail)
	}
	if strings.Contains(detail, "evil") {
		t.Fatalf("detail echoes rejected tag: %q", detail)
	}
}

// M-1 (PERF-E police) regression: cancelling ctx during the check
// spinner abandons the work goroutine (blocked in the fetch). The
// returned report must be the pre-work snapshot only — Latest/Asset/
// UpdateAvail/InstalledPath zeroed, never read from captures the
// abandoned goroutine may still write — and the return must be prompt.
func TestRunSelfUpdateUICtxCancelReturnsSnapshotReport(t *testing.T) {
	if _, err := selfUpdateAssetName(); err != nil {
		t.Skipf("host platform unsupported: %v", err)
	}
	orig := selfUpdateAPIBaseURL
	defer func() { selfUpdateAPIBaseURL = orig }()
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release // block past the client cancel: work stays abandoned
	}))
	// LIFO: close(release) must run BEFORE srv.Close() (Close waits for
	// the blocked handler).
	defer srv.Close()
	defer close(release)
	selfUpdateAPIBaseURL = srv.URL

	metadata, err := loadMetadata()
	if err != nil {
		t.Fatal(err)
	}
	for _, color := range []bool{true, false} {
		ui, _ := testUI(color)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct {
			report selfUpdateReport
			err    error
		}, 1)
		go func() {
			report, err := runSelfUpdateUI(ctx, true, false, ui)
			done <- struct {
				report selfUpdateReport
				err    error
			}{report: report, err: err}
		}()
		// Reseed a fresh started signal per iteration is unnecessary:
		// the first iteration already proved the fetch blocks; later
		// iterations block on the same handler/release.
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("color=%v: check fetch never started", color)
		}
		cancel()
		select {
		case res := <-done:
			if !errors.Is(res.err, context.Canceled) {
				t.Fatalf("color=%v: err = %v, want context.Canceled", color, res.err)
			}
			want := selfUpdateReport{Current: metadata.Version, CheckedOnly: true}
			if res.report != want {
				t.Fatalf("color=%v: report = %+v, want pre-work snapshot %+v", color, res.report, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("color=%v: runSelfUpdateUI did not return promptly after cancel", color)
		}
	}
}

// TestSelfUpdateAssetNameSupportedHost (A41/SG4): on a supported host the
// asset resolves; the before-fetch ordering itself is code-read verified
// (platform GOOS/GOARCH are consts with no seam).
func TestSelfUpdateAssetNameSupportedHost(t *testing.T) {
	asset, err := selfUpdateAssetName()
	if err != nil {
		t.Skipf("host platform unsupported, asset-name test not applicable: %v", err)
	}
	if !strings.HasPrefix(asset, "snowman-") {
		t.Fatalf("asset = %q", asset)
	}
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
