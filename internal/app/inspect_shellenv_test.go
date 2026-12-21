package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

// INT-07 fixture: one profile package contributing man, zsh, fish and
// bash-completion entries, mirroring the shapes RenderProfileShellEnvironment
// derives from package files.
func shellenvFixture(t *testing.T) (platform.AppPaths, domain.Settings, domain.Database, string) {
	t.Helper()
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	settings := domain.Settings{ProfileName: "default.toml"}
	db := store.EmptyDatabase()
	db.Artifacts = map[string]domain.InstalledPackage{
		"demo-artifact": {
			Name: "demo",
			Dir:  "demo-1.0",
			Files: []string{
				"payload/usr/share/man/man1/demo.1",
				"payload/usr/share/zsh/site-functions/_demo",
				"payload/usr/share/zsh/vendor-completions/_demo2",
				"payload/usr/share/fish/vendor_completions.d/demo.fish",
				"payload/usr/share/fish/completions/demo.fish",
				"payload/usr/share/bash-completion/completions/demo",
				"payload/etc/bash_completion.d/demo",
			},
		},
	}
	db.ProfileClosures = map[string]map[string]string{"default.toml": {"demo": "demo-artifact"}}
	manDir := filepath.Join(paths.Store, "demo-1.0", "payload", "usr", "share", "man")
	return paths, settings, db, manDir
}

func renderShellenv(t *testing.T, paths platform.AppPaths, settings domain.Settings, db domain.Database, shell string) string {
	t.Helper()
	out, err := renderProfileShellEnvironmentForGOOS(paths, settings, db, shell, "linux")
	if err != nil {
		t.Fatalf("%s: %v", shell, err)
	}
	return out
}

// INT-07: every emitted prepend is membership-guarded (bash/zsh
// case-pattern like INT-02, zsh (Ie) fpath test, fish contains), no
// trailing-colon MANPATH construction remains, and compinit refresh
// is emitted for zsh only, guarded by an actual fpath change.
func TestShellEnvironmentIdempotentGuards(t *testing.T) {
	paths, settings, db, manDir := shellenvFixture(t)
	_ = manDir
	cleanPaths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	for _, shell := range []string{"bash", "zsh", "fish"} {
		out := renderShellenv(t, cleanPaths, domain.Settings{ProfileName: "default.toml"}, store.EmptyDatabase(), shell)
		if !strings.Contains(out, cleanPaths.Bin) {
			t.Errorf("%s shellenv omitted managed bin path: %q", shell, out)
		}
	}

	bash := renderShellenv(t, paths, settings, db, "bash")
	for _, want := range []string{
		`case ":${MANPATH-}:" in *":${_snowman_manpath_dir}:") ;; *) export MANPATH="${_snowman_manpath_dir}${MANPATH:+:$MANPATH}"`,
		"unset _snowman_manpath_dir;",
	} {
		if !strings.Contains(bash, want) {
			t.Fatalf("bash shellenv missing guard %q:\n%s", want, bash)
		}

	}
	if strings.Contains(bash, ":${MANPATH-};") || strings.Contains(bash, "compinit") || strings.Contains(bash, "fpath") {
		t.Fatalf("bash shellenv retains unguarded/trailing-colon or zsh-only lines:\n%s", bash)
	}

	zsh := renderShellenv(t, paths, settings, db, "zsh")
	for _, want := range []string{
		`case ":${MANPATH-}:" in *":${_snowman_manpath_dir}:")`,
		"_snowman_fpath_changed=0;",
		"if (( ! ${fpath[(Ie)$_snowman_fpath_dir]} )); then fpath=( $_snowman_fpath_dir $fpath ); _snowman_fpath_changed=1; fi;",
		"if (( _snowman_fpath_changed )); then autoload -Uz compinit 2>/dev/null && compinit -i 2>/dev/null; fi; unset _snowman_fpath_changed;",
	} {
		if !strings.Contains(zsh, want) {
			t.Fatalf("zsh shellenv missing %q:\n%s", want, zsh)
		}
	}
	if strings.Contains(zsh, "compinit -u") || strings.Contains(zsh, "compinit -C") || strings.Contains(zsh, "export _snowman") {
		t.Fatalf("zsh shellenv must use compinit -i only and never export guard state:\n%s", zsh)
	}

	fish := renderShellenv(t, paths, settings, db, "fish")
	for _, want := range []string{
		"if not contains -- ",
		"$MANPATH; set -gx MANPATH ",
		"$fish_complete_path; set -p fish_complete_path ",
	} {
		if !strings.Contains(fish, want) {
			t.Fatalf("fish shellenv missing contains guard %q:\n%s", want, fish)
		}
	}
	if strings.Contains(fish, "man':") || strings.Contains(fish, "compinit") {
		t.Fatalf("fish shellenv retains colon-joined trailing-colon MANPATH:\n%s", fish)
	}
	// Guard variables are cleaned up in every shell.
	for shell, out := range map[string]string{"bash": bash, "zsh": zsh} {
		if strings.Contains(out, "_snowman_manpath_dir=") && !strings.Contains(out, "unset _snowman_manpath_dir;") {
			t.Fatalf("%s shellenv leaks _snowman_manpath_dir:\n%s", shell, out)
		}
	}
}

