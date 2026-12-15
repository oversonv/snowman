package apt

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

func appErrorCode(err error) string {
	if appErr, ok := apperrors.As(err); ok {
		return appErr.Code
	}
	return ""
}

// trickleServer writes one byte, flushes, then blocks until the client
// goes away (or the test releases it): the P1-1 stalled-reader shape.
func trickleServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("x"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	return server
}

func TestFetchBytesLimitedTrickleTimesOutBounded(t *testing.T) {
	disableFetchRetryDelay(t)
	orig := indexFetchTimeout
	indexFetchTimeout = 200 * time.Millisecond
	t.Cleanup(func() { indexFetchTimeout = orig })
	server := trickleServer(t)

	start := time.Now()
	_, err := FetchBytesLimited(context.Background(), server.URL+"/Packages.gz", 1<<20)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("trickling metadata fetch must fail")
	}
	if elapsed > 3*indexFetchTimeout {
		t.Fatalf("trickle fetch took %s, want < %s (3x bound)", elapsed, 3*indexFetchTimeout)
	}
}

func TestFetchToFileIdleTimeoutBounded(t *testing.T) {
	orig := packageIdleTimeout
	packageIdleTimeout = 200 * time.Millisecond
	t.Cleanup(func() { packageIdleTimeout = orig })
	server := trickleServer(t)

	start := time.Now()
	_, err := fetchOnceToFile(context.Background(), repositoryHTTPClient, server.URL+"/pkg.deb", 1<<20, nil)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "idle timeout") {
		t.Fatalf("idle-stalled download error = %v, want idle timeout", err)
	}
	if elapsed > 3*packageIdleTimeout {
		t.Fatalf("idle download took %s, want < %s (3x bound)", elapsed, 3*packageIdleTimeout)
	}
}

// Per-channel budget: a dead (trickling) first channel must not stall
// the lookup; the good second channel's entry is found, bounded.
func TestChannelLoadBudgetBoundsDeadChannel(t *testing.T) {
	disableFetchRetryDelay(t)
	orig := channelLoadTimeout
	channelLoadTimeout = 400 * time.Millisecond
	t.Cleanup(func() { channelLoadTimeout = orig })

	dead := trickleServer(t)
	packages := []string{
		"Package: demo\nVersion: 1.0-1\nArchitecture: aarch64\nFilename: pool/main/d/demo/demo_1.0-1_aarch64.deb\nSize: 800\nSHA256: " + strings.Repeat("a", 64) + "\n",
	}
	good := testAPTRepository(t, "aarch64", packages)
	defer good.Close()

	settings := domain.Settings{Channels: []domain.Channel{
		{Name: "termux", URL: dead.URL, Distribution: "stable", Component: "main", Architecture: "aarch64"},
		{Name: "termux", URL: good.URL + "/apt/termux-main", Distribution: "stable", Component: "main", Architecture: "aarch64"},
	}}
	cache := map[string]domain.RepositoryIndex{}
	start := time.Now()
	_, _, ver, entry, err := FindRepositoryVersionCached(context.Background(), settings, "demo", "latest", "", CacheOptions{}, cache)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("lookup past dead channel: %v", err)
	}
	if ver != "1.0-1" || entry.File == "" {
		t.Fatalf("good-channel result = %q %#v, want demo 1.0-1", ver, entry)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("lookup took %s; dead channel was not bounded by the channel budget", elapsed)
	}
}

// P1-4: an over-cap cache file is a clean io_error miss, never a panic
// or a silent truncation into a partial decode.
func TestDiskCacheOversizedFileIsMiss(t *testing.T) {
	orig := maxRepositoryCacheFileBytes
	maxRepositoryCacheFileBytes = 1024
	t.Cleanup(func() { maxRepositoryCacheFileBytes = orig })

	cacheDir := t.TempDir()
	channel := domain.Channel{Name: "termux", URL: "http://127.0.0.1:1/apt", Distribution: "stable", Component: "main", Architecture: "aarch64"}
	path := repositoryDiskCachePath(cacheDir, channel)
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 4096)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCappedCacheFile(path, maxRepositoryCacheFileBytes); appErrorCode(err) != "io_error" {
		t.Fatalf("over-cap read error = %v, want io_error AppError", err)
	}
	if _, ok := LoadRepositoryIndexFromDiskCache(cacheDir, channel); ok {
		t.Fatal("over-cap cache file must be a miss")
	}
}

