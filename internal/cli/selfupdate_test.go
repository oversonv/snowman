package cli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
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

	if _, err := downloadBytes(context.Background(), srv.URL+"/redir", 1<<20); err == nil {
		t.Fatal("downloadBytes followed a redirect to plain http / non-allowlisted host; want error")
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
		if err := validateReleaseTag(tag); err == nil {
			t.Errorf("%q unexpectedly accepted", tag)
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

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}
