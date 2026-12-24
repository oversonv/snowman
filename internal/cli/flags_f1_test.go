package cli

import (
	"context"
	"os"
	"strings"
	"testing"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

// Flags lane F1 (spec 02 §A/§B.2-§B.5/§D): parsing, per-command gating,
// gate flips, per-command help, and unknown-flag did-you-mean.

func parseError(t *testing.T, argv []string) error {
	t.Helper()
	_, err := parseArguments(argv)
	if err == nil {
		t.Fatalf("parseArguments(%v) succeeded, want error", argv)
	}
	appErr, ok := apperrors.As(err)
	if !ok {
		t.Fatalf("parseArguments(%v) error %T is not an AppError", argv, err)
	}
	if appErr.Code != "invalid_args" {
		t.Fatalf("parseArguments(%v) code = %q, want invalid_args", argv, appErr.Code)
	}
	return err
}

func TestParseArgumentsSurfaceFlags(t *testing.T) {
	options, err := parseArguments([]string{"--no-deps", "--reinstall", "--force", "-q", "--no-color", "env", "install", "main#hello#latest"})
	if err != nil {
		t.Fatalf("parseArguments: %v", err)
	}
	if !options.noDeps || !options.reinstall || !options.force || !options.quiet || !options.noColor {
		t.Fatalf("new flags not recorded: %+v", options)
	}
	if strings.Join(options.positional, " ") != "env install main#hello#latest" {
		t.Fatalf("positional = %q", options.positional)
	}

	// --quiet long form and -q dedupe (one mark for both spellings).
	options, err = parseArguments([]string{"--quiet"})
	if err != nil || !options.quiet {
		t.Fatalf("--quiet parse = (%+v, %v)", options, err)
	}
	if err := parseError(t, []string{"-q", "--quiet"}); !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("-q --quiet error = %v, want duplicate", err)
	}
	// Duplicates and inline (=value) rejection follow the existing case style.
	if err := parseError(t, []string{"--no-deps", "--no-deps"}); !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("duplicate --no-deps error = %v", err)
	}
	for _, argv := range [][]string{
		{"--no-deps=1"}, {"--reinstall=1"}, {"--force=1"}, {"--quiet=1"}, {"--no-color=1"},
	} {
		if err := parseError(t, argv); !strings.Contains(err.Error(), argv[0]) {
			t.Errorf("%v error = %v, want invalid_args naming the token", argv, err)
		}
	}
	// Unknown flags stay unknown.
	if _, err := parseArguments([]string{"--nodeps"}); err == nil {
		t.Fatal("--nodeps should stay unknown")
	}
}

// TestNewFlagGatingMatrix pins the spec §A acceptance matrix at the
// gate: rejected combinations fail with unsupported_option naming the
// flag; accepted ones fall through to the next validation stage (a
// different, non-gate error proves the gate did not fire).
func TestNewFlagGatingMatrix(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_ = sandboxPathsForHome(t, t.TempDir())

	rejected := []struct {
		argv []string
		flag string
	}{
		{[]string{"--no-deps", "env", "list"}, "--no-deps"},
		{[]string{"--no-deps", "channel", "fetch"}, "--no-deps"},
		{[]string{"--no-deps", "profiles", "list"}, "--no-deps"},
		{[]string{"--reinstall", "env", "list"}, "--reinstall"},
		{[]string{"--reinstall", "profiles", "update"}, "--reinstall"},
		{[]string{"--force", "env", "remove"}, "--force"},
		{[]string{"--force", "channel", "list"}, "--force"},
		{[]string{"--quiet", "env", "catalogs"}, "--quiet"},
		{[]string{"--quiet", "system", "doctor"}, "--quiet"},
		{[]string{"-q", "env", "shellenv", "bash"}, "--quiet"},
		{[]string{"--check", "env", "list"}, "--check"},
		{[]string{"--check", "profiles", "update"}, "--check"},
	}
	for _, tc := range rejected {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), tc.argv)
		})
		if code != 2 {
			t.Errorf("%v exit = %d, want 2; stderr=%s", tc.argv, code, stderr)
			continue
		}
		if want := tc.flag + " is unavailable for this operation"; !strings.Contains(stderr, want) {
			t.Errorf("%v stderr missing %q: %s", tc.argv, want, stderr)
		}
		if !strings.Contains(stderr, "Correction:") {
			t.Errorf("%v stderr missing usage hint: %s", tc.argv, stderr)
		}
	}

	// Accepted: the gate passes, so the run fails (or succeeds) at a
	// later, non-gate stage instead.
	accepted := []struct {
		argv []string
		want string // expected hint/content proving the gate did not fire
	}{
		{[]string{"--no-deps", "env", "install"}, "Correction: expected format: [repo#]package#version"},
		{[]string{"--reinstall", "env", "install"}, "Correction: expected format: [repo#]package#version"},
		{[]string{"--force", "env", "install"}, "Correction: expected format: [repo#]package#version"},
		{[]string{"--no-deps", "env", "remove"}, "Correction: expected format: [repo#]package#version or [repo#]package#latest"},
		{[]string{"--quiet", "env", "why"}, "Correction: expected format: [repo#]package#version"},
		{[]string{"--force", "channel", "install"}, "Missing required CLI arguments"},
	}
	for _, tc := range accepted {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), tc.argv)
		})
		if code != 2 {
			t.Errorf("%v exit = %d, want 2; stderr=%s", tc.argv, code, stderr)
			continue
		}
		if strings.Contains(stderr, "is unavailable for this operation") {
			t.Errorf("%v hit a gate: %s", tc.argv, stderr)
		}
		if !strings.Contains(stderr, tc.want) {
			t.Errorf("%v stderr missing %q: %s", tc.argv, tc.want, stderr)
		}
	}

	// -q accepted on a quiet read-only query: runs to completion.
	code, _ := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"-q", "env", "list"})
	})
	if code != 0 {
		t.Fatalf("-q env list exit = %d, want 0", code)
	}
}

