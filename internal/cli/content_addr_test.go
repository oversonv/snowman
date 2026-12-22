package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/store"
)

func debWithDescription(t *testing.T, description string) []byte {
	t.Helper()
	control := "Package: hello\nVersion: 1.0.0\nArchitecture: all\nDescription: " + description + "\n"
	return makeDebFixture(t, control, []debFixtureEntry{{Name: "./usr/bin/hello", Data: []byte("#!/bin/sh\necho hello\n"), Mode: 0o755}}, "")
}

func helloArtifactRecord(t *testing.T, paths AppPaths) domain.InstalledPackage {
	t.Helper()
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range db.Artifacts {
		if pkg.Name == "hello" {
			return pkg
		}
	}
	t.Fatal("hello artifact record not found in database")
	return domain.InstalledPackage{}
}

// B7: the same payload rebuilt into a different .deb (different source
// sha256) resolves to the same content-addressed Dir; the second
// install reuses the single store entry and only updates provenance.
func TestContentAddressedDirDedupesRebuiltDeb(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPaths(t)
	debA := debWithDescription(t, "build A")
	debB := debWithDescription(t, "build B (rebuilt)")
	sumA := sha256.Sum256(debA)
	sumB := sha256.Sum256(debB)
	if hex.EncodeToString(sumA[:]) == hex.EncodeToString(sumB[:]) {
		t.Fatal("fixture debs must differ in source bytes")
	}
	serverA := newTestRepository(t, map[string][]byte{"hello": debA})
	defer serverA.Close()
	serverB := newTestRepository(t, map[string][]byte{"hello": debB})
	defer serverB.Close()
	if err := config.SaveSettings(paths.Settings, domain.Settings{
		Channels: []domain.Channel{
			{Name: "main", URL: serverA.URL},
			{Name: "second", URL: serverB.URL},
		},
		Enabled: []string{},
	}); err != nil {
		t.Fatal(err)
	}

	if code := runCLI(context.Background(), []string{"-y", "env", "install", "main#hello#latest"}); code != 0 {
		t.Fatalf("install from A exit = %d", code)
	}
	first := helloArtifactRecord(t, paths)
	if first.TreeHash == "" {
		t.Fatal("first record has no TreeHash, want content-addressed record")
	}
	if first.Hash != hex.EncodeToString(sumA[:]) {
		t.Fatalf("first Hash = %q, want source sha256 of A", first.Hash)
	}
	if first.Dir != store.PackageDirectory(first.TreeHash, "hello", "1.0.0") {
		t.Fatalf("first Dir = %q, want tree-hash addressing", first.Dir)
	}
	if first.Dir == store.PackageDirectory(first.Hash, "hello", "1.0.0") {
		t.Fatal("first Dir still source-hash addressed")
	}

	if code := runCLI(context.Background(), []string{"-y", "env", "remove", "hello#latest"}); code != 0 {
		t.Fatalf("remove hello exit = %d", code)
	}
	if code := runCLI(context.Background(), []string{"-y", "env", "install", "second#hello#latest"}); code != 0 {
		t.Fatalf("install from B exit = %d", code)
	}
	second := helloArtifactRecord(t, paths)
	if second.Dir != first.Dir {
		t.Fatalf("rebuilt deb Dir = %q, want deduped %q", second.Dir, first.Dir)
	}
	if second.TreeHash != first.TreeHash {
		t.Fatalf("TreeHash changed across rebuild: %q != %q", second.TreeHash, first.TreeHash)
	}
	if second.Hash != hex.EncodeToString(sumB[:]) {
		t.Fatalf("second Hash = %q, want provenance updated to B source sha256", second.Hash)
	}

	entries, err := os.ReadDir(paths.Store)
	if err != nil {
		t.Fatal(err)
	}
	helloDirs := 0
	for _, entry := range entries {
		if strings.Contains(entry.Name(), "-hello-") {
			helloDirs++
		}
	}
	if helloDirs != 1 {
		t.Fatalf("store contains %d hello dirs, want exactly 1 (dedupe)", helloDirs)
	}
	if _, err := os.Stat(filepath.Join(paths.Store, first.Dir, "payload", "bin", "hello")); err != nil {
		t.Fatalf("shared artifact payload missing: %v", err)
	}
}

