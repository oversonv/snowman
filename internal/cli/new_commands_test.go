package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/oversonv/snowman/internal/app"
	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
)

func diffClosureDir(name, version string) string {
	sum := sha256.Sum256([]byte(name + "-" + version))
	return store.PackageDirectory(hex.EncodeToString(sum[:]), name, version)
}

func setupDiffHome(t *testing.T) AppPaths {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	paths := sandboxPathsForHome(t, home)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	base := time.Date(2026, 2, 2, 2, 2, 2, 0, time.UTC)
	writeShowGenerationFixture(t, paths, "diffgen1", base.Add(time.Minute),
		[]string{"alpha#1.0.0", "beta#1.0.0", "gone#1.0.0"},
		map[string]string{
			"alpha": diffClosureDir("alpha", "1.0.0"),
			"beta":  diffClosureDir("beta", "1.0.0"),
			"gone":  diffClosureDir("gone", "1.0.0"),
		}, map[string]string{})
	writeShowGenerationFixture(t, paths, "diffgen2", base.Add(2*time.Minute),
		[]string{"alpha#1.0.0", "beta#2.0.0", "newpkg#1.0.0"},
		map[string]string{
			"alpha":  diffClosureDir("alpha", "1.0.0"),
			"beta":   diffClosureDir("beta", "2.0.0"),
			"newpkg": diffClosureDir("newpkg", "1.0.0"),
		}, map[string]string{})
	if err := platform.AtomicWriteFile(filepath.Join(paths.Profiles, "work", ".generation"), []byte("diffgen2\n"), 0o600); err != nil {
		t.Fatalf("select current generation: %v", err)
	}
	return paths
}

func runCaptureStdout(t *testing.T, argv []string) (int, string) {
	t.Helper()
	return captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), argv)
	})
}

func TestProfilesDiffBothDirectionsDefaultsAndIdentical(t *testing.T) {
	setupDiffHome(t)
	// B9: numeric selectors are effective seqs. InstallProfile's seed
	// generation holds seq 1; the legacy fixtures derive virtual seqs
	// 2 (diffgen1) and 3 (diffgen2) after collision-shifting.

	code, stdout := runCaptureStdout(t, []string{"profiles", "diff", "work", "2", "3"})
	if code != 0 {
		t.Fatalf("profiles diff 1 2 exit=%d stdout=%q", code, stdout)
	}
	for _, want := range []string{
		"+ newpkg#1.0.0",
		"- gone#1.0.0",
		"~ beta#1.0.0 -> beta#2.0.0",
		"1 added, 1 removed, 1 changed, 1 unchanged",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("diff 1->2 output missing %q:\n%s", want, stdout)
		}
	}

	code, stdout = runCaptureStdout(t, []string{"profiles", "diff", "work", "3", "2"})
	if code != 0 {
		t.Fatalf("profiles diff 2 1 exit=%d stdout=%q", code, stdout)
	}
	for _, want := range []string{
		"+ gone#1.0.0",
		"- newpkg#1.0.0",
		"~ beta#2.0.0 -> beta#1.0.0",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("diff 2->1 output missing %q:\n%s", want, stdout)
		}
	}

	// Defaults: genA=current (diffgen2), genB=previous (diffgen1).
	code, stdout = runCaptureStdout(t, []string{"profiles", "diff", "work"})
	if code != 0 {
		t.Fatalf("profiles diff (defaults) exit=%d stdout=%q", code, stdout)
	}
	for _, want := range []string{"Generation diff: diffgen2 -> diffgen1", "+ gone#1.0.0", "- newpkg#1.0.0"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("diff defaults output missing %q:\n%s", want, stdout)
		}
	}

	// One selector: that generation vs current.
	code, stdout = runCaptureStdout(t, []string{"profiles", "diff", "work", "2"})
	if code != 0 || !strings.Contains(stdout, "Generation diff: diffgen1 -> diffgen2") {
		t.Fatalf("profiles diff 2 exit=%d stdout=%q; want diffgen1 -> diffgen2", code, stdout)
	}

	// Identical generations.
	code, stdout = runCaptureStdout(t, []string{"profiles", "diff", "work", "2", "2"})
	if code != 0 || !strings.Contains(stdout, "No differences between generation diffgen1 and diffgen1") {
		t.Fatalf("profiles diff identical exit=%d stdout=%q", code, stdout)
	}

	// JSON shape.
	code, stdout = runCaptureStdout(t, []string{"--json", "profiles", "diff", "work", "2", "3"})
	if code != 0 {
		t.Fatalf("profiles diff --json exit=%d stdout=%q", code, stdout)
	}
	for _, want := range []string{
		`"from": "diffgen1"`, `"to": "diffgen2"`,
		`"name": "newpkg"`, `"name": "gone"`,
		`"old_version": "1.0.0"`, `"new_version": "2.0.0"`,
		`"unchanged": 1`,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("diff --json output missing %q:\n%s", want, stdout)
		}
	}
}

