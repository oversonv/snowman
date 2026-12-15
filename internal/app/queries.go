package app

import (
	"context"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

// ChannelByName returns the configured channel with the given name.
func ChannelByName(settings domain.Settings, name string) (domain.Channel, bool) {
	return apt.RepositoryChannel(settings, name)
}

// FetchChannelStatus fetches the status of a configured channel.
func FetchChannelStatus(ctx context.Context, channel domain.Channel) (domain.ChannelStatus, error) {
	return apt.FetchChannelStatus(ctx, channel)
}

// PackagesForLoadedProfile returns the installed packages for a profile
// from an already-loaded database snapshot.
func PackagesForLoadedProfile(db domain.Database, profile string) map[string]domain.InstalledPackage {
	return store.PackagesForProfile(db, profile)
}

// InstalledPackageLines lists installed packages for a profile as
// display lines from an already-loaded database snapshot.
func InstalledPackageLines(db domain.Database, profile string) []string {
	return store.ListInstalled(db, profile)
}

// FrozenPackageLines lists frozen packages for a profile as display
// lines from an already-loaded database snapshot.
func FrozenPackageLines(db domain.Database, profile string) []string {
	return store.FrozenPackages(db, profile)
}

// IsLoadedPackageFrozen reports whether a package is frozen in a profile.
func IsLoadedPackageFrozen(db domain.Database, profile, name, version string) bool {
	return store.IsPackageFrozen(db, profile, name, version)
}

// LoadDatabaseState loads the database at paths with the given read-only
// mode, for dispatchers that must reload after an action.
func LoadDatabaseState(paths platform.AppPaths, readOnly bool) (domain.Database, error) {
	return store.LoadDatabaseWithOptions(paths.Database, readOnly)
}

// LoadDatabase loads the database at paths (migrating mode).
func LoadDatabase(paths platform.AppPaths) (domain.Database, error) {
	return store.LoadDatabase(paths.Database)
}

// ResolveInstalledVersion returns the installed version of name in the
// profile snapshot, if present.
func ResolveInstalledVersion(db domain.Database, profile, name string) (domain.InstalledPackage, bool) {
	pkg, ok := store.PackagesForProfile(db, profile)[gversion.NormalizePackageName(name)]
	return pkg, ok
}