// B9 end-to-end: install hello (A, seq 1), install extra (B, seq 2),
// rollback to A, install extra again (B content resealed at seq 3) —
// the B generation ID repeats (same manifest file, refreshed Seq),
// seqs are strictly increasing, rollback "previous" follows sequence,
// and generations display/accept sequence numbers. (A remove-based
// A→B→A cannot repeat the digest: remove seals carry no channel lock
// snapshot, so their content legitimately differs.)
func TestGenerationABASequenceAndRollback(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPaths(t)
	hello := makeTestPackage(t, "hello", "1.0.0", nil, []byte("#!/bin/sh\n"))
	extra := makeTestPackage(t, "extra", "1.0.0", nil, []byte("#!/bin/sh\n"))
	server := newTestRepository(t, map[string][]byte{"hello": hello, "extra": extra})
	defer server.Close()
	if err := config.SaveSettings(paths.Settings, domain.Settings{
		Channels: []domain.Channel{{Name: "main", URL: server.URL}},
		Enabled:  []string{},
	}); err != nil {
		t.Fatal(err)
	}
	currentID := func() string {
		settings, err := config.LoadSettings(paths)
		if err != nil {
			t.Fatal(err)
		}
		return settings.GenerationID
	}

	if code := runCLI(context.Background(), []string{"-y", "env", "install", "main#hello#latest"}); code != 0 {
		t.Fatalf("install hello exit = %d", code)
	}
	genA := currentID()
	if code := runCLI(context.Background(), []string{"-y", "env", "install", "main#extra#latest"}); code != 0 {
		t.Fatalf("install extra exit = %d", code)
	}
	genB := currentID()
	if genA == genB || genA == "" || genB == "" {
		t.Fatalf("setup generations A=%q B=%q must differ", genA, genB)
	}
	// Rollback to A (pointer switch, no new seal), then reinstall extra:
	// B's content seals again at seq 3 with the identical digest ID.
	if code := runCLI(context.Background(), []string{"-y", "profiles", "rollback", "default", genA}); code != 0 {
		t.Fatalf("rollback to A exit = %d", code)
	}
	if got := currentID(); got != genA {
		t.Fatalf("after rollback current = %q, want A %q", got, genA)
	}
	if code := runCLI(context.Background(), []string{"-y", "env", "install", "main#extra#latest"}); code != 0 {
		t.Fatalf("reinstall extra exit = %d", code)
	}
	if got := currentID(); got != genB {
		t.Fatalf("B reseal ID = %q, want repeated B digest %q", got, genB)
	}

	gens, current, err := config.ListProfileGenerations(paths, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 2 {
		t.Fatalf("generations after B reseal = %d, want 2 (seq2 file replaced by seq3)", len(gens))
	}
	if gens[0].ID != genA || gens[0].Seq != 1 || gens[1].ID != genB || gens[1].Seq != 3 {
		t.Fatalf("ABA generations = %+v, want [A seq1, B seq3]", gens)
	}
	if current != genB {
		t.Fatalf("current pointer = %q, want B %q", current, genB)
	}

	// Displayed generation numbers are seqs and are accepted as selectors.
	code, stdout, stderr := runCaptureBoth(t, []string{"profiles", "generations", "default"})
	if code != 0 || !strings.Contains(stdout, "Generation: 3") || !strings.Contains(stdout, "Generation: 1") {
		t.Fatalf("generations list = (%d, stdout=%q, stderr=%q), want seq numbers 1 and 3", code, stdout, stderr)
	}

	// Rollback "previous" from B(seq3) follows sequence to A(seq1).
	if code := runCLI(context.Background(), []string{"-y", "profiles", "rollback", "default"}); code != 0 {
		t.Fatalf("rollback previous exit = %d", code)
	}
	if got := currentID(); got != genA {
		t.Fatalf("after rollback previous current = %q, want A %q", got, genA)
	}

	// Selector by sequence number rolls forward to B(seq3) again.
	if code := runCLI(context.Background(), []string{"-y", "profiles", "rollback", "default", "3"}); code != 0 {
		t.Fatalf("rollback to seq 3 exit = %d", code)
	}
	if got := currentID(); got != genB {
		t.Fatalf("after rollback to seq 3 current = %q, want B %q", got, genB)
	}
}
