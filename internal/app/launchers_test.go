package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
)

func TestLauncherContentAndroidUsesNativeSPKGPaths(t *testing.T) {
	content := string(launcherContentForPlatform("android", "arm64", "/store/demo/payload/bin/demo", []string{"/store/demo/payload/lib"}, ""))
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
	content := string(launcherContentForPlatform("linux", "amd64", "/store/demo/payload/bin/demo", []string{"/store/demo/payload/lib"}, ""))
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

func TestLauncherContentPythonHomeExportedBeforeExec(t *testing.T) {
	content := string(launcherContentForPlatform("android", "arm64", "/store/python/payload/bin/python3.15", []string{"/store/python/payload/lib"}, "/store/python/payload"))
	if !strings.Contains(content, "PYTHONHOME='/store/python/payload'\n") || !strings.Contains(content, "export PYTHONHOME\n") {
		t.Fatalf("python launcher missing PYTHONHOME export:\n%s", content)
	}
	if strings.Index(content, "export PYTHONHOME") > strings.Index(content, "exec '") {
		t.Fatalf("PYTHONHOME export must precede exec:\n%s", content)
	}
	// Non-python launcher (empty pythonHome) is unchanged: no PYTHONHOME.
	plain := string(launcherContentForPlatform("android", "arm64", "/store/demo/payload/bin/demo", []string{"/store/demo/payload/lib"}, ""))
	if strings.Contains(plain, "PYTHONHOME") {
		t.Fatalf("non-python launcher must not set PYTHONHOME:\n%s", plain)
	}
}

func TestPackagePythonHomeDetection(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	py := domain.InstalledPackage{Name: "python", Dir: "hash-python-3.15.2", Files: []string{
		"payload/bin/python3.15", "payload/lib/python3.15/os.py", "payload/lib/python3.15/encodings/__init__.py",
	}}
	if got, want := packagePythonHome(paths, py), filepath.Join(paths.Store, py.Dir, "payload"); got != want {
		t.Fatalf("packagePythonHome(python) = %q, want %q", got, want)
	}
	for _, files := range [][]string{
		{"payload/bin/demo", "payload/lib/demo/os.py"},
		{"payload/bin/python3", "payload/lib/python3/os.py"},
		{"payload/bin/python3", "payload/lib/python3.15/site/os.py"},
		{"payload/bin/demo"},
		nil,
	} {
		pkg := domain.InstalledPackage{Name: "x", Dir: "d", Files: files}
		if got := packagePythonHome(paths, pkg); got != "" {
			t.Fatalf("packagePythonHome(%v) = %q, want empty", files, got)
		}
	}
}

func TestEnsureProfileLaunchersSetsPythonHomeOnlyForPythonEntrypoints(t *testing.T) {
	paths := platform.PathsForPlatform(t.TempDir(), "linux", "")
	py := domain.InstalledPackage{Name: "python", Version: "3.15.2", Dir: "hash-python-3.15.2",
		Entrypoints: []string{"payload/bin/python3.15", "payload/bin/pip3.15"},
		Files:       []string{"payload/bin/python3.15", "payload/bin/pip3.15", "payload/lib/python3.15/os.py"}}
	demo := domain.InstalledPackage{Name: "demo", Version: "1.0.0", Dir: "hash-demo-1.0.0",
		Entrypoints: []string{"payload/bin/demo"},
		Files:       []string{"payload/bin/demo", "payload/lib/python3.15/os.py"}}
	db := store.EmptyDatabase()
	db.Artifacts[py.Dir] = py
	db.Artifacts[demo.Dir] = demo
	db.ProfileClosures["default.toml"] = map[string]string{"python": py.Dir, "demo": demo.Dir}
	settings := domain.Settings{ProfileName: "default.toml", GenerationID: "123abc", Enabled: []string{"python#3.15.2", "demo#1.0.0"}}
	if err := EnsureProfileLaunchers(paths, db, settings); err != nil {
		t.Fatal(err)
	}
	wantHome := "PYTHONHOME='" + filepath.Join(paths.Store, py.Dir, "payload") + "'"
	for cmd, want := range map[string]bool{"python3.15": true, "pip3.15": false, "demo": false} {
		path, err := ProfileLauncherPath(paths, "default.toml", "123abc", cmd)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(data), wantHome); got != want {
			t.Fatalf("launcher %s PYTHONHOME present=%v want %v:\n%s", cmd, got, want, data)
		}
		// pip/demo entrypoints of a python-home package must not inherit it
		// (only python* basenames), demo's stray os.py landmark notwithstanding.
		if !want && strings.Contains(string(data), "PYTHONHOME") {
			t.Fatalf("launcher %s unexpectedly sets PYTHONHOME:\n%s", cmd, data)
		}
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