// TestContractFlagPlacement pins the spec §A "Where" tables and the
// B.2/B.3/B.4 gate flips at the contract level (single source of truth).
func TestContractFlagPlacement(t *testing.T) {
	wantNoDeps := map[string]bool{"env install": true, "env remove": true, "profiles update": true}
	wantReinstall := map[string]bool{"env install": true}
	wantForce := map[string]bool{"env install": true, "channel install": true, "channel remove": true}
	wantQuiet := map[string]bool{}
	for _, name := range []string{
		"env install", "env remove", "env update", "env freeze", "env unfreeze",
		"env list", "env list-store", "env search", "env info", "env files", "env owns",
		"env why", "env frozen", "env autoremove",
		"channel install", "channel remove", "channel list", "channel fetch",
		"profiles list", "profiles install", "profiles default", "profiles remove",
		"profiles use", "profiles generations", "profiles show",
		"profiles rollback", "profiles prune", "profiles update", "profiles diff",
		"profiles clone", "profiles edit",
		"store gc", "system self-update", "system spkg-key",
	} {
		wantQuiet[name] = true
	}
	if len(cliCommandDefinitions) != 37 {
		t.Fatalf("command catalog = %d definitions, want 37", len(cliCommandDefinitions))
	}
	for _, definition := range cliCommandDefinitions {
		name := definition.Name
		if definition.NoDeps != wantNoDeps[name] {
			t.Errorf("%s NoDeps = %v, want %v", name, definition.NoDeps, wantNoDeps[name])
		}
		if definition.Reinstall != wantReinstall[name] {
			t.Errorf("%s Reinstall = %v, want %v", name, definition.Reinstall, wantReinstall[name])
		}
		if definition.Force != wantForce[name] {
			t.Errorf("%s Force = %v, want %v", name, definition.Force, wantForce[name])
		}
		if definition.Quiet != wantQuiet[name] {
			t.Errorf("%s Quiet = %v, want %v", name, definition.Quiet, wantQuiet[name])
		}
		if !definition.NoColor {
			t.Errorf("%s NoColor = false, want true (never gated)", name)
		}
		// B.2: --check only on system self-update.
		if want := name == "system self-update"; definition.Check != want {
			t.Errorf("%s Check = %v, want %v", name, definition.Check, want)
		}
	}
	// --yes is gated only where a real confirmation prompt exists:
	// store gc, profiles remove, profiles prune (--gc half).
	for _, definition := range cliCommandDefinitions {
		wantYes := definition.Name == "store gc" || definition.Name == "profiles remove" || definition.Name == "profiles prune"
		if definition.Yes != wantYes {
			t.Errorf("%s Yes = %v, want %v", definition.Name, definition.Yes, wantYes)
		}
	}
	if definition, _ := cliDefinition("profiles update"); !definition.Refresh {
		t.Error("profiles update Refresh = false, want true (spec B.4)")
	}
}

