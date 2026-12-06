package snowman

import (
	"os"

	"github.com/oversonv/snowman/internal/platform"
)

func pathWithin(root, path string) bool {
	return platform.PathWithin(root, path)
}

func ensureDirectory(path string, mode os.FileMode) error {
	return platform.EnsureDirectory(path, mode)
}

func syncTree(root string, syncFile func(string) error, syncDir func(string) error) error {
	return platform.SyncTree(root, syncFile, syncDir)
}

func syncRegularFile(path string) error {
	return platform.SyncRegularFile(path)
}

func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	return platform.AtomicWriteFile(path, data, mode)
}

func atomicWriteJSON(path string, value any) error {
	return platform.AtomicWriteJSON(path, value)
}

func atomicSymlink(target, link string) error {
	return platform.AtomicSymlink(target, link)
}

func syncDirectory(path string) error {
	return platform.SyncDirectory(path)
}

func validateNoSymlinkParents(root, target string) error {
	return platform.ValidateNoSymlinkParents(root, target)
}
