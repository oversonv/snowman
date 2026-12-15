package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// PathWithin reports whether path is inside root (or equal to root).
func PathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// EnsureDirectory creates path and any missing ancestors, fsyncing each created directory.
func EnsureDirectory(path string, mode os.FileMode) error {
	if path == "" {
		return fmt.Errorf("directory path is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	missing := []string{}
	for current := filepath.Clean(absolute); ; current = filepath.Dir(current) {
		info, statErr := os.Stat(current)
		if statErr == nil {
			if !info.IsDir() {
				return fmt.Errorf("directory component is not a directory: %s", current)
			}
			break
		}
		if !os.IsNotExist(statErr) {
			return statErr
		}
		parent := filepath.Dir(current)
		if parent == current {
			return fmt.Errorf("no existing parent directory for %s", path)
		}
		missing = append(missing, current)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		dir := missing[i]
		if err := os.Mkdir(dir, mode.Perm()); err != nil {
			if !os.IsExist(err) {
				return err
			}
			info, statErr := os.Stat(dir)
			if statErr != nil {
				return statErr
			}
			if !info.IsDir() {
				return fmt.Errorf("directory component is not a directory: %s", dir)
			}
		}
		if err := SyncDirectory(filepath.Dir(dir)); err != nil {
			return err
		}
	}
	return nil
}

// EnsureDirectoryWithin is EnsureDirectory bounded to root (SEC-11): path
// must be inside root, root itself (when it exists) must be a real
// directory, and no existing component between root and path may be a
// symbolic link. Missing components are created top-down, Lstat-checked
// like ValidateNoSymlinkParents. Symlinked ancestors ABOVE root are
// deliberately not checked: legitimate installs live under symlinked
// prefixes (e.g. a symlinked $HOME), and the managed-root boundary is
// root itself — the same contract ValidateNoSymlinkParents applies.
// The check is not race-proof against a concurrent swap of a component
// between validation and use (that needs openat2/O_NOFOLLOW traversal);
// it rejects persistent symlinks planted before the call, which is the
// SEC-11 attack (a prior same-user process or maintainer script).
func EnsureDirectoryWithin(root, path string, mode os.FileMode) error {
	if root == "" || path == "" {
		return fmt.Errorf("directory path is empty")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rootAbs = filepath.Clean(rootAbs)
	pathAbs = filepath.Clean(pathAbs)
	if !PathWithin(rootAbs, pathAbs) {
		return fmt.Errorf("directory path is outside its managed root: %s", pathAbs)
	}
	if info, err := os.Lstat(rootAbs); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("managed root must be a real directory: %s", rootAbs)
		}
	} else if os.IsNotExist(err) {
		// Root does not exist yet: create it (and any missing ancestors
		// above root, whose symlink status is out of contract scope).
		// EnsureDirectory creates root itself with Mkdir, never a link.
		if err := EnsureDirectory(rootAbs, mode); err != nil {
			return err
		}
	} else {
		return err
	}
	relative, _ := filepath.Rel(rootAbs, pathAbs)
	if relative == "." {
		return nil
	}
	current := rootAbs
	for _, part := range strings.Split(relative, string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if statErr == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("managed path contains a non-directory or symbolic link: %s", current)
			}
			continue
		}
		if !os.IsNotExist(statErr) {
			return statErr
		}
		if err := os.Mkdir(current, mode.Perm()); err != nil {
			if !os.IsExist(err) {
				return err
			}
			info, statErr := os.Lstat(current)
			if statErr != nil {
				return statErr
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("managed path contains a non-directory or symbolic link: %s", current)
			}
			continue
		}
		if err := SyncDirectory(filepath.Dir(current)); err != nil {
			return err
		}
	}
	return nil
}

// SyncTree makes every regular file and directory entry under root durable.
// Directories are synced deepest-first so child entries reach stable storage
// before their parents and ancestors.
func SyncTree(root string, syncFile func(string) error, syncDir func(string) error) error {
	var dirs []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			return syncFile(path)
		}
		if info.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		return fmt.Errorf("unsupported staged file type: %s", path)
	})
	if err != nil {
		return err
	}
	sort.Slice(dirs, func(i, j int) bool {
		depthI := len(filepath.Clean(dirs[i]))
		depthJ := len(filepath.Clean(dirs[j]))
		if depthI == depthJ {
			return dirs[i] > dirs[j]
		}
		return depthI > depthJ
	})
	for _, dir := range dirs {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// SyncRegularFile fsyncs a regular file at path.
func SyncRegularFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// SyncDirectories fsyncs each distinct directory in dirs once, in sorted
// order. Syncing the same directory repeatedly between writes adds nothing:
// one sync after the batch makes every preceding entry change durable.
func SyncDirectories(dirs []string) error {
	seen := make(map[string]bool, len(dirs))
	unique := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		dir = filepath.Clean(dir)
		if !seen[dir] {
			seen[dir] = true
			unique = append(unique, dir)
		}
	}
	sort.Strings(unique)
	for _, dir := range unique {
		if err := SyncDirectory(dir); err != nil {
			return err
		}
	}
	return nil
}

