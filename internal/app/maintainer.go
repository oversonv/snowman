package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/platform"
)

func maintainerEnv(paths platform.AppPaths, payloadRoot string) []string {
	env := []string{}
	pathValue := ""
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "PREFIX", "TERMUX_PREFIX", "PATH":
			if key == "PATH" {
				pathValue = value
			}
		default:
			env = append(env, entry)
		}
	}
	binPath := filepath.Join(payloadRoot, "bin")
	parts := []string{binPath}
	if paths.Bin != "" {
		parts = append(parts, paths.Bin)
	}
	if pathValue != "" {
		parts = append(parts, pathValue)
	}
	env = append(env,
		"PREFIX="+payloadRoot,
		"TERMUX_PREFIX="+payloadRoot,
		"PATH="+strings.Join(parts, string(os.PathListSeparator)),
		"TMPDIR="+filepath.Join(payloadRoot, "tmp"),
	)
	return env
}

func copyDirTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(linkTarget, target)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

func runMaintainerScript(ctx context.Context, paths platform.AppPaths, pkgRoot, pkgName, script, arg string) {
	scriptPath := filepath.Join(pkgRoot, "maintainer", script)
	if _, err := os.Stat(scriptPath); err != nil {
		return
	}
	payloadRoot := filepath.Join(pkgRoot, "payload")
	_ = os.MkdirAll(filepath.Join(payloadRoot, "tmp"), 0o755)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var output bytes.Buffer
	cmd := exec.CommandContext(ctx, "sh", scriptPath, arg)
	cmd.Dir = payloadRoot
	cmd.Env = maintainerEnv(paths, payloadRoot)
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: %s maintainer script %s failed: %v\n", pkgName, script, err)
	}
}