// TestPerCommandHelp covers spec §D: every one of the 37 definitions
// renders command help, and the help entry points route to it.
func TestPerCommandHelp(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	if len(cliCommandDefinitions) != 37 {
		t.Fatalf("command catalog = %d definitions, want 37", len(cliCommandDefinitions))
	}
	for _, definition := range cliCommandDefinitions {
		help := formatCommandHelp(definition, false)
		if strings.Contains(help, "\033[") {
			t.Errorf("%s plain help contains ANSI escapes: %q", definition.Name, help)
		}
		wantUsage := "Usage: snowman " + definition.Name
		if definition.Args != "" {
			wantUsage += " " + definition.Args
		}
		if !strings.Contains(help, wantUsage) {
			t.Errorf("%s help missing usage line %q:\n%s", definition.Name, wantUsage, help)
		}
		if !strings.Contains(help, "Flags:") || !strings.Contains(help, "-h, --help") {
			t.Errorf("%s help missing Flags block:\n%s", definition.Name, help)
		}
		if !strings.Contains(help, "--no-color") {
			t.Errorf("%s help missing --no-color (accepted everywhere)", definition.Name)
		}
		if !strings.Contains(help, "--debug") {
			t.Errorf("%s help missing --debug", definition.Name)
		}
		if definition.Quiet != strings.Contains(help, "-q, --quiet") {
			t.Errorf("%s help -q/--quiet presence = %v, want Quiet=%v", definition.Name, strings.Contains(help, "-q, --quiet"), definition.Quiet)
		}
		if definition.NoDeps && !strings.Contains(help, "--no-deps") {
			t.Errorf("%s help missing --no-deps", definition.Name)
		}
		if definition.Force && !strings.Contains(help, "--force") {
			t.Errorf("%s help missing --force", definition.Name)
		}
		if definition.Check && !strings.Contains(help, "--check") {
			t.Errorf("%s help missing --check", definition.Name)
		}
		if definition.Example != "" && !strings.Contains(help, "Example:") {
			t.Errorf("%s help missing Example block", definition.Name)
		}
	}

	// Entry points route to the command help.
	cases := []struct {
		name  string
		argv  []string
		wants []string
	}{
		{"help group command", []string{"help", "env", "install"}, []string{
			"Usage: snowman env install [<repo>#]<package>#<version>...", "--no-deps", "--reinstall", "--force", "-q, --quiet", "Example:",
		}},
		{"command --help", []string{"env", "install", "--help"}, []string{
			"Usage: snowman env install [<repo>#]<package>#<version>...", "--no-deps", "Example:",
		}},
		{"command -h", []string{"env", "install", "-h"}, []string{
			"Usage: snowman env install [<repo>#]<package>#<version>...", "--reinstall",
		}},
		{"shortcut help topic", []string{"help", "install"}, []string{
			"Usage: snowman env install [<repo>#]<package>#<version>...", "--force",
		}},
		{"shortcut --help", []string{"install", "--help"}, []string{
			"Usage: snowman env install [<repo>#]<package>#<version>...", "-q, --quiet",
		}},
		{"help self-update", []string{"help", "system", "self-update"}, []string{
			"Usage: snowman system self-update [--check]", "--check", "--json",
		}},
		{"top-level self-update --help", []string{"self-update", "--help"}, []string{
			"Usage: snowman system self-update [--check]", "--check", "--json",
		}},
		{"help top-level self-update", []string{"help", "self-update"}, []string{
			"Usage: snowman system self-update [--check]", "--check",
		}},
		{"top-level doctor --help", []string{"doctor", "--help"}, []string{
			"Usage: snowman system doctor", "--json",
		}},
		{"help doctor", []string{"help", "doctor"}, []string{
			"Usage: snowman system doctor",
		}},
		{"top-level clean --help", []string{"clean", "--help"}, []string{
			"Usage: snowman store gc", "-n, --dry-run",
		}},
		{"help clean", []string{"help", "clean"}, []string{
			"Usage: snowman store gc",
		}},
		{"top-level shellenv --help", []string{"shellenv", "--help"}, []string{
			"Usage: snowman env shellenv <bash|zsh|fish>",
		}},
		{"help shellenv", []string{"help", "shellenv"}, []string{
			"Usage: snowman env shellenv <bash|zsh|fish>",
		}},
		{"help store gc", []string{"help", "store", "gc"}, []string{
			"Usage: snowman store gc", "-n, --dry-run", "-y, --yes",
		}},
		{"help env catalogs has no quiet", []string{"help", "env", "catalogs"}, []string{
			"Usage: snowman env catalogs", "--json",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout := captureOutputFile(t, &os.Stdout, func() int {
				return runCLI(context.Background(), tc.argv)
			})
			if code != 0 {
				t.Fatalf("%v exit = %d, want 0; stdout=%s", tc.argv, code, stdout)
			}
			for _, want := range tc.wants {
				if !strings.Contains(stdout, want) {
					t.Errorf("%v stdout missing %q:\n%s", tc.argv, want, stdout)
				}
			}
			if tc.name == "help env catalogs has no quiet" && strings.Contains(stdout, "-q, --quiet") {
				t.Errorf("env catalogs help must not offer --quiet:\n%s", stdout)
			}
		})
	}

	// Group help and bare --help keep their existing shapes.
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"help", "profiles"})
	})
	if code != 0 || !strings.Contains(stdout, "profiles rollback") || !strings.Contains(stdout, "Usage: snowman profiles <action> [argument]") {
		t.Fatalf("help profiles = (%d, %q), want group usage", code, stdout)
	}
	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"help", "bogus"})
	})
	if code != 2 || !strings.Contains(stderr, "Unknown command. (bogus)") {
		t.Fatalf("help bogus = (%d, %q), want unknown-topic error", code, stderr)
	}
	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"--help", "bogus"})
	})
	if code != 2 || !strings.Contains(stderr, "Unknown command. (bogus)") {
		t.Fatalf("--help bogus = (%d, %q), want unknown-topic error", code, stderr)
	}
	code, stdout = captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"help"})
	})
	if code != 0 || stdout != formatUsage(false)+"\n" {
		t.Fatalf("bare help changed: code=%d", code)
	}
	code, stdout = captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--help"})
	})
	if code != 0 || stdout != formatUsage(false)+"\n" {
		t.Fatalf("bare --help changed: code=%d", code)
	}
	// Unknown grouped topics are reported as unknown subcommands.
	code, stderr = captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"help", "env", "bogus"})
	})
	if code != 2 || !strings.Contains(stderr, "Unknown subcommand. (env: bogus)") {
		t.Fatalf("help env bogus = (%d, %q), want unknown-subcommand error", code, stderr)
	}
}