// AtomicWriteFile writes data to a temporary file in path's parent directory,
// fsyncs it, renames it into place, and fsyncs the parent directory.
func AtomicWriteFile(path string, data []byte, mode os.FileMode) error {
	return atomicWriteFile(path, data, mode, true)
}

// AtomicWriteFileDeferredDirSync is AtomicWriteFile without the parent
// directory sync. The caller must sync the parent (e.g. via SyncDirectories)
// before treating the rename as durable; the file data itself is still
// fsynced before the rename. Used by transaction apply to coalesce the
// directory syncs of a batch of writes into one sync per directory.
func AtomicWriteFileDeferredDirSync(path string, data []byte, mode os.FileMode) error {
	return atomicWriteFile(path, data, mode, false)
}

func atomicWriteFile(path string, data []byte, mode os.FileMode, syncDir bool) error {
	parent := filepath.Dir(path)
	if err := EnsureDirectory(parent, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(parent, ".snowman-tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if !syncDir {
		return nil
	}
	return SyncDirectory(parent)
}

// AtomicWriteFileWithin is AtomicWriteFile bounded to root (SEC-11): path
// must be inside root and no component between root and path (root
// included, when it exists) may be a symbolic link — checked before
// directory creation and again immediately before the temp-file rename,
// mirroring the ValidateNoSymlinkParents-then-write pattern used by
// transaction/store callers. Use it for writes under a Snowman-managed
// root; AtomicWriteFile keeps its historical follow-symlinks semantics
// for general paths (symlinked $HOME prefixes, user-linked dirs).
func AtomicWriteFileWithin(root, path string, data []byte, mode os.FileMode) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rootAbs = filepath.Clean(rootAbs)
	pathAbs = filepath.Clean(pathAbs)
	if err := ValidateNoSymlinkParents(rootAbs, pathAbs); err != nil {
		return err
	}
	if err := EnsureDirectoryWithin(rootAbs, filepath.Dir(pathAbs), 0o755); err != nil {
		return err
	}
	if err := ValidateNoSymlinkParents(rootAbs, pathAbs); err != nil {
		return err
	}
	return atomicWriteFile(pathAbs, data, mode, true)
}

// AtomicWriteJSONWithin is AtomicWriteJSON bounded to root; see
// AtomicWriteFileWithin.
func AtomicWriteJSONWithin(root, path string, value any) error {
	data, err := MarshalPythonJSON(value)
	if err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	return AtomicWriteFileWithin(root, path, data, 0o644)
}

// AtomicWriteJSON encodes value with MarshalPythonJSON and writes it atomically.
func AtomicWriteJSON(path string, value any) error {
	data, err := MarshalPythonJSON(value)
	if err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	return AtomicWriteFile(path, data, 0o644)
}

// AtomicSymlink atomically creates or replaces a symbolic link at link pointing to target.
func AtomicSymlink(target, link string) error {
	return atomicSymlink(target, link, true)
}

// AtomicSymlinkDeferredDirSync is AtomicSymlink without the parent directory
// sync. The caller must sync the parent before treating the rename as
// durable. Used by transaction apply (see AtomicWriteFileDeferredDirSync).
func AtomicSymlinkDeferredDirSync(target, link string) error {
	return atomicSymlink(target, link, false)
}

func atomicSymlink(target, link string, syncDir bool) error {
	if err := EnsureDirectory(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(link), ".snowman-link-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Remove(tmpPath); err != nil {
		return err
	}
	if err := os.Symlink(target, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, link); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if !syncDir {
		return nil
	}
	return SyncDirectory(filepath.Dir(link))
}

// SyncDirectory fsyncs the directory at path.
func SyncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := dir.Sync(); err != nil {
		_ = dir.Close()
		return err
	}
	return dir.Close()
}

// ValidateNoSymlinkParents ensures target is inside root and no parent component
// between root and target is a symbolic link or non-directory.
func ValidateNoSymlinkParents(root, target string) error {
	if !filepath.IsAbs(root) || !filepath.IsAbs(target) || filepath.Clean(root) != root || filepath.Clean(target) != target || !PathWithin(root, target) {
		return fmt.Errorf("path is outside its managed root")
	}
	rootInfo, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed root must be a real directory: %s", root)
	}
	relative, _ := filepath.Rel(root, target)
	parts := strings.Split(relative, string(os.PathSeparator))
	current := root
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if os.IsNotExist(statErr) {
			return nil
		}
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("managed path contains a non-directory or symbolic link: %s", current)
		}
	}
	return nil
}
