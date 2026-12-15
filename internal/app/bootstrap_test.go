package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

func bootstrapTestPaths(t *testing.T) platform.AppPaths {
	t.Helper()
	return platform.PathsForPlatform(t.TempDir(), "linux", "")
}

// BUG-09 supersedes the ARCH-02 no-lock design: read-only bootstrap holds
// a shared lock for the whole command so it cannot observe a mid-commit
// torn multi-file state. It synchronizes on the existing lock file only —
// on a fresh root (no writer has ever locked it) it creates nothing and
// returns no unlock, preserving the read-only-creates-no-state invariant.
func TestBootstrapReadOnlyTakesSharedLock(t *testing.T) {
	paths := bootstrapTestPaths(t)
	fresh, err := Bootstrap(context.Background(), paths, BootstrapOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("fresh read-only Bootstrap: %v", err)
	}
	if fresh.Unlock != nil {
		t.Fatal("fresh-root read-only Bootstrap took a lock that does not exist yet")
	}
	if _, statErr := os.Stat(paths.Lock); !os.IsNotExist(statErr) {
		t.Fatalf("read-only Bootstrap created state on a fresh root: stat err=%v", statErr)
	}
	// A writer creating + releasing the lock file initializes the root.
	writerUnlock, err := platform.AcquirePathsLock(paths)
	if err != nil {
		t.Fatal(err)
	}
	writerUnlock()

	result, err := Bootstrap(context.Background(), paths, BootstrapOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only Bootstrap: %v", err)
	}
	if result.Unlock == nil {
		t.Fatal("read-only Bootstrap returned no unlock (shared lock not held)")
	}
	result.Unlock()
	// After releasing the shared lock a mutating bootstrap must proceed.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	second, err := Bootstrap(ctx, paths, BootstrapOptions{})
	if err != nil {
		t.Fatalf("mutating Bootstrap after shared unlock: %v", err)
	}
	second.Unlock()
}

func TestBootstrapDryRunRejectsPendingTransaction(t *testing.T) {
	paths := bootstrapTestPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.Transaction), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Transaction, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Bootstrap(context.Background(), paths, BootstrapOptions{ReadOnly: true, DryRun: true})
	typed, ok := apperrors.As(err)
	if !ok || typed.Code != "transaction_failed" {
		t.Fatalf("dry-run pending-transaction error = %v, want transaction_failed", err)
	}
}

func TestBootstrapMutatingLocksAndUnlockReleases(t *testing.T) {
	paths := bootstrapTestPaths(t)
	result, err := Bootstrap(context.Background(), paths, BootstrapOptions{})
	if err != nil {
		t.Fatalf("mutating Bootstrap: %v", err)
	}
	if result.Unlock == nil {
		t.Fatal("mutating Bootstrap returned no unlock function")
	}
	result.Unlock()
	// After unlocking, a fresh bootstrap must succeed.
	second, err := Bootstrap(context.Background(), paths, BootstrapOptions{})
	if err != nil {
		t.Fatalf("second mutating Bootstrap after unlock: %v", err)
	}
	second.Unlock()
}

func TestBootstrapMutatingCanceledContextFailsLock(t *testing.T) {
	paths := bootstrapTestPaths(t)
	first, err := Bootstrap(context.Background(), paths, BootstrapOptions{})
	if err != nil {
		t.Fatalf("first Bootstrap: %v", err)
	}
	defer first.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Bootstrap(ctx, paths, BootstrapOptions{})
	typed, ok := apperrors.As(err)
	if !ok || typed.Code != "io_error" {
		t.Fatalf("canceled lock error = %v, want io_error", err)
	}
}

// Post-lock failure (LoadDatabase): lock must be released so a repaired
// second mutating Bootstrap can reacquire immediately. Covers the
// releaseOnFailure branch, which the success-path reacquire test cannot.
func TestBootstrapPostLockLoadFailureReleasesLock(t *testing.T) {
	paths := bootstrapTestPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.Database), 0o755); err != nil {
		t.Fatal(err)
	}
	// Current-schema DB with an unknown field: strict decode fails after
	// the lock is acquired and Recover succeeds (no pending transaction).
	corrupt := []byte(`{"schema_version":5,"unknown_field":true}`)
	if err := os.WriteFile(paths.Database, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Bootstrap(context.Background(), paths, BootstrapOptions{})
	typed, ok := apperrors.As(err)
	if !ok || typed.Code != "invalid_database" {
		t.Fatalf("post-lock LoadDatabase error = %v, want invalid_database", err)
	}
	if err := os.Remove(paths.Database); err != nil {
		t.Fatal(err)
	}
	// Timeout ctx: a leaked lock must fail fast, not hang the suite.
	reacquireCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	second, err := Bootstrap(reacquireCtx, paths, BootstrapOptions{})
	if err != nil {
		t.Fatalf("second mutating Bootstrap after load failure (lock leaked?): %v", err)
	}
	second.Unlock()
}

// Post-lock failure (Recover): a malformed pending-transaction journal
// fails recovery after locking; the lock must be released inline.
func TestBootstrapPostLockRecoverFailureReleasesLock(t *testing.T) {
	paths := bootstrapTestPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.Transaction), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Transaction, []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Bootstrap(context.Background(), paths, BootstrapOptions{})
	typed, ok := apperrors.As(err)
	if !ok || typed.Code != "transaction_failed" {
		t.Fatalf("post-lock Recover error = %v, want transaction_failed", err)
	}
	if err := os.Remove(paths.Transaction); err != nil {
		t.Fatal(err)
	}
	reacquireCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	second, err := Bootstrap(reacquireCtx, paths, BootstrapOptions{})
	if err != nil {
		t.Fatalf("second mutating Bootstrap after recover failure (lock leaked?): %v", err)
	}
	second.Unlock()
}

func TestQueryWrappers(t *testing.T) {
	settings := domain.Settings{Channels: []domain.Channel{{Name: "main", URL: "https://example.org"}}}
	if _, ok := ChannelByName(settings, "main"); !ok {
		t.Fatal("ChannelByName missed configured channel")
	}
	if _, ok := ChannelByName(settings, "missing"); ok {
		t.Fatal("ChannelByName found missing channel")
	}
	db := domain.Database{
		Artifacts: map[string]domain.InstalledPackage{
			"art1": {Name: "demo", Version: "1.0.0"},
		},
		ProfileClosures: map[string]map[string]string{
			"default.toml": {"demo": "art1"},
		},
	}
	if pkg, ok := ResolveInstalledVersion(db, "default.toml", "Demo"); !ok || pkg.Version != "1.0.0" {
		t.Fatalf("ResolveInstalledVersion = %+v, %v", pkg, ok)
	}
}
