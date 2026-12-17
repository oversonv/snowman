package deb

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func normalizeDebPayloadPath(raw string) (string, error) {
	if raw == "" || strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("unsafe absolute or empty Debian payload path %q", raw)
	}
	value := raw
	for strings.HasPrefix(value, "./") {
		value = strings.TrimPrefix(value, "./")
	}
	clean := path.Clean(value)
	if clean == "." || clean == "" {
		return "", nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
		return "", fmt.Errorf("Debian payload path escapes package root: %q", raw)
	}
	return clean, nil
}

func trimAndroidAppPrefix(raw string) (string, bool) {
	if strings.HasPrefix(raw, "data/data/") {
		rest := strings.TrimPrefix(raw, "data/data/")
		if idx := strings.Index(rest, "/files/usr/"); idx > 0 {
			return rest[idx+len("/files/usr/"):], true
		}
	}
	if strings.HasPrefix(raw, "data/user/") {
		rest := strings.TrimPrefix(raw, "data/user/")
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			appRest := rest[slash+1:]
			if idx := strings.Index(appRest, "/files/usr/"); idx > 0 {
				return appRest[idx+len("/files/usr/"):], true
			}
		}
	}
	return raw, false
}

func isAndroidAppUsrRoot(raw string) bool {
	if strings.HasPrefix(raw, "data/data/") && strings.HasSuffix(raw, "/files/usr") {
		return strings.Count(raw, "/") == 4
	}
	if strings.HasPrefix(raw, "data/user/") && strings.HasSuffix(raw, "/files/usr") {
		return strings.Count(raw, "/") == 5
	}
	return false
}

func mapDebPayloadPath(raw string) (string, error) {
	value, termuxPath := trimAndroidAppPrefix(raw)
	value = strings.TrimPrefix(value, "usr/")
	if value == "" || value == "." || value == ".." || strings.HasPrefix(value, "../") {
		return "", fmt.Errorf("invalid Debian payload path %q", raw)
	}
	parts := strings.Split(value, "/")
	switch parts[0] {
	case "bin", "sbin", "games":
		// INT-12 (deliberate, documented): sbin and games are folded
		// into payload/bin. The store, database validation, profile
		// launchers and journal all require entrypoints under
		// payload/bin/, so distinct payload/sbin|games roots would be
		// unreachable and invalid without a cross-scope \$PREFIX/bin
		// layout redesign. A bin/foo vs sbin/foo name collision is a
		// fatal duplicate-path error in deb.go, never a silent
		// overwrite; directory entries for bin/sbin/games merge into
		// the single payload/bin directory.
		remaining := strings.TrimPrefix(value, parts[0])
		remaining = strings.TrimPrefix(remaining, "/")
		if remaining == "" {
			return "", fmt.Errorf("invalid Debian binary payload path %q", raw)
		}
		return "payload/bin/" + remaining, nil
	}
	if termuxPath {
		return "payload/usr/" + path.Clean(value), nil
	}
	if strings.HasPrefix(raw, "usr/") {
		return "payload/usr/" + path.Clean(value), nil
	}
	return "payload/" + path.Clean(value), nil
}

func mapDebPayloadDirectoryPath(raw string) (string, bool) {
	if isAndroidAppUsrRoot(raw) {
		return "payload/usr", true
	}
	value, _ := trimAndroidAppPrefix(raw)
	value = strings.TrimPrefix(value, "usr/")

	switch value {
	case "bin", "sbin", "games":
		return "payload/bin", true
	default:
		return "", false
	}
}

func normalizeDebSymlinkTarget(storedName, originalName, rawTarget string) (string, error) {
	var mappedTarget string
	if strings.HasPrefix(rawTarget, "/") {
		// INT-12: any absolute target is accepted, but it is never
		// preserved verbatim. The cleaned target is rewritten through
		// mapDebPayloadPath into the payload namespace (/opt/foo ->
		// payload/opt/foo, /usr/bin/foo -> payload/bin/foo, an Android
		// app prefix -> payload/usr/...) and then relativised against
		// the link's stored location below; the caller additionally
		// requires platform.SafeSymlinkTarget. The stored target is
		// therefore always relative and resolves inside payload/, so
		// widening beyond the former /usr|/bin|/sbin|/etc|/lib whitelist
		// cannot create a host-filesystem escape.
		if strings.Contains(rawTarget, "\\") {
			return "", fmt.Errorf("invalid symlink target")
		}
		trimmed := strings.TrimPrefix(path.Clean(rawTarget), "/")
		if trimmed == "" || trimmed == "." {
			return "", fmt.Errorf("invalid symlink target")
		}
		target, err := mapDebPayloadPath(trimmed)
		if err != nil {
			return "", err
		}
		mappedTarget = target
	} else {
		if strings.Contains(rawTarget, "\\") || rawTarget == "" {
			return "", fmt.Errorf("invalid symlink target")
		}
		resolved := path.Clean(path.Join(path.Dir(originalName), rawTarget))
		normalized, err := normalizeDebPayloadPath(resolved)
		if err != nil {
			return "", fmt.Errorf("relative symlink target escapes package root")
		}
		mappedTarget, err = mapDebPayloadPath(normalized)
		if err != nil {
			return "", err
		}
	}
	relative, err := filepath.Rel(filepath.FromSlash(path.Dir(storedName)), filepath.FromSlash(mappedTarget))
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(relative), nil
}

// sanitizeDebMode clamps a tar-supplied mode for the generated zip
// (SEC-08): &0o777 strips setuid/setgid/sticky (and file-type bits);
// &^0o002 additionally strips other-write so the converted zip carries
// no world-writable files/dirs. Store extraction re-clamps, so
// externally supplied zips are covered even though they never pass here.
func sanitizeDebMode(mode uint32) uint32 {
	return mode & 0o777 &^ 0o002
}

func fileModeForZip(mode uint32) os.FileMode {
	if mode&0o170000 == 0o120000 {
		return os.ModeSymlink | 0o777
	}
	return os.FileMode(sanitizeDebMode(mode))
}