// INT-07 (functional, bash): evaluating shellenv twice yields each
// MANPATH entry exactly once, preserves pre-existing entries, and
// never produces a trailing empty (CWD) element.
func TestShellEnvironmentBashIdempotentEval(t *testing.T) {
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	paths, settings, db, manDir := shellenvFixture(t)
	out := renderShellenv(t, paths, settings, db, "bash")
	script := filepath.Join(t.TempDir(), "shellenv.sh")
	if err := os.WriteFile(script, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := fmt.Sprintf(`
unset MANPATH
source %q; source %q
echo "MANPATH=[$MANPATH]"
case "$MANPATH" in *:|"") echo "TRAILING-COLON";; esac
echo "count=$(printf '%%s' ":$MANPATH:" | tr ':' '\n' | grep -c %q)"
MANPATH=/existing/man; source %q
echo "with-existing=[$MANPATH]"
echo "count2=$(printf '%%s' ":$MANPATH:" | tr ':' '\n' | grep -c %q)"
`, script, script, manDir, script, manDir)
	cmd := exec.Command(bashPath, "-c", probe)
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash eval: %v\n%s", err, got)
	}
	s := string(got)
	for _, want := range []string{"count=1", "count2=1", "with-existing=[" + manDir + ":/existing/man]"} {
		if !strings.Contains(s, want) {
			t.Fatalf("bash shellenv idempotency missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "TRAILING-COLON") {
		t.Fatalf("bash MANPATH has trailing colon:\n%s", s)
	}
}

// INT-07 (functional, zsh): evaluating shellenv twice yields each
// MANPATH/fpath entry once, and a completion in a newly added fpath
// directory resolves even when shellenv is evaluated AFTER compinit
// (the guarded compinit -i rerun inside the snippet).
func TestShellEnvironmentZshIdempotentAndCompinit(t *testing.T) {
	zshPath, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not available")
	}
	paths, settings, db, manDir := shellenvFixture(t)
	siteFunctions := filepath.Join(paths.Store, "demo-1.0", "payload", "usr", "share", "zsh", "site-functions")
	if err := os.MkdirAll(siteFunctions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siteFunctions, "_demofixture"), []byte("#compdef demofixturecmd\n_demofixture() { _arguments '*: :->args'; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := renderShellenv(t, paths, settings, db, "zsh")
	script := filepath.Join(t.TempDir(), "shellenv.zsh")
	if err := os.WriteFile(script, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := fmt.Sprintf(`
autoload -Uz compinit; compinit -i
unset MANPATH
source %q; source %q
echo "demo=${(Q)_comps[demofixturecmd]:-NONE}"
echo "sf-count=$(print -l $fpath | grep -c %q)"
echo "man-count=$(printf '%%s' ":$MANPATH:" | tr ':' '\n' | grep -c %q)"
echo "leaks=${_snowman_fpath_changed:-unset}/${_snowman_manpath_dir:-unset}"
`, script, script, "site-functions", manDir)
	home := t.TempDir()
	cmd := exec.Command(zshPath, "-f", "-c", probe)
	cmd.Env = append(os.Environ(), "HOME="+home, "ZDOTDIR="+home)
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("zsh eval: %v\n%s", err, got)
	}
	s := string(got)
	for _, want := range []string{"demo=_demofixture", "sf-count=1", "man-count=1", "leaks=unset/unset"} {
		if !strings.Contains(s, want) {
			t.Fatalf("zsh shellenv missing %q:\n%s", want, s)
		}
	}
}

// INT-07 (functional, fish — only where fish exists; absent on the
// Termux device used for development, so this is skipped there and
// fish behavior is covered by TestShellEnvironmentIdempotentGuards).
func TestShellEnvironmentFishIdempotentEval(t *testing.T) {
	fishPath, err := exec.LookPath("fish")
	if err != nil {
		t.Skip("fish not available; fish covered by string guards only")
	}
	paths, settings, db, manDir := shellenvFixture(t)
	out := renderShellenv(t, paths, settings, db, "fish")
	script := filepath.Join(t.TempDir(), "shellenv.fish")
	if err := os.WriteFile(script, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := fmt.Sprintf("set -e MANPATH; source %s; source %s; set -l n 0; for x in $MANPATH; if test \"$x\" = %s; set n (math \"$n + 1\"); end; end; echo \"man-count=$n\"\n",
		shellQuote(script), shellQuote(script), fishQuote(manDir))
	cmd := exec.Command(fishPath, "-c", probe)
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fish eval: %v\n%s", err, got)
	}
	if !strings.Contains(string(got), "man-count=1") {
		t.Fatalf("fish MANPATH not idempotent:\n%s", got)
	}
}
