package snowman

import "github.com/oversonv/snowman/internal/platform"

const (
	runtimeGOOS   = platform.GOOS
	runtimeGOARCH = platform.GOARCH
)

type AppPaths = platform.AppPaths

func acquireLock(path string) (func(), error) {
	return platform.AcquireLock(path)
}

func fetchPathHome() (string, error)    { return platform.FetchHome() }
func pathsForHome(home string) AppPaths { return platform.PathsForHome(home) }
func pathsForHomeForPlatform(home, goos, prefix string) AppPaths {
	return platform.PathsForPlatform(home, goos, prefix)
}
func pathsForHomeForPlatformAsRoot(home, goos, prefix string, isRoot bool) AppPaths {
	return platform.PathsForPlatformAsRoot(home, goos, prefix, isRoot)
}
func systemBinDirectory() string { return platform.SystemBinDirectory() }
func prepareWritablePaths(paths AppPaths) AppPaths {
	return platform.PrepareWritablePaths(paths)
}
func prepareWritablePathsWithAccess(paths AppPaths, rootWritable, binWritable bool) AppPaths {
	return platform.PrepareWritablePathsWithAccess(paths, rootWritable, binWritable)
}
func acquirePathsLock(paths AppPaths) (func(), error) {
	return platform.AcquirePathsLock(paths)
}
