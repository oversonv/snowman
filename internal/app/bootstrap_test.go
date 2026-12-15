package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

func bootstrapTestPaths(t *testing.T) platform.AppPaths {
	t.Helper()
	return platform.PathsForPlatform(t.TempDir(), "linux", "")
}

func TestBootstrapReadOnlyDoesNotLock(t *testing.T) {
	paths := bootstrapTestPaths(t)
	result, err := Bootstrap(context.Background(), paths, BootstrapOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only Bootstrap: %v", err)
	}
	if result.Unlock != nil {
		t.Fatal("read-only Bootstrap returned an unlock function")
	}
	if _, statErr := os.Stat(paths.Lock); !os.IsNotExist(statErr) {
		t.Fatalf("read-only Bootstrap created a lock file: stat err=%v", statErr)
	}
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