// P1-4 snowpkg: first load fetches and caches; second load within TTL
// hits without a fetch; a tampered cached signature errors; an expired
// entry refetches; ForceRefresh refetches.
func TestSnowpkgDiskCacheLifecycle(t *testing.T) {
	raw, err := json.Marshal(snowpkgIndex{Format: 2, Channel: "snowpkg", Packages: []snowpkgEntry{snowpkgEntryFor(platform.GOARCH)}})
	if err != nil {
		t.Fatal(err)
	}
	sig := signAPTTestRelease(t, raw)
	t.Setenv("SNOWMAN_KEYRING_SNOWPKG", aptTestKeyring)
	var indexHits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			atomic.AddInt32(&indexHits, 1)
			_, _ = w.Write(raw)
		case "/index.json.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	channel := domain.Channel{Name: "snowpkg", URL: server.URL, Format: "spkg"}
	cacheDir := t.TempDir()
	opts := CacheOptions{CacheDir: cacheDir}

	idx, err := LoadSnowpkgIndexWithOptions(context.Background(), channel, opts)
	if err != nil {
		t.Fatalf("first snowpkg load: %v", err)
	}
	if _, ok := idx.Packages["foo"]; !ok {
		t.Fatal("first load missing foo")
	}
	if got := atomic.LoadInt32(&indexHits); got != 1 {
		t.Fatalf("index fetches after first load = %d, want 1", got)
	}

	if _, err := LoadSnowpkgIndexWithOptions(context.Background(), channel, opts); err != nil {
		t.Fatalf("cached snowpkg load: %v", err)
	}
	if got := atomic.LoadInt32(&indexHits); got != 1 {
		t.Fatalf("index fetches after cached load = %d, want 1 (no refetch within TTL)", got)
	}

	// Tamper with the cached signature bytes: re-verification must fail
	// loudly before any parsing/trust.
	cachePath := snowpkgDiskCachePath(cacheDir, channel)
	payload, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var doc cachedSnowpkgIndex
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatal(err)
	}
	genuine := doc
	doc.SigBytes = []byte("tampered signature bytes")
	tampered, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnowpkgIndexWithOptions(context.Background(), channel, opts); appErrorCode(err) != "repository_signature" {
		t.Fatalf("tampered-cache load error = %v, want repository_signature AppError", err)
	}
	if got := atomic.LoadInt32(&indexHits); got != 1 {
		t.Fatalf("index fetches after tamper = %d, want 1 (no trusting refetch)", got)
	}

	// Expire the genuine entry: next load refetches.
	genuine.FetchedAtUnix = time.Now().Add(-16 * time.Minute).Unix()
	expired, err := json.Marshal(genuine)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, expired, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnowpkgIndexWithOptions(context.Background(), channel, opts); err != nil {
		t.Fatalf("expired-cache snowpkg load: %v", err)
	}
	if got := atomic.LoadInt32(&indexHits); got != 2 {
		t.Fatalf("index fetches after expiry = %d, want 2 (refetch)", got)
	}

	// ForceRefresh mirrors the APT refresh semantics: network fetch.
	if _, err := LoadSnowpkgIndexWithOptions(context.Background(), channel, CacheOptions{CacheDir: cacheDir, ForceRefresh: true}); err != nil {
		t.Fatalf("force-refresh snowpkg load: %v", err)
	}
	if got := atomic.LoadInt32(&indexHits); got != 3 {
		t.Fatalf("index fetches after ForceRefresh = %d, want 3", got)
	}
}
