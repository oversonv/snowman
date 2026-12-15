package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

// INT-02: Android launchers must preload termux-exec (guarded by
// existence of $PREFIX/lib/libtermux-exec.so) so Debian payload
// scripts with foreign shebangs can exec; Linux launchers unchanged.
func TestLauncherContentAndroidTermuxExec(t *testing.T) {
	content := string(launcherContentForPlatform("android", "arm64", "/store/demo/payload/bin/demo", nil))
	for _, want := range []string{
		"#!/system/bin/sh\n",
		"_snowman_termux_exec=\"${PREFIX:-}/lib/libtermux-exec.so\"",
		"if [ -f \"$_snowman_termux_exec\" ] && [ -z \"${_SNOWMAN_TERMUX_EXEC_LOADED:-}\" ]; then",
		"LD_PRELOAD=\"$_snowman_termux_exec${LD_PRELOAD:+:$LD_PRELOAD}\"",
		"export LD_PRELOAD _SNOWMAN_TERMUX_EXEC_LOADED=1",
		"exec \"$0\" \"$@\"\n",
		"unset _snowman_termux_exec _SNOWMAN_TERMUX_EXEC_LOADED\n",
		"exec '/store/demo/payload/bin/demo' \"$@\"\n",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("android launcher missing %q:\n%s", want, content)
		}
	}
	// The re-exec must precede both the LD_LIBRARY_PATH setup (so it
	// runs once, not duplicated) and the payload exec.
	if strings.Index(content, "exec \"$0\"") > strings.Index(content, "exec '") {
		t.Fatalf("termux-exec re-exec must precede payload exec:\n%s", content)
	}
	withLibs := string(launcherContentForPlatform("android", "arm64", "/store/demo/payload/bin/demo", []string{"/store/demo/payload/usr/lib"}))
	if strings.Index(withLibs, "exec \"$0\"") > strings.Index(withLibs, "SNOWMAN_LIBRARY_PATH=") {
		t.Fatalf("termux-exec re-exec must precede library-path setup:\n%s", withLibs)
	}
}

func TestLauncherContentLinuxNoTermuxExec(t *testing.T) {
	content := string(launcherContentForPlatform("linux", "amd64", "/store/demo/payload/bin/demo", []string{"/store/demo/payload/usr/lib"}))
	if !strings.HasPrefix(content, "#!/bin/sh\n") {
		t.Fatalf("linux launcher shebang = %q", content)
	}
	if strings.Contains(content, "LD_PRELOAD") || strings.Contains(content, "libtermux-exec") {
		t.Fatalf("linux launcher must not preload termux-exec:\n%s", content)
	}
}

// INT-02 (functional, Termux only): a #!/usr/bin/env sh payload —
// the Debian arch=all shape that fails with ENOENT/bad interpreter
// without termux-exec — runs through a generated Android launcher
// in a clean environment (no inherited LD_PRELOAD, only PREFIX).
func TestLauncherContentAndroidExecsInterpreterScript(t *testing.T) {
	prefix := os.Getenv("PREFIX")
	if prefix == "" {
		t.Skip("no PREFIX; termux-exec functional check only runs on Termux")
	}
	if _, err := os.Stat(filepath.Join(prefix, termuxExecLibPathSuffix)); err != nil {
		t.Skipf("termux-exec lib not present under %s: %v", prefix, err)
	}
	dir := t.TempDir()
	payload := filepath.Join(dir, "payload")
	if err := os.WriteFile(payload, []byte("#!/usr/bin/env sh\necho payload-ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "launcher")
	if err := os.WriteFile(launcher, launcherContentForPlatform("android", "arm64", payload, nil), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(launcher)
	cmd.Env = []string{"PREFIX=" + prefix, "PATH=" + filepath.Join(prefix, "bin") + ":/system/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("android launcher exec of #!/usr/bin/env sh payload: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "payload-ok") {
		t.Fatalf("unexpected output %q", out)
	}
}

// INT-02: shellenv emits the termux-exec preload only on Android.
func TestShellEnvironmentAndroidTermuxExec(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	settings := domain.Settings{ProfileName: "default.toml"}
	db := store.EmptyDatabase()
	for _, shell := range []string{"bash", "zsh", "fish"} {
		out, err := renderProfileShellEnvironmentForGOOS(paths, settings, db, shell, "android")
		if err != nil {
			t.Fatalf("%s: %v", shell, err)
		}
		if !strings.Contains(out, "libtermux-exec.so") || !strings.Contains(out, "LD_PRELOAD") {
			t.Fatalf("%s android shellenv missing termux-exec preload:\n%s", shell, out)
		}
		linuxOut, err := renderProfileShellEnvironmentForGOOS(paths, settings, db, shell, "linux")
		if err != nil {
			t.Fatalf("%s linux: %v", shell, err)
		}
		if strings.Contains(linuxOut, "LD_PRELOAD") || strings.Contains(linuxOut, "libtermux-exec") {
			t.Fatalf("%s linux shellenv must not preload termux-exec:\n%s", shell, linuxOut)
		}
	}
}