// M-1: a channel-only re-pin changes Enabled but not the Closure
// Dir; human diff must not claim "No differences".
func TestProfilesDiffEnabledOnlyRepin(t *testing.T) {
	paths := setupDiffHome(t)
	base := time.Date(2026, 3, 3, 3, 3, 3, 0, time.UTC)
	dir := diffClosureDir("pkg", "1.0.0")
	writeShowGenerationFixture(t, paths, "repin1", base.Add(time.Minute),
		[]string{"termux#pkg#1.0.0"}, map[string]string{"pkg": dir}, map[string]string{})
	writeShowGenerationFixture(t, paths, "repin2", base.Add(2*time.Minute),
		[]string{"spkg#pkg#1.0.0"}, map[string]string{"pkg": dir}, map[string]string{})

	code, stdout := runCaptureStdout(t, []string{"profiles", "diff", "work", "repin1", "repin2"})
	if code != 0 {
		t.Fatalf("profiles diff repin exit=%d stdout=%q", code, stdout)
	}
	if strings.Contains(stdout, "No differences") {
		t.Fatalf("enabled-only re-pin rendered as identical:\n%s", stdout)
	}
	for _, want := range []string{
		"Enabled:",
		"~ termux#pkg#1.0.0 -> spkg#pkg#1.0.0",
		"; enabled: 0 added, 0 removed, 1 changed",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("re-pin diff output missing %q:\n%s", want, stdout)
		}
	}

	// JSON pairs the re-pin as enabled_changed, added/removed empty.
	code, stdout = runCaptureStdout(t, []string{"--json", "profiles", "diff", "work", "repin1", "repin2"})
	if code != 0 {
		t.Fatalf("profiles diff --json repin exit=%d stdout=%q", code, stdout)
	}
	for _, want := range []string{
		`"enabled_changed": [`,
		`"old": "termux#pkg#1.0.0"`,
		`"new": "spkg#pkg#1.0.0"`,
		`"enabled_added": []`,
		`"enabled_removed": []`,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("re-pin --json output missing %q:\n%s", want, stdout)
		}
	}

	// Identical everything still reports no differences.
	code, stdout = runCaptureStdout(t, []string{"profiles", "diff", "work", "repin1", "repin1"})
	if code != 0 || !strings.Contains(stdout, "No differences between generation repin1 and repin1") {
		t.Fatalf("profiles diff identical exit=%d stdout=%q", code, stdout)
	}
}

func setupCloneEditHome(t *testing.T) AppPaths {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	paths := setupProfilesShowHome(t)
	return paths
}

