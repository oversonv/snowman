package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/platform"
)

// sandboxPathsForHome points HOME at home and PREFIX at a fresh temp dir
// before deriving AppPaths. Both are required: on Android PathsForHome
// takes Bin from PREFIX (platform/paths.go), not from HOME, so sandboxing
// HOME alone publishes test commands into the real $PREFIX/bin. On Linux,
// PREFIX is unused for Bin (HOME/.local/bin); it still isolates paths derived
// from the host package prefix.
func sandboxPathsForHome(t *testing.T, home string) AppPaths {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("PREFIX", t.TempDir())
	return platform.PathsForHome(home)
}

// sandboxPaths is sandboxPathsForHome with a fresh temp HOME.
func sandboxPaths(t *testing.T) AppPaths {
	t.Helper()
	return sandboxPathsForHome(t, t.TempDir())
}

func captureOutputFile(t *testing.T, target **os.File, fn func() int) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	orig := *target
	*target = w
	defer func() {
		*target = orig
	}()

	code := fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close pipe reader: %v", err)
	}
	return code, string(data)
}

func TestUnknownCommandSubcommandAndFlagErrorsAreDistinct(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{
			name: "unknown command without arguments",
			argv: []string{"invalidcommandlol67"},
			want: "× Error – Unknown command. (invalidcommandlol67)\n╰─▶ run 'snowman help' for usage\n",
		},
		{
			name: "unknown command with trailing token",
			argv: []string{"invalidcommandlol67", "extra"},
			want: "× Error – Unknown command. (invalidcommandlol67)\n╰─▶ run 'snowman help' for usage\n",
		},
		{
			name: "unknown subcommand",
			argv: []string{"env", "invalidcommandlol67"},
			want: "× Error – Unknown subcommand. (env: invalidcommandlol67)\n╰─▶ run 'snowman help' for usage\n",
		},
		{
			name: "unknown subcommand in another group",
			argv: []string{"channel", "invalidcommandlol67"},
			want: "× Error – Unknown subcommand. (channel: invalidcommandlol67)\n╰─▶ run 'snowman help' for usage\n",
		},
		{
			name: "unknown long flag",
			argv: []string{"env", "list", "--invalidflag"},
			want: "× Error – Unknown flag. (--invalidflag)\n╰─▶ run 'snowman help' for usage\n",
		},
		{
			name: "unknown short flag",
			argv: []string{"-z", "env", "list"},
			want: "× Error – Unknown flag. (-z)\n╰─▶ run 'snowman help' for usage\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stderr := captureOutputFile(t, &os.Stderr, func() int {
				return runCLI(context.Background(), tc.argv)
			})
			if code != 2 {
				t.Fatalf("exit code=%d, want 2; stderr=%q", code, stderr)
			}
			if stderr != tc.want {
				t.Fatalf("stderr mismatch:\ngot:  %q\nwant: %q", stderr, tc.want)
			}
		})
	}
}

func TestFormatUsagePlainAndColored(t *testing.T) {
	plain := formatUsage(false)
	if strings.Contains(plain, "\033[") {
		t.Fatalf("plain usage should not contain ANSI escapes: %q", plain)
	}
	// Short root help (uv-style): one-line synopsis without flag
	// enumeration, group rows instead of the flat command list,
	// shortcuts compressed to one line; full list lives in help all.
	for _, want := range []string{
		"Usage: snowman [options] <command> [argument]",
		"Commands:",
		"env <command>",
		"channel <command>",
		"profiles <command>",
		"store <command>",
		"system <command>",
		"help [topic]",
		"version",
		"shellenv <bash|zsh|fish>",
		"Shortcuts:",
		"  install, remove, update, search, info, show, files, owns, why, rdepends,",
		"Options:",
		"--profile NAME  target an environment profile",
		"Package options:",
		"Output options:",
		"Global options:",
		"-h, --help      show this message and exit",
		"-n, --dry-run  preview supported package changes without writing state",
		"'help all'",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("plain usage missing %q", want)
		}
	}
	// Full flat list (help all) keeps every command row.
	full := formatUsageFull(false)
	if strings.Contains(full, "\033[") {
		t.Fatalf("full usage should not contain ANSI escapes: %q", full)
	}
	for _, want := range []string{
		"Usage: snowman [options] <command> [argument]",
		"help",
		"version",
		"doctor",
		"clean",
		"self-update [--check]",
		"shellenv <bash|zsh|fish>",
		"env search [--installed] [channel#]query...",
		"env info [<repo>#]<package>#<version>",
		"profiles use <name>",
		"profiles show <name> [generation-number|id]",
		"store gc",
		"install [<repo>#]<package>#<version>...",
		"search [--installed] [channel#]query...",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("full usage missing %q", want)
		}
	}

	// Top-level shortcuts are ordinary commands: no Aliases block and
	// no "deprecated alias" labelling for them in help.
	for _, unwanted := range []string{"Aliases:", "deprecated alias for env install", "deprecated alias for env search"} {
		if strings.Contains(plain, unwanted) {
			t.Errorf("plain usage must not contain %q", unwanted)
		}
	}

	colored := formatUsage(true)
	for _, ansi := range []string{
		"\033[" + colorUsageHeading + "m",
		"\033[" + colorUsageCyan + "m",
		"\033[" + colorUsageBright + "m",
		"\033[" + colorUsageGray + "m",
		resetColor,
	} {
		if !strings.Contains(colored, ansi) {
			t.Errorf("colored usage missing ANSI sequence %q", ansi)
		}
	}
}

