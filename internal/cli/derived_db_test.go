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

func envListOutputWithStderr(t *testing.T) (int, string, string) {
	t.Helper()
	var code int
	var stderr string
	_, stdout := captureOutputFile(t, &os.Stdout, func() int {
		code, stderr = captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), []string{"env", "list"})
		})
		return code
	})
	return code, stdout, stderr
}

func TestFreshEnvListHasNoStoreWarning(t *testing.T) {
	paths := sandboxPaths(t)
	code, stdout, stderr := envListOutputWithStderr(t)
	if code != 0 || stdout != "No packages in this profile.\n" {
		t.Fatalf("fresh env list code=%d stdout=%q", code, stdout)
	}
	if stderr != "" {
		t.Fatalf("fresh env list stderr = %q, want empty", stderr)
	}
	if _, err := os.Stat(paths.Database); !os.IsNotExist(err) {
		t.Fatalf("read-only env list created store.json, stat err=%v", err)
	}
}

// Phase 3 end-to-end: freeze survives cache deletion, read-only env
// list performs zero writes, a missing cache stays silent, and a corrupt
// cache rebuilds silently on read-only loads (doctor reports it; a
// mutating load warns) while flows still work on the rebuilt view.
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
	code, afterDelete, stderr := envListOutputWithStderr(t)
	if code != 0 || afterDelete != before {
		t.Fatalf("post-delete env list code=%d\nbefore %q\nafter  %q", code, before, afterDelete)
	}
	if stderr != "" {
		t.Fatalf("env list after deleting store.json warned: %q", stderr)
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
	code, afterCorrupt, stderr := envListOutputWithStderr(t)
	if code != 0 || afterCorrupt != before {
		t.Fatalf("post-corrupt env list code=%d\nbefore %q\nafter  %q", code, before, afterCorrupt)
	}
	// Read-only loads suppress the derivation warning (they never
	// rewrite the cache, so it would repeat on every command).
	if strings.Contains(stderr, "× Warning – store database") || strings.Contains(stderr, " is corrupt (") {
		t.Fatalf("read-only env list repeated corrupt-cache derivation warning: %q", stderr)
	}
	// Cache file must be left as the corrupt bytes we wrote:
	// read-only loads never write it.
	if raw, readErr := os.ReadFile(paths.Database); readErr != nil || string(raw) != "garbage{{{truncated" {
		t.Fatalf("read-only load rewrote corrupt cache: %q (%v)", raw, readErr)
	}

	// Doctor surfaces the corrupt cache as its own warn item (on
	// stdout), without the stderr derivation warning duplication.
	code, doctorOut, doctorStderr := runCaptureBoth(t, []string{"system", "doctor"})
	if code != 0 {
		t.Fatalf("doctor exit %d, want 0 (warn item, not fail)\nstdout %q\nstderr %q", code, doctorOut, doctorStderr)
	}
	if !strings.Contains(doctorOut, "store cache") || !strings.Contains(doctorOut, "is corrupt") {
		t.Fatalf("doctor missing corrupt-cache item:\nstdout %q\nstderr %q", doctorOut, doctorStderr)
	}
	if strings.Contains(doctorStderr, "× Warning – store database") {
		t.Fatalf("doctor duplicated derivation warning on stderr: %q", doctorStderr)
	}

	// Mutating flow still works on the rebuilt view (unfreeze) and
	// warns once (its commit rewrites a valid store.json cache).
	code, _, unfreezeStderr := runCaptureBoth(t, []string{"env", "unfreeze", "demo#1.0.0"})
	if code != 0 {
		t.Fatalf("unfreeze on rebuilt view exit %d (stderr %q)", code, unfreezeStderr)
	}
	if !strings.Contains(unfreezeStderr, "× Warning – store database ") || !strings.Contains(unfreezeStderr, " is corrupt (") {
		t.Fatalf("mutating load missing corrupt-cache warning: %q", unfreezeStderr)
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

// DERIVED-DB M-1 multi-profile freeze semantics across cache
// deletion: (1) global-only pin (freeze demo from default, where
// demo is absent) survives rebuild; (2) after demo also gets a
// per-profile pin in work, a total unfreeze via default followed by
// cache deletion does NOT resurrect demo anywhere; (3) work's own
// pin (other) survives the rebuild throughout.
func TestDerivedDBFrozenGlobalMultiProfile(t *testing.T) {
	demo := makeTestPackage(t, "demo", "1.0.0", nil, []byte("#!/bin/sh\necho demo\n"))
	other := makeTestPackage(t, "other", "2.0.0", nil, []byte("#!/bin/sh\necho other\n"))
	server := newTestRepository(t, map[string][]byte{"demo": demo, "other": other})
	defer server.Close()
	paths := sandboxPaths(t)
	if err := config.SaveSettings(paths.Settings, Settings{Channels: []Channel{{Name: "main", URL: server.URL}}, Enabled: []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatal(err)
	}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"main#demo#1.0.0", "main#other#2.0.0"}, "work", app.ExecutionOptions{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	rebuild := func() map[string]bool {
		t.Helper()
		if err := os.Remove(paths.Database); err != nil {
			t.Fatal(err)
		}
		db, err := store.LoadDatabaseWithOptions(paths.Database, true)
		if err != nil {
			t.Fatalf("rebuild load: %v", err)
		}
		return map[string]bool{
			"default demo":  store.IsPackageFrozen(db, "default.toml", "demo", "1.0.0"),
			"work demo":     store.IsPackageFrozen(db, "work.toml", "demo", "1.0.0"),
			"work other":    store.IsPackageFrozen(db, "work.toml", "other", "2.0.0"),
			"default other": store.IsPackageFrozen(db, "default.toml", "other", "2.0.0"),
		}
	}

	// (1) Global-only pin: freeze demo from default (demo absent there).
	if err := app.SetFreezeForProfile(paths, "demo#1.0.0", "default", true); err != nil {
		t.Fatal(err)
	}
	if err := app.SetFreezeForProfile(paths, "other#2.0.0", "work", true); err != nil {
		t.Fatal(err)
	}
	state := rebuild()
	if !state["default demo"] || !state["work other"] {
		t.Fatalf("pins lost on rebuild after global+profile freeze: %#v", state)
	}

	// Give demo a per-profile pin in work too (its generation now
	// carries demo in Frozen), then totally unfreeze demo via default.
	if err := app.SetFreezeForProfile(paths, "demo#1.0.0", "work", true); err != nil {
		t.Fatal(err)
	}
	if err := app.SetFreezeForProfile(paths, "demo#1.0.0", "default", false); err != nil {
		t.Fatal(err)
	}
	state = rebuild()
	if state["default demo"] || state["work demo"] {
		t.Fatalf("unfrozen demo resurrected after cache deletion: %#v", state)
	}
	if !state["work other"] {
		t.Fatalf("other pin lost after demo unfreeze+rebuild: %#v", state)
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