func TestProfilesCloneSeedsCurrentGenerationAndErrors(t *testing.T) {
	paths := setupCloneEditHome(t)
	workPath := filepath.Join(paths.Profiles, "work.toml")
	srcBytes := []byte("enabled = [\n  \"main#alpha#9.9.9\",\n]\n# staged comment\n")
	if err := os.WriteFile(workPath, srcBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := config.LoadSettings(paths)
	if err != nil {
		t.Fatal(err)
	}

	code, stdout := runCaptureStdout(t, []string{"profiles", "clone", "work", "play"})
	if code != 0 {
		t.Fatalf("profiles clone exit=%d stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "Cloned profile") || !strings.Contains(stdout, "work -> play") {
		t.Errorf("clone output = %q", stdout)
	}
	got, err := os.ReadFile(filepath.Join(paths.Profiles, "play.toml"))
	if err != nil {
		t.Fatalf("read cloned profile: %v", err)
	}
	if string(got) != string(srcBytes) {
		t.Fatalf("cloned declaration = %q, want byte-identical %q", got, srcBytes)
	}
	// src (work) has a current generation (showgen2), so the clone is
	// seeded with a fresh generation for play carrying the same
	// snapshot under a new ID/profile.
	gens, current, err := config.ListProfileGenerations(paths, "play")
	if err != nil || len(gens) != 1 || current == "" || current == "showgen2" || current != gens[0].ID {
		t.Fatalf("cloned profile generations=%d current=%q err=%v; want one seeded current", len(gens), current, err)
	}
	seeded := gens[0]
	if seeded.Profile != "play.toml" {
		t.Fatalf("seeded generation profile=%q, want play.toml", seeded.Profile)
	}
	srcGens, srcCurrent, err := config.ListProfileGenerations(paths, "work")
	if err != nil {
		t.Fatalf("list src generations: %v", err)
	}
	var srcGenFound bool
	for _, g := range srcGens {
		if g.ID == srcCurrent {
			srcGenFound = true
			if len(seeded.Enabled) != len(g.Enabled) || len(seeded.Closure) != len(g.Closure) || len(seeded.Frozen) != len(g.Frozen) {
				t.Fatalf("seeded snapshot sizes enabled=%d closure=%d frozen=%d, want src %d/%d/%d",
					len(seeded.Enabled), len(seeded.Closure), len(seeded.Frozen), len(g.Enabled), len(g.Closure), len(g.Frozen))
			}
			for k, v := range g.Closure {
				if seeded.Closure[k] != v {
					t.Errorf("seeded closure[%q]=%q, want %q", k, seeded.Closure[k], v)
				}
			}
			for k, v := range g.Frozen {
				if seeded.Frozen[k] != v {
					t.Errorf("seeded frozen[%q]=%q, want %q", k, seeded.Frozen[k], v)
				}
			}
			for i, e := range g.Enabled {
				if seeded.Enabled[i] != e {
					t.Errorf("seeded enabled[%d]=%q, want %q", i, seeded.Enabled[i], e)
				}
			}
		}
	}
	if !srcGenFound {
		t.Fatalf("src current generation %q not found in %v", srcCurrent, srcGens)
	}
	after, err := config.LoadSettings(paths)
	if err != nil || after.ProfileName != before.ProfileName {
		t.Fatalf("clone switched current profile: before=%q after=%q err=%v", before.ProfileName, after.ProfileName, err)
	}

	// Dry-run previews without writing.
	code, stdout = runCaptureStdout(t, []string{"profiles", "clone", "work", "dryclone", "--dry-run"})
	if code != 0 || !strings.Contains(stdout, "Would copy profile declaration") {
		t.Fatalf("clone --dry-run exit=%d stdout=%q", code, stdout)
	}
	if _, err := os.Stat(filepath.Join(paths.Profiles, "dryclone.toml")); !os.IsNotExist(err) {
		t.Fatalf("dry-run clone wrote destination: stat err=%v", err)
	}

	for _, argv := range [][]string{
		{"profiles", "clone", "missingprof", "another"},
		{"profiles", "clone", "work", "play"},
		{"profiles", "clone", "work", "bad/name"},
	} {
		code, _ := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), argv)
		})
		if code == 0 {
			t.Errorf("%v succeeded, want failure", argv)
		}
	}
}

