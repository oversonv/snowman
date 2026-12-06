package platform

import (
	"path/filepath"
	"strings"
)

// SafeArchivePath reports whether an archive member path is relative and free
// of path traversal or backslash separators.
func SafeArchivePath(name string) bool {
	if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || name == ".." {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(name)))
	return clean == name && !strings.HasPrefix(clean, "../")
}

// SafeSymlinkTarget reports whether target resolves safely relative to linkName
// within an archive without escaping its root.
func SafeSymlinkTarget(linkName, target string) bool {
	if target == "" || strings.Contains(target, "\\") || strings.HasPrefix(target, "/") {
		return false
	}
	resolved := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(filepath.FromSlash(linkName)), filepath.FromSlash(target))))
	return resolved != "." && resolved != ".." && !strings.HasPrefix(resolved, "../") && SafeArchivePath(resolved)
}