func TestRootHelpUsesAlignedIndentedColumns(t *testing.T) {
	t.Setenv("COLUMNS", "80")
	plain := formatUsage(false)
	for _, want := range []string{
		"  env <command>               install, remove, list, list-store, search,",
		"  completion <bash|zsh|fish>  generate shell completion",
		"  --profile NAME  target an environment profile",
		"  install, remove, update, search, info, show, files, owns, why, rdepends,",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("root help missing aligned row %q", want)
		}
	}
}

func TestRunCLIUsageAndHelp(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	expected := formatUsage(false) + "\n"

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI(context.Background(), []string{})
	})
	if code != 2 {
		t.Fatalf("no-args exit code = %d, want 2", code)
	}
	if stderr != expected {
		t.Fatalf("no-args stderr mismatch:\ngot:\n%s\nwant:\n%s", stderr, expected)
	}

	for _, argv := range [][]string{{"help"}, {"--help"}, {"-h"}} {
		code, stdout := captureOutputFile(t, &os.Stdout, func() int {
			return runCLI(context.Background(), argv)
		})
		if code != 0 {
			t.Fatalf("%v exit code = %d, want 0", argv, code)
		}
		if stdout != expected {
			t.Fatalf("%v stdout mismatch:\ngot:\n%s\nwant:\n%s", argv, stdout, expected)
		}
	}

	// `help all` is the full flat command list.
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"help", "all"})
	})
	if code != 0 || stdout != formatUsageFull(false)+"\n" {
		t.Fatalf("help all = (%d, %q), want full usage", code, stdout)
	}
}

func TestEmbeddedMetadataVersionOutput(t *testing.T) {
	metadata, err := loadMetadata()
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Name != "snowman" || metadata.Version != "2.2.2" || metadata.Status != "release" || metadata.Date != "2026-12-23" {
		t.Fatalf("unexpected embedded metadata: %#v", metadata)
	}
	// QUAL-06 defense in depth: scripts/check-release-version.sh is the
	// primary pre-build gate; when a release tag is supplied via env
	// (release workflow), the embedded version must match it too.
	if tag := os.Getenv("SNOWMAN_RELEASE_TAG"); tag != "" {
		if got := strings.TrimPrefix(tag, "v"); got != metadata.Version {
			t.Fatalf("release tag %q (version %s) != embedded version %s", tag, got, metadata.Version)
		}
	}
	var output bytes.Buffer
	if err := renderVersion(&output); err != nil {
		t.Fatal(err)
	}
	want := "name: snowman\nversion: 2.2.2\nstatus: release\ndate: 2026-12-23\n"
	if output.String() != want {
		t.Fatalf("unexpected version output: %s", output.String())
	}
	// Text label and JSON wire key must agree (no data/date split).
	raw, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"date":"2026-12-23"`) || strings.Contains(string(raw), `"data":`) {
		t.Fatalf("version JSON key mismatch: %s", raw)
	}
	// --version flag and `version` subcommand print the same text.
	code, stdout := captureOutputFile(t, &os.Stdout, func() int {
		return runCLI(context.Background(), []string{"--version"})
	})
	if code != 0 || stdout != want {
		t.Fatalf("--version = (%d, %q), want %q", code, stdout, want)
	}
}
