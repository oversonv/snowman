package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

// treeHashDigest hashes relative paths, contents, sizes and mtimes of
// the whole data root: any write by a read-only command changes it.
func treeHashDigest(t *testing.T, root string) string {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		paths = append(paths, path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, path := range paths {
		rel, _ := filepath.Rel(root, path)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(h, "%s|%d|%d|", rel, info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			h.Write(data)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func derivedInstallDemo(t *testing.T) platform.AppPaths {
	t.Helper()
	artifact := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho demo\n"))
	server := newTestRepository(t, map[string][]byte{"demo": artifact})
	t.Cleanup(server.Close)
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0"}, "", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	return paths
}

func envListOutput(t *testing.T) (int, string) {
	t.Helper()
	return captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"env", "list"})
	})
}

// Phase 3 end-to-end: freeze survives cache deletion, read-only env
// list performs zero writes, and a corrupt cache rebuilds silently
// into an identical view with flows still working.
func TestDerivedDBDeleteCorruptAndReadOnlyFlows(t *testing.T) {
	paths := derivedInstallDemo(t)

	if code := runCLI(context.Background(), []string{"env", "freeze", "demo#1.0.0"}); code != 0 {
		t.Fatalf("freeze exit %d", code)
	}
	code, before := envListOutput(t)
	if code != 0 || !strings.Contains(before, "demo#1.0.0") {
		t.Fatalf("pre-delete env list code=%d out=%q", code, before)
	}
	dbBefore, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if !store.IsPackageFrozen(dbBefore, "default.toml", "demo", "1.0.0") {
		t.Fatal("setup: demo must be frozen before deletion")
	}

	// Read-only load zero-writes (tree incl. store.json mtime/content).
	hashBefore := treeHashDigest(t, paths.Root)
	code, _ = captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"env", "list"})
	})
	if code != 0 {
		t.Fatalf("env list exit %d", code)
	}
	if after := treeHashDigest(t, paths.Root); after != hashBefore {
		t.Fatal("read-only env list wrote to the data tree")
	}

	// Delete the cache: identical env list, frozen still effective,
	// and the file is not recreated by a read.
	if err := os.Remove(paths.Database); err != nil {
		t.Fatal(err)
	}
	code, afterDelete := envListOutput(t)
	if code != 0 || afterDelete != before {
		t.Fatalf("post-delete env list code=%d\nbefore %q\nafter  %q", code, before, afterDelete)
	}
	if _, err := os.Stat(paths.Database); !os.IsNotExist(err) {
		t.Fatalf("read-only load recreated store.json, stat err=%v", err)
	}
	dbRebuilt, err := store.LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatalf("rebuild load: %v", err)
	}
	if !store.IsPackageFrozen(dbRebuilt, "default.toml", "demo", "1.0.0") {
		t.Fatal("frozen state lost on cache deletion")
	}
	if !reflectDeepEqualClosures(dbBefore.ProfileClosures, dbRebuilt.ProfileClosures) {
		t.Fatalf("closures differ after rebuild:\nbefore %#v\nafter  %#v", dbBefore.ProfileClosures, dbRebuilt.ProfileClosures)
	}

	// Corrupt the (still absent) cache with garbage: rebuild + proceed.
	if err := os.WriteFile(paths.Database, []byte("garbage{{{truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, afterCorrupt := envListOutput(t)
	if code != 0 || afterCorrupt != before {
		t.Fatalf("post-corrupt env list code=%d\nbefore %q\nafter  %q", code, before, afterCorrupt)
	}

	// Mutating flow still works on the rebuilt view (unfreeze), and
	// the commit rewrites a valid store.json cache.
	if code := runCLI(context.Background(), []string{"env", "unfreeze", "demo#1.0.0"}); code != 0 {
		t.Fatalf("unfreeze on rebuilt view exit %d", code)
	}
	dbAfter, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("reload after unfreeze commit: %v", err)
	}
	if store.IsPackageFrozen(dbAfter, "default.toml", "demo", "1.0.0") {
		t.Fatal("unfreeze did not take effect after rebuild")
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "demo#1.0.0"}); code != 0 {
		t.Fatalf("env remove on rebuilt view exit %d", code)
	}
}

func reflectDeepEqualClosures(a, b map[string]map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for profile, closureA := range a {
		closureB, ok := b[profile]
		if !ok || len(closureA) != len(closureB) {
			return false
		}
		for name, dirA := range closureA {
			if closureB[name] != dirA {
				return false
			}
		}
	}
	return true
}