func TestProfilesCloneEnvListMatchesSrcImmediately(t *testing.T) {
	paths := setupCloneEditHome(t)
	// Re-seal src's current generation with qualified enabled entries
	// and a declaration that matches them, so neither src nor clone
	// warns about unapplied changes.
	writeShowGenerationFixture(t, paths, "showgen2",
		time.Date(2026, 1, 2, 3, 5, 0, 0, time.UTC),
		[]string{"beta#2.0.0", "alpha#1.0.0"},
		map[string]string{"beta": "beta-dir", "alpha": "alpha-dir"}, map[string]string{})
	if err := os.WriteFile(filepath.Join(paths.Profiles, "work.toml"),
		[]byte("[profile]\nenabled = [\n  \"beta#2.0.0\",\n  \"alpha#1.0.0\",\n]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, srcOut, srcErr := runCaptureBoth(t, []string{"--profile", "work", "env", "list"})
	if code != 0 {
		t.Fatalf("src env list exit=%d stderr=%q", code, srcErr)
	}
	if !strings.Contains(srcOut, "alpha") || !strings.Contains(srcOut, "beta") {
		t.Fatalf("src env list output=%q, want alpha and beta", srcOut)
	}
	if srcErr != "" {
		t.Fatalf("src env list stderr=%q, want empty", srcErr)
	}

	code, stdout := runCaptureStdout(t, []string{"profiles", "clone", "work", "play"})
	if code != 0 {
		t.Fatalf("clone exit=%d stdout=%q", code, stdout)
	}
	// Clone must not touch the global bin farm for a non-active profile.
	binSnapshot := func() string {
		if _, err := os.Stat(paths.Bin); os.IsNotExist(err) {
			return ""
		}
		return hashTreeExcluding(t, paths.Bin, "")
	}
	binBefore := binSnapshot()

	code, dstOut, dstErr := runCaptureBoth(t, []string{"--profile", "play", "env", "list"})
	if code != 0 {
		t.Fatalf("dst env list exit=%d stderr=%q", code, dstErr)
	}
	if dstOut != srcOut {
		t.Fatalf("dst env list=%q, want src %q", dstOut, srcOut)
	}
	if dstErr != "" {
		t.Fatalf("dst env list stderr=%q, want empty (no profiles-update warning)", dstErr)
	}

	// Empty src (default has an empty current generation): clone env
	// list is empty with no spurious warning.
	code, _ = runCaptureStdout(t, []string{"profiles", "clone", "default", "emptyclone"})
	if code != 0 {
		t.Fatalf("clone empty exit=%d", code)
	}
	code, emptyOut, emptyErr := runCaptureBoth(t, []string{"--profile", "emptyclone", "env", "list"})
	if code != 0 || !strings.Contains(emptyOut, "No packages in this profile.") {
		t.Fatalf("emptyclone env list exit=%d stdout=%q stderr=%q", code, emptyOut, emptyErr)
	}
	if emptyErr != "" {
		t.Fatalf("emptyclone env list stderr=%q, want empty", emptyErr)
	}
	gens, current, err := config.ListProfileGenerations(paths, "emptyclone")
	srcEmptyGens, srcEmptyCurrent, srcEmptyErr := config.ListProfileGenerations(paths, "default")
	if srcEmptyErr != nil {
		t.Fatalf("list default generations: %v", srcEmptyErr)
	}
	if err != nil || len(gens) != len(srcEmptyGens) || (len(gens) > 0 && (current == "" || len(gens[0].Closure) != 0)) || (len(gens) == 0 && current != "" && srcEmptyCurrent == "") {
		t.Fatalf("emptyclone generations=%d current=%q err=%v; want mirror of default (%d gens, current %q)", len(gens), current, err, len(srcEmptyGens), srcEmptyCurrent)
	}

	// Declaration-only src (no generations): hand-made profile file.
	if err := os.WriteFile(filepath.Join(paths.Profiles, "bare.toml"), []byte("[profile]\nenabled = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _ = runCaptureStdout(t, []string{"profiles", "clone", "bare", "bareclone"})
	if code != 0 {
		t.Fatalf("clone bare exit=%d", code)
	}
	gens, current, err = config.ListProfileGenerations(paths, "bareclone")
	if err != nil || len(gens) != 0 || current != "" {
		t.Fatalf("bareclone generations=%d current=%q err=%v; want none (declaration only)", len(gens), current, err)
	}
	code, bareOut, bareErr := runCaptureBoth(t, []string{"--profile", "bareclone", "env", "list"})
	if code != 0 || !strings.Contains(bareOut, "No packages in this profile.") {
		t.Fatalf("bareclone env list exit=%d stdout=%q stderr=%q", code, bareOut, bareErr)
	}
	if bareErr != "" {
		t.Fatalf("bareclone env list stderr=%q, want empty", bareErr)
	}
	binAfter := binSnapshot()
	if binAfter != binBefore {
		t.Fatalf("clone touched global bin farm:\nbefore %s\nafter  %s", binBefore, binAfter)
	}
}

// sealCloneGenFixture writes a current generation for filename with explicit
// CreatedAt, channel snapshot and sealed FrozenGlobal (when global != nil),
// and points .generation at it. Returns the generation ID.
func sealCloneGenFixture(t *testing.T, paths AppPaths, filename string, createdAt time.Time, enabled []string, closure, frozen, global map[string]string, channels []domain.ChannelSnapshot) string {
	t.Helper()
	generation, err := profilefiles.NewGenerationWithSnapshot(enabled, closure, frozen, filename, channels)
	if err != nil {
		t.Fatal(err)
	}
	generation.CreatedAt = createdAt
	if global != nil {
		generation, err = profilefiles.WithFrozenGlobal(generation, global)
	} else {
		generation.Digest, err = profilefiles.Digest(generation)
	}
	if err != nil {
		t.Fatal(err)
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, filename, generation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := profilefiles.Encode(generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	pointerPath, err := profilefiles.PointerPath(paths.Profiles, filename)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.AtomicWriteFile(pointerPath, []byte(generation.ID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return generation.ID
}

// Police Finding 1 regression: the seeded clone generation is stamped
// CreatedAt=now, so copying src's stale FrozenGlobal snapshot would make
// it the NEWEST snapshot and regress FrozenPackages on rebuild. The clone
// must seal the CURRENT registry (S2), exactly like production seals.
func TestProfilesCloneSealsCurrentRegistryNotSrcSnapshot(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	paths := sandboxPathsForHome(t, t.TempDir())
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize profile configuration: %v", err)
	}
	if err := app.InstallProfile(paths, "src"); err != nil {
		t.Fatalf("install src: %v", err)
	}
	if err := app.InstallProfile(paths, "other"); err != nil {
		t.Fatalf("install other: %v", err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	channels := []domain.ChannelSnapshot{{Name: "main", URL: "https://example.invalid/main", Format: "spkg", IndexIdentity: "idx1"}}
	// T1: src sealed with registry S1 = {x frozen}.
	sealCloneGenFixture(t, paths, "src.toml", base,
		[]string{}, map[string]string{}, map[string]string{"x": "1.0.0"},
		map[string]string{"x": "1.0.0"}, channels)
	// T2: other profile changes the registry: x unfrozen, y frozen (S2).
	sealCloneGenFixture(t, paths, "other.toml", base.Add(time.Hour),
		[]string{}, map[string]string{}, map[string]string{"y": "2.0.0"},
		map[string]string{"y": "2.0.0"}, nil)
	// Current DB registry is S2 (post-T2 committed state).
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatalf("load db: %v", err)
	}
	db.FrozenPackages = map[string]string{"y": "2.0.0"}
	if err := store.SaveDatabase(paths.Database, db); err != nil {
		t.Fatalf("save db: %v", err)
	}

	if err := app.CloneProfileDeclaration(paths, "src", "dst"); err != nil {
		t.Fatalf("clone src->dst: %v", err)
	}
	gens, current, err := config.ListProfileGenerations(paths, "dst")
	if err != nil || len(gens) != 1 || current == "" || gens[0].ID != current {
		t.Fatalf("dst generations=%d current=%q err=%v; want one seeded current", len(gens), current, err)
	}
	seeded := gens[0]
	if seeded.Profile != "dst.toml" {
		t.Errorf("seeded profile=%q, want dst.toml", seeded.Profile)
	}
	if seeded.FrozenGlobal == nil {
		t.Fatal("seeded FrozenGlobal is nil, want sealed current registry snapshot")
	}
	if len(*seeded.FrozenGlobal) != 1 || (*seeded.FrozenGlobal)["y"] != "2.0.0" {
		t.Errorf("seeded FrozenGlobal=%v, want S2 {y:2.0.0}, not src S1 {x:1.0.0}", *seeded.FrozenGlobal)
	}
	if len(seeded.Channels) != 1 || seeded.Channels[0] != channels[0] {
		t.Errorf("seeded Channels=%v, want src snapshot %v", seeded.Channels, channels)
	}
	if seeded.Frozen["x"] != "1.0.0" {
		t.Errorf("seeded per-profile Frozen=%v, want src pin x retained", seeded.Frozen)
	}

	// Delete the cache: rebuild derivation must yield S2, not stale S1.
	if err := os.Remove(paths.Database); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := store.LoadDatabaseWithOptions(paths.Database, true)
	if err != nil {
		t.Fatalf("rebuild load: %v", err)
	}
	if len(rebuilt.FrozenPackages) != 1 || rebuilt.FrozenPackages["y"] != "2.0.0" {
		t.Fatalf("rebuilt FrozenPackages=%v, want S2 {y:2.0.0} (x must not resurrect, y must not vanish)", rebuilt.FrozenPackages)
	}
}

// Corrupt current manifest in src: List skips it, so the current ID is
// unresolvable. Clone must FAIL naming the corrupt generation and roll
// back (no dst declaration left), not silently produce a dead clone.
// This also exercises the seed-failure rollback path.
func TestProfilesCloneCorruptCurrentSrcFailsAndRollsBack(t *testing.T) {
	paths := setupCloneEditHome(t)
	manifestPath := filepath.Join(paths.Profiles, "work", "generations", "showgen2.json")
	if err := os.WriteFile(manifestPath, []byte("this is not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCaptureBoth(t, []string{"profiles", "clone", "work", "play"})
	if code == 0 {
		t.Fatalf("clone of corrupt-current src succeeded, want failure; stderr=%q", stderr)
	}
	if !strings.Contains(stderr, "showgen2") {
		t.Errorf("clone error should name corrupt current generation showgen2, stderr=%q", stderr)
	}
	if _, err := os.Stat(filepath.Join(paths.Profiles, "play.toml")); !os.IsNotExist(err) {
		t.Errorf("rolled-back clone left play.toml behind (stat err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Profiles, "play")); !os.IsNotExist(err) {
		t.Errorf("rolled-back clone left profiles/play dir behind (stat err=%v)", err)
	}
}

func hashTreeExcluding(t *testing.T, root, excludeRel string) string {
	t.Helper()
	h := sha256.New()
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		if rel == "debug.log" || strings.HasSuffix(rel, ".lock") || rel == excludeRel {
			return nil
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	sort.Strings(files)
	for _, rel := range files {
		full := filepath.Join(root, rel)
		var data []byte
		if info, statErr := os.Lstat(full); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			// ENV-ROOTS: record link targets (.farm/current, env/bin
			// links) instead of following them — `current` points at a
			// directory and must not be read as a file.
			target, linkErr := os.Readlink(full)
			if linkErr != nil {
				t.Fatalf("readlink %s: %v", rel, linkErr)
			}
			data = []byte("link:" + target)
		} else if readData, err := os.ReadFile(full); err != nil {
			t.Fatalf("read %s: %v", rel, err)
		} else {
			data = readData
		}
		sum := sha256.Sum256(data)
		h.Write([]byte(rel + "\x00" + hex.EncodeToString(sum[:]) + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func writeFakeEditor(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-editor.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProfilesEditFakeEditorAndFailure(t *testing.T) {
	paths := setupCloneEditHome(t)
	workPath := filepath.Join(paths.Profiles, "work.toml")
	original := []byte("enabled = []\n")
	if err := os.WriteFile(workPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	// Warm up writable-mode bootstrap so the tree snapshot isolates
	// the editor invocation itself.
	if code, _ := runCaptureStdout(t, []string{"profiles", "list"}); code != 0 {
		t.Fatalf("warmup profiles list exit=%d", code)
	}
	excludeRel, err := filepath.Rel(paths.Root, workPath)
	if err != nil {
		t.Fatal(err)
	}
	before := hashTreeExcluding(t, paths.Root, excludeRel)

	editor := writeFakeEditor(t, "printf 'edited-entry = true\\n' >> \"$1\"\n")
	t.Setenv("EDITOR", editor)
	code, stdout := runCaptureStdout(t, []string{"profiles", "edit", "work"})
	if code != 0 {
		t.Fatalf("profiles edit exit=%d stdout=%q", code, stdout)
	}
	got, err := os.ReadFile(workPath)
	if err != nil || !strings.Contains(string(got), "edited-entry = true") {
		t.Fatalf("profile after fake editor = %q err=%v", got, err)
	}
	if !strings.Contains(stdout, "run 'profiles update work' to apply") {
		t.Errorf("edit output missing apply notice:\n%s", stdout)
	}
	if after := hashTreeExcluding(t, paths.Root, excludeRel); after != before {
		t.Fatal("profiles edit changed files other than the profile declaration")
	}

	// Editor failure propagates.
	failing := writeFakeEditor(t, "exit 3\n")
	t.Setenv("EDITOR", failing)
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles", "edit", "work"})
	})
	if code == 0 || !strings.Contains(stderr, "editor") {
		t.Fatalf("failing editor exit=%d stderr=%q; want propagated editor error", code, stderr)
	}

	// Missing profile refuses before launching an editor.
	t.Setenv("EDITOR", editor)
	code, _ = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles", "edit", "nosuchprof"})
	})
	if code == 0 {
		t.Fatal("profiles edit of missing profile succeeded")
	}
}

func TestProfilesEditNoEditorAvailableHint(t *testing.T) {
	setupCloneEditHome(t)
	t.Setenv("EDITOR", "")
	t.Setenv("PATH", t.TempDir())
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"profiles", "edit", "work"})
	})
	if code == 0 || !strings.Contains(stderr, "set EDITOR") {
		t.Fatalf("edit with no editor exit=%d stderr=%q; want EDITOR hint", code, stderr)
	}
}

func writeEnabledForProfile(t *testing.T, paths AppPaths, profile string, specs []string) {
	t.Helper()
	filename, err := config.ProfileFilename(profile)
	if err != nil {
		t.Fatal(err)
	}
	path, err := config.ProfilePath(paths, filename)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(settingsformat.EncodeProfileTOML(specs)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEnvAutoremoveOrphanRemoval(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#toppkg#1.0.0"); code != 0 {
		t.Fatalf("install toppkg exit=%d", code)
	}
	if pkgs := f2ProfilePackages(t, paths); len(pkgs) != 3 {
		t.Fatalf("installed = %v, want toppkg+rootpkg+libpkg", pkgs)
	}
	// Leave rootpkg/libpkg as orphans via --no-deps removal.
	if code := runCLI(context.Background(), []string{"env", "remove", "toppkg#1.0.0", "--no-deps"}); code != 0 {
		t.Fatalf("env remove --no-deps toppkg exit=%d", code)
	}
	code, stdout := runCaptureStdout(t, []string{"env", "autoremove"})
	if code != 0 {
		t.Fatalf("env autoremove exit=%d stdout=%q", code, stdout)
	}
	for _, want := range []string{"- rootpkg#1.0.0", "- libpkg#1.0.0"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("autoremove output missing %q:\n%s", want, stdout)
		}
	}
	if pkgs := f2ProfilePackages(t, paths); len(pkgs) != 0 {
		t.Fatalf("after autoremove installed = %v, want empty", pkgs)
	}
}

func TestEnvAutoremoveFrozenSkipped(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#toppkg#1.0.0"); code != 0 {
		t.Fatalf("install toppkg exit=%d", code)
	}
	if err := app.SetFreezeForProfile(paths, "libpkg#1.0.0", "", true); err != nil {
		t.Fatalf("freeze libpkg: %v", err)
	}
	// Staged removal of the whole chain.
	writeEnabledForProfile(t, paths, "default", nil)
	code, stdout := runCaptureStdout(t, []string{"env", "autoremove"})
	if code != 0 {
		t.Fatalf("env autoremove exit=%d stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "Skipped (frozen):") || !strings.Contains(stdout, "libpkg#1.0.0") {
		t.Errorf("autoremove output missing skipped-frozen libpkg:\n%s", stdout)
	}
	pkgs := f2ProfilePackages(t, paths)
	if _, present := pkgs["libpkg"]; !present {
		t.Fatalf("frozen libpkg removed by autoremove: %v", pkgs)
	}
	if _, present := pkgs["toppkg"]; present {
		t.Fatalf("toppkg still installed: %v", pkgs)
	}
	if _, present := pkgs["rootpkg"]; present {
		t.Fatalf("rootpkg (dep of removed toppkg, not of frozen libpkg) still installed: %v", pkgs)
	}
}

func TestEnvAutoremoveStagedAdditionNotInstalledAndNoop(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#demo#1.0.0"); code != 0 {
		t.Fatalf("install demo exit=%d", code)
	}
	// No-op on a clean profile.
	code, stdout := runCaptureStdout(t, []string{"env", "autoremove"})
	if code != 0 || !strings.Contains(stdout, "Nothing to remove") {
		t.Fatalf("autoremove no-op exit=%d stdout=%q", code, stdout)
	}
	// Staged addition: enabled but not installed; autoremove must
	// not install it.
	writeEnabledForProfile(t, paths, "default", []string{"fixture#demo#1.0.0", "fixture#toppkg#1.0.0"})
	code, stdout = runCaptureStdout(t, []string{"env", "autoremove"})
	if code != 0 || !strings.Contains(stdout, "Nothing to remove") {
		t.Fatalf("autoremove staged-addition exit=%d stdout=%q", code, stdout)
	}
	pkgs := f2ProfilePackages(t, paths)
	if _, present := pkgs["toppkg"]; present {
		t.Fatalf("staged addition toppkg installed by autoremove: %v", pkgs)
	}
	if _, present := pkgs["demo"]; !present {
		t.Fatalf("demo missing after autoremove: %v", pkgs)
	}
}

func TestEnvAutoremoveDryRunNoWrites(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#toppkg#1.0.0"); code != 0 {
		t.Fatalf("install toppkg exit=%d", code)
	}
	if code := runCLI(context.Background(), []string{"env", "remove", "toppkg#1.0.0", "--no-deps"}); code != 0 {
		t.Fatalf("env remove --no-deps toppkg exit=%d", code)
	}
	before := profileGateHashTree(t, paths.Root)
	code, stdout := runCaptureStdout(t, []string{"env", "autoremove", "--dry-run"})
	if code != 0 {
		t.Fatalf("autoremove --dry-run exit=%d stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "[dry-run]") || !strings.Contains(stdout, "- rootpkg#1.0.0") {
		t.Errorf("dry-run autoremove output:\n%s", stdout)
	}
	if after := profileGateHashTree(t, paths.Root); after != before {
		t.Fatal("dry-run autoremove changed the tree")
	}
	if pkgs := f2ProfilePackages(t, paths); len(pkgs) != 2 {
		t.Fatalf("dry-run autoremove removed packages: %v", pkgs)
	}
}

func TestEnvAutoremoveGateRefusalOnDuplicateProfile(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#demo#1.0.0"); code != 0 {
		t.Fatalf("install demo exit=%d", code)
	}
	writeEnabledForProfile(t, paths, "default", []string{"demo#1.0.0", "demo#2.0.0"})
	before := profileGateHashTree(t, paths.Root)
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"env", "autoremove"})
	})
	if code == 0 || !strings.Contains(stderr, "duplicate package in profile") {
		t.Fatalf("autoremove on duplicate profile exit=%d stderr=%q; want gate refusal", code, stderr)
	}
	if after := profileGateHashTree(t, paths.Root); after != before {
		t.Fatal("gate-refused autoremove changed the tree")
	}
}

func TestEnvAutoremoveKeepsArtifactReferencedByOtherProfile(t *testing.T) {
	url := f2Server(t)
	paths := f2SetupHome(t, url)
	if code := f2Install(t, "fixture#demo#1.0.0"); code != 0 {
		t.Fatalf("install demo into default exit=%d", code)
	}
	if err := app.InstallProfile(paths, "work"); err != nil {
		t.Fatalf("create work profile: %v", err)
	}
	opts := app.ExecutionOptions{ForceRefresh: true, Yes: true}
	if err := app.EnvInstallManyForProfileWithProgressWithOptions(paths, []string{"fixture#demo#1.0.0"}, "work", opts, nil, nil); err != nil {
		t.Fatalf("install demo into work: %v", err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	dir := db.ProfileClosures["default.toml"]["demo"]
	if dir == "" {
		t.Fatalf("no demo artifact dir in default closure: %v", db.ProfileClosures)
	}
	// Staged-remove demo from default only; work still enables it.
	writeEnabledForProfile(t, paths, "default", nil)
	code, stdout := runCaptureStdout(t, []string{"env", "autoremove", "--profile", "default"})
	if code != 0 {
		t.Fatalf("autoremove --profile default exit=%d stdout=%q", code, stdout)
	}
	db, err = store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := store.PackagesForProfile(db, "default.toml")["demo"]; present {
		t.Fatal("demo still in default closure after autoremove")
	}
	if _, present := store.PackagesForProfile(db, "work.toml")["demo"]; !present {
		t.Fatal("demo missing from work closure after default autoremove")
	}
	if _, err := os.Stat(filepath.Join(paths.Store, dir)); err != nil {
		t.Fatalf("artifact %s removed while work still references it: %v", dir, err)
	}
}
