package app

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
)

// ENV-ROOTS fixtures: foo 1.0.0 and foo 2.0.0 both ship payload/bin/tool,
// installed into different profiles. Each profile's env root must carry
// its own version's link; the global farm must resolve through the single
// .farm/current symlink so a profile switch is one flip, not a rewrite.

type envRootsFixture struct {
	paths platform.AppPaths
	db    domain.Database
	foo1  domain.InstalledPackage
	foo2  domain.InstalledPackage
	gen1  string // work's empty creation generation
}

func writeEnvRootsToolPackage(t *testing.T, paths platform.AppPaths, version, hashFill string) domain.InstalledPackage {
	t.Helper()
	hash := strings.Repeat(hashFill, 64)
	dir := store.PackageDirectory(hash, "foo", version)
	root := filepath.Join(paths.Store, dir)
	if err := os.MkdirAll(filepath.Join(root, "payload", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "[package]\nname = \"foo\"\nversion = \"" + version + "\"\nplatform = \"all\"\narchitecture = \"all\"\ndependencies = []\nentrypoints = [\"payload/bin/tool\"]\n"
	payload := []byte("#!/bin/sh\necho foo-" + version + "\n")
	digest := sha256.Sum256(payload)
	checksums := []byte(hex.EncodeToString(digest[:]) + "  payload/bin/tool\n")
	files := map[string]struct {
		data []byte
		mode os.FileMode
	}{
		"package.toml":     {[]byte(manifest), 0o644},
		"checksums.sha256": {checksums, 0o644},
		"payload/bin/tool": {payload, 0o755},
	}
	for rel, f := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.WriteFile(p, f.data, f.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	manifestSum := sha256.Sum256([]byte(manifest))
	checksumsSum := sha256.Sum256(checksums)
	return domain.InstalledPackage{
		Name: "foo", Version: version, Hash: hash,
		ManifestHash: hex.EncodeToString(manifestSum[:]), ChecksumsHash: hex.EncodeToString(checksumsSum[:]),
		Dir: dir, Source: "main",
		Files:        []string{"checksums.sha256", "package.toml", "payload/bin/tool"},
		Entrypoints:  []string{"payload/bin/tool"},
		Dependencies: []string{},
		Modes:        map[string]uint32{"payload/bin/tool": 0o755},
	}
}

func envRootsSetup(t *testing.T) *envRootsFixture {
	t.Helper()
	paths := rawPathTestPaths(t)
	if _, err := config.LoadSettings(paths); err != nil {
		t.Fatalf("initialize config: %v", err)
	}
	if err := InstallProfile(paths, "work"); err != nil {
		t.Fatalf("InstallProfile work: %v", err)
	}
	gen1, err := profilefiles.ReadCurrent(paths.Profiles, "work.toml")
	if err != nil || gen1 == "" {
		t.Fatalf("ReadCurrent work gen1 = %q, %v", gen1, err)
	}
	fx := &envRootsFixture{paths: paths, gen1: gen1}
	fx.foo1 = writeEnvRootsToolPackage(t, paths, "1.0.0", "1")
	fx.foo2 = writeEnvRootsToolPackage(t, paths, "2.0.0", "2")
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	db.Artifacts[fx.foo1.Dir] = fx.foo1
	db.Artifacts[fx.foo2.Dir] = fx.foo2
	fx.db = db
	return fx
}

func (fx *envRootsFixture) reloadDB(t *testing.T) {
	t.Helper()
	db, err := store.LoadDatabase(fx.paths.Database)
	if err != nil {
		t.Fatal(err)
	}
	// Commits persist artifacts, but a fixture artifact a commit did not
	// reference must survive in-memory for later commits.
	for dir, pkg := range fx.db.Artifacts {
		if _, ok := db.Artifacts[dir]; !ok {
			db.Artifacts[dir] = pkg
		}
	}
	fx.db = db
}

func (fx *envRootsFixture) profileSettings(t *testing.T, name string) domain.Settings {
	t.Helper()
	s, err := config.LoadNamedSettings(fx.paths, name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (fx *envRootsFixture) commitFoo(t *testing.T, profile string, pkg domain.InstalledPackage, oldActive, newActive domain.Settings) {
	t.Helper()
	targetOld := fx.profileSettings(t, profile)
	targetNew := config.CloneSettings(targetOld)
	targetNew.Enabled = []string{"foo#" + pkg.Version}
	plan := newPackagePlanWithOptions(ExecutionOptions{})
	plan.Resolved["foo"] = pkg
	plan.DeclarationDeltas = append(plan.DeclarationDeltas, profileDeclarationDelta{Name: "foo", Version: pkg.Version})
	if err := commitPackagePlan(fx.paths, fx.db, plan, targetOld, targetNew, oldActive, newActive, false); err != nil {
		t.Fatalf("commit %s into %s: %v", pkg.Version, profile, err)
	}
	fx.reloadDB(t)
}

func (fx *envRootsFixture) envBin(t *testing.T, profile string) string {
	t.Helper()
	p, err := profilefiles.EnvBinPath(fx.paths.Profiles, profile+".toml")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (fx *envRootsFixture) payloadPath(pkg domain.InstalledPackage) string {
	return filepath.Join(fx.paths.Store, pkg.Dir, "payload", "bin", "tool")
}

func (fx *envRootsFixture) assertEnvLink(t *testing.T, profile string, pkg domain.InstalledPackage) {
	t.Helper()
	gen, err := profilefiles.ReadCurrent(fx.paths.Profiles, profile+".toml")
	if err != nil || gen == "" {
		t.Fatalf("ReadCurrent %s = %q, %v", profile, gen, err)
	}
	wantLauncher, err := profilefiles.LauncherPath(fx.paths.Profiles, profile+".toml", gen, "tool")
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(fx.envBin(t, profile), "tool")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("env link %s: %v", link, err)
	}
	if target != wantLauncher {
		t.Fatalf("%s env/tool -> %q, want its generation launcher %q", profile, target, wantLauncher)
	}
	launcherRaw, err := os.ReadFile(wantLauncher)
	if err != nil {
		t.Fatalf("read %s launcher: %v", profile, err)
	}
	if !strings.Contains(string(launcherRaw), fx.payloadPath(pkg)) {
		t.Fatalf("%s launcher does not exec payload %q:\n%s", profile, fx.payloadPath(pkg), launcherRaw)
	}
}

func (fx *envRootsFixture) farmTarget(t *testing.T) string {
	t.Helper()
	target, err := os.Readlink(filepath.Join(fx.paths.Bin, "tool"))
	if err != nil {
		t.Fatalf("farm tool link: %v", err)
	}
	return target
}

// farmResolved returns the fully resolved farm target: the active
// profile's generation launcher (a regular script). Payload identity
// is asserted via assertEnvLink's launcher-content check.
func (fx *envRootsFixture) farmResolved(t *testing.T) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(filepath.Join(fx.paths.Bin, "tool"))
	if err != nil {
		t.Fatalf("resolve farm tool: %v", err)
	}
	return resolved
}

func (fx *envRootsFixture) farmCurrent(t *testing.T) string {
	t.Helper()
	target, err := os.Readlink(profilefiles.FarmCurrentPath(fx.paths.Profiles))
	if err != nil {
		t.Fatalf("read farm current: %v", err)
	}
	return target
}

// assertFarmResolvesToProfile checks the farm resolves (through
// .farm/current and the profile env root) to the profile's current
// generation launcher for tool.
func (fx *envRootsFixture) assertFarmResolvesToProfile(t *testing.T, profile string) {
	t.Helper()
	gen, err := profilefiles.ReadCurrent(fx.paths.Profiles, profile+".toml")
	if err != nil || gen == "" {
		t.Fatalf("ReadCurrent %s = %q, %v", profile, gen, err)
	}
	wantLauncher, err := profilefiles.LauncherPath(fx.paths.Profiles, profile+".toml", gen, "tool")
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.farmResolved(t); got != wantLauncher {
		t.Fatalf("farm resolves to %q, want %s generation launcher %q", got, profile, wantLauncher)
	}
}

// farmTreeState captures every farm-visible link target: global bin
// links plus the current flip target. Used to prove non-active commits
// leave the farm untouched.
func (fx *envRootsFixture) farmTreeState(t *testing.T) map[string]string {
	t.Helper()
	state := map[string]string{}
	entries, err := os.ReadDir(fx.paths.Bin)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(fx.paths.Bin, e.Name()))
		if err != nil {
			t.Fatalf("farm entry %s not a link: %v", e.Name(), err)
		}
		state["bin/"+e.Name()] = target
	}
	if target, err := os.Readlink(profilefiles.FarmCurrentPath(fx.paths.Profiles)); err == nil {
		state["current"] = target
	}
	return state
}

func TestEnvRootsCoexistAndSwitchFlipsOnlyCurrent(t *testing.T) {
	fx := envRootsSetup(t)
	defaultEmpty := fx.profileSettings(t, "default")

	// 1. Non-active install: work gets foo 1.0.0 in its own env root;
	// the farm (active = empty default) has no tool and no flip yet.
	fx.commitFoo(t, "work", fx.foo1, defaultEmpty, defaultEmpty)
	fx.assertEnvLink(t, "work", fx.foo1)
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "tool")); !os.IsNotExist(err) {
		t.Fatalf("farm tool exists after non-active install (err=%v)", err)
	}
	if _, err := os.Lstat(profilefiles.FarmCurrentPath(fx.paths.Profiles)); !os.IsNotExist(err) {
		t.Fatalf("farm current exists before any active switch (err=%v)", err)
	}

	// 2. Active install into default: foo 2.0.0. Farm appears pointing
	// through current at default's env root; work's root is untouched.
	defaultFoo2 := config.CloneSettings(defaultEmpty)
	defaultFoo2.Enabled = []string{"foo#2.0.0"}
	fx.commitFoo(t, "default", fx.foo2, defaultEmpty, defaultFoo2)
	fx.assertEnvLink(t, "default", fx.foo2)
	fx.assertEnvLink(t, "work", fx.foo1)
	wantThrough := profilefiles.FarmLinkTarget(fx.paths.Profiles, "tool")
	if got := fx.farmTarget(t); got != wantThrough {
		t.Fatalf("farm tool -> %q, want through-current %q", got, wantThrough)
	}
	fx.assertFarmResolvesToProfile(t, "default")
	defaultEnvRoot, err := profilefiles.EnvRootPath(fx.paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.farmCurrent(t); got != defaultEnvRoot {
		t.Fatalf("farm current -> %q, want default env root %q", got, defaultEnvRoot)
	}

	// 3. profiles use work: the farm link STRING must not change (one
	// flip of `current` only), resolution switches to foo 1.0.0, and
	// default's env root still carries foo 2.0.0.
	farmBefore := fx.farmTarget(t)
	if err := UseProfile(fx.paths, "work"); err != nil {
		t.Fatalf("UseProfile work: %v", err)
	}
	fx.reloadDB(t)
	if got := fx.farmTarget(t); got != farmBefore {
		t.Fatalf("farm tool string changed on switch: %q -> %q (want flip-only)", farmBefore, got)
	}
	workEnvRoot, err := profilefiles.EnvRootPath(fx.paths.Profiles, "work.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.farmCurrent(t); got != workEnvRoot {
		t.Fatalf("farm current after use -> %q, want work env root %q", got, workEnvRoot)
	}
	fx.assertFarmResolvesToProfile(t, "work")
	fx.assertEnvLink(t, "work", fx.foo1)
	fx.assertEnvLink(t, "default", fx.foo2)

	// 4. Non-active commit (default -> foo 1.0.0) while work is active:
	// farm tree (bin links + current) byte-identical afterwards.
	workActive := fx.profileSettings(t, "work")
	before := fx.farmTreeState(t)
	fx.commitFoo(t, "default", fx.foo1, workActive, workActive)
	after := fx.farmTreeState(t)
	if len(before) != len(after) {
		t.Fatalf("farm tree changed size on non-active commit: %v -> %v", before, after)
	}
	for k := range before {
		if before[k] != after[k] {
			t.Fatalf("farm tree changed on non-active commit: %s %q -> %q", k, before[k], after[k])
		}
	}
	fx.assertEnvLink(t, "default", fx.foo1)
	fx.assertFarmResolvesToProfile(t, "work")
	if got := fx.farmCurrent(t); got != workEnvRoot {
		t.Fatalf("farm current moved on non-active commit: %q, want %q", got, workEnvRoot)
	}
}

func TestEnvRootsRollbackActiveProfileUpdatesFarmAndEnv(t *testing.T) {
	fx := envRootsSetup(t)
	defaultEmpty := fx.profileSettings(t, "default")
	workFoo1 := config.CloneSettings(fx.profileSettings(t, "work"))
	workFoo1.Enabled = []string{"foo#1.0.0"}
	// Active profile is default; make work active first via a commit
	// pass-through UseProfile after installing into work.
	fx.commitFoo(t, "work", fx.foo1, defaultEmpty, defaultEmpty)
	if err := UseProfile(fx.paths, "work"); err != nil {
		t.Fatalf("UseProfile work: %v", err)
	}
	fx.reloadDB(t)
	fx.assertFarmResolvesToProfile(t, "work")
	// Rollback to the empty creation generation: tool leaves both the
	// env root and the farm.
	if err := RollbackProfileWithPlan(fx.paths, "work", fx.gen1, nil); err != nil {
		t.Fatalf("RollbackProfileWithPlan: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(fx.paths.Bin, "tool")); !os.IsNotExist(err) {
		t.Fatalf("farm tool survived rollback (err=%v)", err)
	}
	if _, err := os.Lstat(filepath.Join(fx.envBin(t, "work"), "tool")); !os.IsNotExist(err) {
		t.Fatalf("work env/tool survived rollback (err=%v)", err)
	}
}

func TestEnvRootsLegacyFarmOnlyMaterializesOnFirstCommit(t *testing.T) {
	fx := envRootsSetup(t)
	defaultEmpty := fx.profileSettings(t, "default")
	defaultFoo1 := config.CloneSettings(defaultEmpty)
	defaultFoo1.Enabled = []string{"foo#1.0.0"}
	fx.commitFoo(t, "default", fx.foo1, defaultEmpty, defaultFoo1)
	resolvedBefore := fx.farmResolved(t)
	// Simulate a pre-upgrade install: farm link points straight at the
	// launcher, no env root, no .farm/current.
	gen, err := profilefiles.ReadCurrent(fx.paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := profilefiles.LauncherPath(fx.paths.Profiles, "default.toml", gen, "tool")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(fx.paths.Profiles, "default", "env")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(profilefiles.FarmRootPath(fx.paths.Profiles)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(fx.paths.Bin, "tool")); err != nil {
		t.Fatal(err)
	}
	if err := mustSymlink(t, launcher, filepath.Join(fx.paths.Bin, "tool")); err != nil {
		t.Fatal(err)
	}

	// First post-upgrade mutating op (`profiles use` of the already
	// active profile) materializes the env root; farm keeps resolving
	// to the identical payload under the through-current shape.
	if err := UseProfile(fx.paths, "default"); err != nil {
		t.Fatalf("UseProfile default (legacy materialization): %v", err)
	}
	fx.reloadDB(t)
	fx.assertEnvLink(t, "default", fx.foo1)
	if got := fx.farmResolved(t); got != resolvedBefore {
		t.Fatalf("farm resolved payload changed by materialization: %q -> %q", resolvedBefore, got)
	}
	wantThrough := profilefiles.FarmLinkTarget(fx.paths.Profiles, "tool")
	if got := fx.farmTarget(t); got != wantThrough {
		t.Fatalf("farm tool after materialization -> %q, want through-current %q", got, wantThrough)
	}
	defaultEnvRoot, err := profilefiles.EnvRootPath(fx.paths.Profiles, "default.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.farmCurrent(t); got != defaultEnvRoot {
		t.Fatalf("farm current after materialization -> %q, want %q", got, defaultEnvRoot)
	}
	names := []string{}
	entries, err := os.ReadDir(fx.paths.Bin)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) != 1 || names[0] != "tool" {
		t.Fatalf("farm names after materialization = %v, want [tool]", names)
	}
}

func mustSymlink(t *testing.T, target, path string) error {
	t.Helper()
	return os.Symlink(target, path)
}

func TestEnvRootsShellenvOrdersEnvBeforeFarm(t *testing.T) {
	fx := envRootsSetup(t)
	work := fx.profileSettings(t, "work")
	envBin := fx.envBin(t, "work")
	for _, shell := range []string{"bash", "zsh", "fish"} {
		out := renderShellenv(t, fx.paths, work, fx.db, shell)
		if !strings.Contains(out, envBin) {
			t.Errorf("%s shellenv omits active env bin %q:\n%s", shell, envBin, out)
		}
		if !strings.Contains(out, fx.paths.Bin) {
			t.Errorf("%s shellenv omits farm bin %q:\n%s", shell, fx.paths.Bin, out)
		}
		// Both blocks prepend; env bin is emitted after the farm block
		// so it lands first in the final PATH.
		if strings.Index(out, envBin) < strings.Index(out, fx.paths.Bin) {
			t.Errorf("%s shellenv env bin block precedes farm block (env must win PATH order):\n%s", shell, out)
		}
	}
}

// ENV-ROOTS M-1 (police must-fix): switching to a legacy profile whose
// env root was never materialized must populate that root in the SAME
// journaled switch — before `current` flips to it — so the farm fully
// resolves to the destination profile immediately after `profiles use`,
// with no follow-up mutating op. Pre-fix this dangles: BuildEnvLinkChanges
// returned nil on switch and only the flip was journaled.
func TestEnvRootsLegacySwitchToNonActiveMaterializes(t *testing.T) {
	fx := envRootsSetup(t)
	defaultEmpty := fx.profileSettings(t, "default")
	// B = work, sealed at foo 1.0.0 while non-active, then its env root
	// is deleted (pre-upgrade profile: generation exists, root never built).
	fx.commitFoo(t, "work", fx.foo1, defaultEmpty, defaultEmpty)
	defaultFoo2 := config.CloneSettings(defaultEmpty)
	defaultFoo2.Enabled = []string{"foo#2.0.0"}
	fx.commitFoo(t, "default", fx.foo2, defaultEmpty, defaultFoo2)
	fx.assertFarmResolvesToProfile(t, "default")
	if err := os.RemoveAll(filepath.Join(fx.paths.Profiles, "work", "env")); err != nil {
		t.Fatal(err)
	}

	if err := UseProfile(fx.paths, "work"); err != nil {
		t.Fatalf("UseProfile(work) legacy switch: %v", err)
	}
	fx.reloadDB(t)

	workEnvRoot, err := profilefiles.EnvRootPath(fx.paths.Profiles, "work.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.farmCurrent(t); got != workEnvRoot {
		t.Fatalf("farm current -> %q, want work env root %q", got, workEnvRoot)
	}
	// Immediately resolvable in the same invocation: env root populated
	// from work's sealed generation, farm chain lands on its launcher,
	// and the launcher execs foo 1.0.0's payload.
	fx.assertEnvLink(t, "work", fx.foo1)
	fx.assertFarmResolvesToProfile(t, "work")
	if got := fx.farmTarget(t); got != profilefiles.FarmLinkTarget(fx.paths.Profiles, "tool") {
		t.Fatalf("farm tool -> %q, want through-current", got)
	}
	// Default's env root is untouched by the switch.
	fx.assertEnvLink(t, "default", fx.foo2)
}

// Stale variant: B's env root exists but carries old-generation/wrong
// links (and a managed orphan). The switch must sync B's root to its
// current sealed generation in the same operation.
func TestEnvRootsStaleSwitchSyncsInSameOp(t *testing.T) {
	fx := envRootsSetup(t)
	defaultEmpty := fx.profileSettings(t, "default")
	fx.commitFoo(t, "work", fx.foo1, defaultEmpty, defaultEmpty)
	defaultFoo2 := config.CloneSettings(defaultEmpty)
	defaultFoo2.Enabled = []string{"foo#2.0.0"}
	fx.commitFoo(t, "default", fx.foo2, defaultEmpty, defaultFoo2)

	// Corrupt B's env root: tool points at foo 2.0.0's payload (managed
	// shape, wrong version), plus a managed orphan name.
	envBin := fx.envBin(t, "work")
	if err := os.Remove(filepath.Join(envBin, "tool")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fx.payloadPath(fx.foo2), filepath.Join(envBin, "tool")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fx.payloadPath(fx.foo2), filepath.Join(envBin, "orphan")); err != nil {
		t.Fatal(err)
	}

	if err := UseProfile(fx.paths, "work"); err != nil {
		t.Fatalf("UseProfile(work) stale switch: %v", err)
	}
	fx.reloadDB(t)
	fx.assertEnvLink(t, "work", fx.foo1)
	fx.assertFarmResolvesToProfile(t, "work")
	if _, err := os.Lstat(filepath.Join(envBin, "orphan")); !os.IsNotExist(err) {
		t.Fatalf("stale env orphan survived switch sync (err=%v)", err)
	}
}

// Same defect class on rollback: rolling the ACTIVE profile back to an
// earlier sealed generation with a missing env root must materialize
// that generation's links in the rollback transaction itself.
func TestEnvRootsRollbackMaterializesMissingEnvRoot(t *testing.T) {
	fx := envRootsSetup(t)
	defaultEmpty := fx.profileSettings(t, "default")
	fx.commitFoo(t, "work", fx.foo1, defaultEmpty, defaultEmpty)
	if err := UseProfile(fx.paths, "work"); err != nil {
		t.Fatalf("UseProfile work: %v", err)
	}
	fx.reloadDB(t)
	genFoo1, err := profilefiles.ReadCurrent(fx.paths.Profiles, "work.toml")
	if err != nil || genFoo1 == "" {
		t.Fatalf("ReadCurrent genFoo1 = %q, %v", genFoo1, err)
	}
	workFoo1 := fx.profileSettings(t, "work")
	workFoo2 := config.CloneSettings(workFoo1)
	workFoo2.Enabled = []string{"foo#2.0.0"}
	fx.commitFoo(t, "work", fx.foo2, workFoo1, workFoo2)
	fx.assertEnvLink(t, "work", fx.foo2)

	if err := os.RemoveAll(filepath.Join(fx.paths.Profiles, "work", "env")); err != nil {
		t.Fatal(err)
	}
	if err := RollbackProfileWithPlan(fx.paths, "work", genFoo1, nil); err != nil {
		t.Fatalf("RollbackProfileWithPlan to foo1 generation: %v", err)
	}
	fx.assertEnvLink(t, "work", fx.foo1)
	fx.assertFarmResolvesToProfile(t, "work")
}

// Discriminating M-1 scenario: removing the ACTIVE profile flips the
// farm to the surviving profile, which is NOT the commit target — the
// pre-fix RemoveProfile journal contained only the farm flip and the
// removed profile's env deletions, never the survivor's env-root
// materialization. With the survivor's env root missing (legacy), the
// flipped `current` dangled until a later mutating bootstrap. The
// survivor root must materialize from its sealed generation in the
// same removal transaction, before the flip.
func TestEnvRootsRemoveActiveFlipMaterializesSurvivor(t *testing.T) {
	fx := envRootsSetup(t)
	defaultEmpty := fx.profileSettings(t, "default")
	fx.commitFoo(t, "work", fx.foo1, defaultEmpty, defaultEmpty)
	defaultFoo2 := config.CloneSettings(defaultEmpty)
	defaultFoo2.Enabled = []string{"foo#2.0.0"}
	fx.commitFoo(t, "default", fx.foo2, defaultEmpty, defaultFoo2)
	fx.assertFarmResolvesToProfile(t, "default")

	// Survivor (work) env root missing, as on a pre-upgrade install.
	if err := os.RemoveAll(filepath.Join(fx.paths.Profiles, "work", "env")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveProfile(fx.paths, "default"); err != nil {
		t.Fatalf("RemoveProfile(default): %v", err)
	}

	workEnvRoot, err := profilefiles.EnvRootPath(fx.paths.Profiles, "work.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.farmCurrent(t); got != workEnvRoot {
		t.Fatalf("farm current -> %q, want survivor work env root %q", got, workEnvRoot)
	}
	fx.assertEnvLink(t, "work", fx.foo1)
	fx.assertFarmResolvesToProfile(t, "work")
	if _, err := os.Lstat(filepath.Join(fx.paths.Profiles, "default")); !os.IsNotExist(err) {
		t.Fatalf("removed profile tree remains (err=%v)", err)
	}
}