// TestNewFlagsRejectHelpVersionCombinations pins the five help/version/
// completion combination guards (the validation precedent, SPKG/2 channel schema).
func TestNewFlagsRejectHelpVersionCombinations(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	cases := [][]string{
		{"--no-deps", "--help"},
		{"--reinstall", "--version"},
		{"--force", "help"},
		{"-q", "completion", "bash"},
		{"--no-color", "version"},
	}
	for _, argv := range cases {
		code, stderr := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), argv)
		})
		if code != 2 || !strings.Contains(stderr, "Invalid CLI argument") {
			t.Errorf("%v = (%d, %q), want invalid_args exit 2", argv, code, stderr)
		}
	}
}

// TestUnknownFlagDidYouMean pins spec §B.5: near-miss tokens gain one
// suggestion line after the standard hint; far tokens keep byte-identical
// output (the existing pins in cli_usage_test.go cover --invalidflag/-z;
// --no-reqimuirements is the spec's "no match" example).
func TestUnknownFlagDidYouMean(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{"env", "list", "--no-dependency"})
	})
	want := "Error: Unknown flag. (--no-dependency)\n" +
		"    Correction: did you mean --no-deps? (run 'snowman help' for usage)\n"
	if code != 2 || stderr != want {
		t.Fatalf("--no-dependency = (%d, %q), want %q", code, stderr, want)
	}

	for _, token := range []string{"--invalidflag", "-z", "--no-reqimuirements"} {
		argv := []string{"env", "list", token}
		if token == "-z" {
			argv = []string{token, "env", "list"}
		}
		code, stderr := captureOutputFile(t, &os.Stderr, func() int {
			return runCLI(context.Background(), argv)
		})
		want := "Error: Unknown flag. (" + token + ")\n    Correction: run 'snowman help' for usage\n"
		if code != 2 || stderr != want {
			t.Errorf("%v = (%d, %q), want byte-identical %q", argv, code, stderr, want)
		}
	}

	// Unit table for the matcher (unknown_flag only, distance/prefix rules).
	cases := []struct {
		code, detail, want string
	}{
		{"unknown_flag", "--no-dependency", "--no-deps"},
		{"unknown_flag", "--no-dep", "--no-deps"},
		{"unknown_flag", "--dry-runs", "--dry-run"},
		{"unknown_flag", "--refres", "--refresh"},
		{"unknown_flag", "--invalidflag", ""},
		{"unknown_flag", "--no-reqimuirements", ""},
		{"unknown_flag", "-z", ""},
		{"unknown_flag", "--z", ""},
		{"missing_args", "--no-dependency", ""},
	}
	for _, tc := range cases {
		if got := closestKnownFlag(tc.code, tc.detail); got != tc.want {
			t.Errorf("closestKnownFlag(%q, %q) = %q, want %q", tc.code, tc.detail, got, tc.want)
		}
	}
}

