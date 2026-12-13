package app

import (
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

// A fresh install has no data root yet; a dry-run store GC must be a
// successful no-op instead of failing to list a missing profiles directory.
func TestCollectStoreGCDryRunOnFreshInstall(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	report, err := CollectStoreGC(paths, store.EmptyDatabase(), true)
	if err != nil {
		t.Fatalf("CollectStoreGC on fresh install: %v", err)
	}
	if report.RemovedItems != 0 || report.ReclaimedBytes != 0 || !report.DryRun {
		t.Fatalf("unexpected report: %+v", report)
	}
	// The non-dry-run variant must also tolerate the missing tree.
	report, err = CollectStoreGC(paths, domain.Database{}, false)
	if err != nil {
		t.Fatalf("CollectStoreGC (apply) on fresh install: %v", err)
	}
	if report.RemovedItems != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
}
