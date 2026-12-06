package snowman

import (
	"io"
	"os"
	"strings"
	"testing"
)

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

func TestFormatUsagePlainAndColored(t *testing.T) {
	plain := formatUsage(false)
	if strings.Contains(plain, "\033[") {
		t.Fatalf("plain usage should not contain ANSI escapes: %q", plain)
	}
	for _, want := range []string{
		"Usage: snowman [-h] [-n] [-y] [--refresh] [--json] [--version] [--debug] [--profile NAME] <command> [argument]",
		"Commands:",
		"  help",
		"  version",
		"  doctor",
		"  clean",
		"  env search [--installed] [query...]",
		"  env info [channel#]<name>[#version]",
		"  profiles use <name>",
		"  store gc",
		"Aliases:",
		"  install, i <spec>...      alias for env install",
		"Options:",
		"  --profile NAME  target an environment profile",
		"Flags:",
		"  -h, --help      show this message and exit",
		"  -n, --dry-run   preview supported package changes without writing state",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("plain usage missing %q", want)
		}
	}

	colored := formatUsage(true)
	for _, ansi := range []string{
		"\033[" + colorUsageBlueBold + "m",
		"\033[" + colorUsageBlue + "m",
		"\033[" + colorUsageWhiteBold + "m",
		"\033[" + colorUsageLightGray + "m",
		resetColor,
	} {
		if !strings.Contains(colored, ansi) {
			t.Errorf("colored usage missing ANSI sequence %q", ansi)
		}
	}
}

func TestRunCLIUsageAndHelp(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	expected := formatUsage(false) + "\n"

	code, stderr := captureOutputFile(t, &os.Stderr, func() int {
		return runCLI([]string{})
	})
	if code != 2 {
		t.Fatalf("no-args exit code = %d, want 2", code)
	}
	if stderr != expected {
		t.Fatalf("no-args stderr mismatch:\ngot:\n%s\nwant:\n%s", stderr, expected)
	}

	for _, argv := range [][]string{{"help"}, {"--help"}, {"-h"}} {
		code, stdout := captureOutputFile(t, &os.Stdout, func() int {
			return runCLI(argv)
		})
		if code != 0 {
			t.Fatalf("%v exit code = %d, want 0", argv, code)
		}
		if stdout != expected {
			t.Fatalf("%v stdout mismatch:\ngot:\n%s\nwant:\n%s", argv, stdout, expected)
		}
	}
}