// TestCheckRejectedOnMetaPaths pins police M-1 (spec §B.2): the
// early-return meta handlers (--help/-h/--version/help/version/
// completion) and the bare no-command path run before the per-command
// gate, so they must reject --check with the same unsupported_option
// code and phrasing; nothing may print on stdout.
func TestCheckRejectedOnMetaPaths(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	cases := []struct {
		name string
		argv []string
	}{
		{"check with --help", []string{"--check", "--help"}},
		{"check with -h", []string{"--check", "-h"}},
		{"check with --version", []string{"--check", "--version"}},
		{"check with help command", []string{"--check", "help"}},
		{"check with version command", []string{"--check", "version"}},
		{"check with completion", []string{"--check", "completion", "bash"}},
		{"bare check", []string{"--check"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCaptureBoth(t, tc.argv)
			if code != 2 {
				t.Fatalf("%v exit = %d, want 2; stderr=%s", tc.argv, code, stderr)
			}
			if stdout != "" {
				t.Fatalf("%v stdout = %q, want empty (no help/version/completion output)", tc.argv, stdout)
			}
			if want := "Error: Requested option is not supported for this command."; !strings.Contains(stderr, want) {
				t.Errorf("%v stderr missing headline %q: %s", tc.argv, want, stderr)
			}
			if want := "--check is unavailable for this operation"; !strings.Contains(stderr, want) {
				t.Errorf("%v stderr missing detail %q: %s", tc.argv, want, stderr)
			}
			if !strings.Contains(stderr, "Correction: run 'snowman help' for usage") {
				t.Errorf("%v stderr missing usage hint: %s", tc.argv, stderr)
			}
		})
	}

	// The normal-command gate is unchanged: same code, same phrasing.
	code, _, stderr := runCaptureBoth(t, []string{"--check", "env", "list"})
	if code != 2 || !strings.Contains(stderr, "--check is unavailable for this operation") {
		t.Fatalf("--check env list = (%d, %q), want unchanged gate", code, stderr)
	}
	// system self-update accepts --check: the run passes the gate and
	// fails later on arity instead (no network involved; the end-to-end
	// dispatch path is covered by TestJSONSelfUpdateErrorPurity).
	code, _, stderr = runCaptureBoth(t, []string{"--check", "system", "self-update", "extra", "args"})
	if code != 2 || !strings.Contains(stderr, "Too many CLI arguments") {
		t.Fatalf("--check system self-update = (%d, %q), want gate pass then arity error", code, stderr)
	}
	if strings.Contains(stderr, "--check is unavailable") {
		t.Fatalf("--check on system self-update hit the gate: %s", stderr)
	}
}

// TestCompletionFlagListGainsNewFlags pins inspect.go's shared list:
// the five new flags plus --gc and --check (spec §D).
func TestCompletionFlagListGainsNewFlags(t *testing.T) {
	longFlags := []string{"no-deps", "reinstall", "force", "quiet", "no-color", "gc", "check"}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		script, err := renderShellCompletion(shell)
		if err != nil {
			t.Fatalf("render %s: %v", shell, err)
		}
		for _, name := range longFlags {
			want := "--" + name
			if shell == "fish" {
				// fish emits long flags as -l '<name>' entries.
				want = "-l '" + name + "'"
			}
			if !strings.Contains(script, want) {
				t.Errorf("%s completion missing flag %q", shell, want)
			}
		}
	}
}
