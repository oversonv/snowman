package app

import (
	"context"

	"github.com/oversonv/snowman/internal/domain"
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

// AllInstalledPackages returns every physically installed package in
// the store (store-wide inventory behind `env list`).
func AllInstalledPackages(db domain.Database) []domain.InstalledPackage {
	return store.AllInstalledPackages(db)
}

// StorePackageLines lists all physically installed packages as display
// lines; frozen suffixes reflect the given (active) profile.
func StorePackageLines(db domain.Database, profile string) []string {
	return store.ListAllInstalled(db, profile)
}

// FrozenPackageLines lists all frozen packages store-wide (global
// registry union every profile's pins) as display lines from an
// already-loaded database snapshot.
func FrozenPackageLines(db domain.Database, profile string) []string {
	return store.FrozenPackages(db, profile)
}

// IsLoadedPackageFrozen reports whether a package version is frozen
// (global registry or the given profile's pins).
func IsLoadedPackageFrozen(db domain.Database, profile, name, version string) bool {
	return store.IsPackageFrozen(db, profile, name, version)
}

// ResolveInstalledVersion returns the installed version of name in the
// profile snapshot, if present.
func ResolveInstalledVersion(db domain.Database, profile, name string) (domain.InstalledPackage, bool) {
	pkg, ok := store.PackagesForProfile(db, profile)[gversion.NormalizePackageName(name)]
	return pkg, ok
}
