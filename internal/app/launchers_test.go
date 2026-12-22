package app

import (
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

func TestLauncherContentAndroidUsesNativeSPKGPaths(t *testing.T) {
	content := string(launcherContentForPlatform("android", "arm64", "/store/demo/payload/bin/demo", []string{"/store/demo/payload/lib"}))
	if !strings.HasPrefix(content, "#!/system/bin/sh\n") {
		t.Fatalf("android launcher shebang = %q", content)
	}
	for _, forbidden := range []string{"termux-exec", "LD_PRELOAD", "_SNOWMAN_TERMUX_EXEC_LOADED", "/files/usr"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("android launcher contains obsolete prefix compatibility %q:\n%s", forbidden, content)
		}
	}
	for _, want := range []string{"/system/lib64", "/store/demo/payload/lib", "exec '/store/demo/payload/bin/demo' \"$@\""} {
		if !strings.Contains(content, want) {
			t.Fatalf("android launcher missing %q:\n%s", want, content)
		}
	}
}

func TestLauncherContentLinuxUsesNativeSPKGPaths(t *testing.T) {
	content := string(launcherContentForPlatform("linux", "amd64", "/store/demo/payload/bin/demo", []string{"/store/demo/payload/lib"}))
	if !strings.HasPrefix(content, "#!/bin/sh\n") {
		t.Fatalf("linux launcher shebang = %q", content)
	}
	for _, forbidden := range []string{"termux-exec", "LD_PRELOAD", "/files/usr"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("linux launcher contains obsolete compatibility %q:\n%s", forbidden, content)
		}
	}
	if !strings.Contains(content, "/store/demo/payload/lib") {
		t.Fatalf("linux launcher missing library path:\n%s", content)
	}
}

func TestShellEnvironmentDoesNotInstallTermuxExecCompatibility(t *testing.T) {
	home := t.TempDir()
	paths := platform.PathsForPlatform(home, "linux", "")
	settings := domain.Settings{ProfileName: "default.toml"}
	db := store.EmptyDatabase()
	for _, shell := range []string{"bash", "zsh", "fish"} {
		out, err := renderProfileShellEnvironment(paths, settings, db, shell)
		if err != nil {
			t.Fatalf("%s: %v", shell, err)
		}
		// Strip the temp HOME prefix before checking for "/files/usr",
		// because on Android/Termux t.TempDir() itself lives under /files/usr.
		sanitized := strings.ReplaceAll(out, home, "<HOME>")
		for _, forbidden := range []string{"termux-exec", "LD_PRELOAD", "/files/usr"} {
			if strings.Contains(sanitized, forbidden) {
				t.Fatalf("%s shellenv contains obsolete compatibility %q:\n%s", shell, forbidden, out)
			}
		}
	}
}
