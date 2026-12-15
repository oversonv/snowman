package app

import (
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

func SetFreezeForProfile(paths platform.AppPaths, spec, profile string, frozen bool) error {
	_, err := setFreezeForProfile(paths, spec, frozen, func() (domain.Settings, domain.Database, error) {
		settings, err := config.LoadEnvironmentSettings(paths, profile)
		if err != nil {
			return domain.Settings{}, domain.Database{}, err
		}
		db, err := store.LoadDatabase(paths.Database)
		return settings, db, err
	}, func() (domain.Settings, error) {
		return config.LoadSettings(paths)
	})
	return err
}

// SetFreezeForProfileLoaded is SetFreezeForProfile with caller-loaded
// state (PERF-11) and returns the resolved installed version (the spec
// may omit it), so the CLI need not reload settings+DB after the
// operation just to print it. settings is the target profile's settings,
// db the database snapshot, active the currently-loaded profile's
// settings; all must be loaded in writable mode as the loading variant
// does. The already-frozen no-op path also returns the version.
func SetFreezeForProfileLoaded(paths platform.AppPaths, spec string, frozen bool, settings, active domain.Settings, db domain.Database) (string, error) {
	return setFreezeForProfile(paths, spec, frozen, func() (domain.Settings, domain.Database, error) {
		return settings, db, nil
	}, func() (domain.Settings, error) {
		return active, nil
	})
}

func setFreezeForProfile(paths platform.AppPaths, spec string, frozen bool, loadState func() (domain.Settings, domain.Database, error), loadActive func() (domain.Settings, error)) (string, error) {
	name, version, err := gversion.ParseFreezeSpec(spec)
	if err != nil {
		return "", err
	}
	settings, db, err := loadState()
	if err != nil {
		return "", err
	}
	if err := store.EnsureProfileClosure(paths, &db, settings); err != nil {
		return "", err
	}
	key := gversion.NormalizePackageName(name)
	// PERF-10 (local reuse only): no db mutation intervenes before
	// plan.Resolved below, so one build serves the lookup and the plan.
	profilePackages := store.PackagesForProfile(db, settings.ProfileName)
	p, ok := profilePackages[key]
	if !ok {
		return "", apperrors.New("package_not_installed", spec)
	}
	if version == "" {
		version = p.Version
	} else if !gversion.Equal(p.Version, version) {
		return "", apperrors.New("package_not_installed", spec)
	}
	currentlyFrozen := gversion.Equal(db.ProfileFrozen[settings.ProfileName][key], version)
	if currentlyFrozen == frozen {
		if frozen {
			return version, nil
		}
		return "", apperrors.New("package_not_frozen", spec)
	}
	active, err := loadActive()
	if err != nil {
		return "", err
	}
	plan := NewPackagePlan()
	plan.ParallelDownload = true
	plan.Resolved = profilePackages
	plan.Frozen = map[string]string{}
	for packageName, packageVersion := range db.ProfileFrozen[settings.ProfileName] {
		plan.Frozen[packageName] = packageVersion
	}
	if frozen {
		plan.Frozen[key] = version
	} else {
		delete(plan.Frozen, key)
	}
	if err := commitPackagePlan(paths, db, plan, settings, settings, active, active, false); err != nil {
		return "", err
	}
	return version, nil
}

type PackageUpdatePlan struct {
	Changes       []domain.PackageTransactionItem
	ResolvedCount int
}

type EnvUpdatePlan struct {
	Channel     string
	Selector    string
	Profile     string
	TargetCount int
	Changes     []domain.PackageTransactionItem
	Frozen      []domain.InstalledPackage
	Unavailable []domain.InstalledPackage
}

// UpdateEnvironmentForProfileWithPlanWithOptions upgrades roots in the named
// (or currently loaded, when empty) profile. The channel is mandatory so an
// update never silently changes package source.
func UpdateEnvironmentForProfileWithPlanWithOptions(paths platform.AppPaths, spec, profile string, opts ExecutionOptions, onStart func(), onPlan func(EnvUpdatePlan)) error {
	// Parse before loading, preserving the original error precedence.
	if _, _, err := gversion.ParseUpdateSpec(spec); err != nil {
		return err
	}
	settings, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
	if err != nil {
		return err
	}
	db, err := store.LoadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	return updateEnvironmentLoaded(paths, spec, opts, onStart, onPlan, settings, db, func() (domain.Settings, error) {
		return config.LoadSettingsWithOptions(paths, opts.DryRun)
	})
}

// UpdateEnvironmentLoaded is UpdateEnvironmentForProfileWithPlanWithOptions
// with caller-loaded state (PERF-11): settings is the target profile's
// settings, active the currently-loaded profile's, db the database
// snapshot. The CLI dispatcher passes its Bootstrap snapshot (loading
// target settings itself only for a named non-active profile); callers
// must load with the same dry-run mode as opts.DryRun. The active
// settings are consumed only at commit time, as in the loading variant.
func UpdateEnvironmentLoaded(paths platform.AppPaths, spec string, opts ExecutionOptions, onStart func(), onPlan func(EnvUpdatePlan), settings, active domain.Settings, db domain.Database) error {
	return updateEnvironmentLoaded(paths, spec, opts, onStart, onPlan, settings, db, func() (domain.Settings, error) {
		return active, nil
	})
}

func updateEnvironmentLoaded(paths platform.AppPaths, spec string, opts ExecutionOptions, onStart func(), onPlan func(EnvUpdatePlan), settings domain.Settings, db domain.Database, loadActive func() (domain.Settings, error)) error {
	repo, selector, err := gversion.ParseUpdateSpec(spec)
	if err != nil {
		return err
	}
	verified := map[string]error{}
	if err := store.EnsureProfileClosureWithCache(paths, &db, settings, verified); err != nil {
		return err
	}
	profileDB := store.DatabaseForProfile(db, settings)
	if repo != "" {
		if _, exists := apt.RepositoryChannel(settings, repo); !exists {
			return apperrors.New("channel_not_found", repo)
		}
	}
	selected := map[string]domain.InstalledPackage{}
	selectedKey := gversion.NormalizePackageName(selector)
	for _, enabled := range settings.Enabled {
		name, _, parseErr := gversion.ParseStoredPackageVersion(enabled)
		if parseErr != nil {
			return parseErr
		}
		pkg, installed := profileDB.Packages[gversion.NormalizePackageName(name)]
		if !installed {
			continue
		}
		if strings.EqualFold(selector, "all") {
			if repo == "" || pkg.Source == repo {
				selected[gversion.NormalizePackageName(name)] = pkg
			}
		} else if gversion.NormalizePackageName(name) == selectedKey {
			selected[gversion.NormalizePackageName(name)] = pkg
		}
	}
	if !strings.EqualFold(selector, "all") && len(selected) == 0 {
		return apperrors.New("package_not_installed", selector+" in the currently loaded profile")
	}

	channelLabel := repo
	if channelLabel == "" {
		channelLabel = "all"
	}
	result := EnvUpdatePlan{Channel: channelLabel, Selector: selector, Profile: strings.TrimSuffix(settings.ProfileName, ".toml"), TargetCount: len(selected)}
	if len(selected) == 0 {
		if onPlan != nil {
			onPlan(result)
		}
		return nil
	}
	updateKeys := make([]string, 0, len(selected))
	for key, pkg := range selected {
		if store.IsPackageFrozen(db, settings.ProfileName, key, pkg.Version) {
			result.Frozen = append(result.Frozen, pkg)
			continue
		}
		updateKeys = append(updateKeys, key)
	}
	sort.Strings(updateKeys)
	if len(updateKeys) == 0 {
		if onPlan != nil {
			onPlan(result)
		}
		return nil
	}
	plan := newPackagePlanWithOptions(opts)
	seedPlanVerifiedDirs(plan, verified)
	plan.ParallelDownload = true
	newSettings := config.CloneSettings(settings)
	for _, key := range updateKeys {
		installed := selected[key]
		pkgRepo := repo
		if pkgRepo == "" {
			pkgRepo = installed.Source
		}
		channel, exists := apt.RepositoryChannel(settings, pkgRepo)
		if !exists {
			return apperrors.New("channel_not_found", pkgRepo)
		}
		index, err := repositoryLoader.LoadIndexCached(opts.context(), channel, opts.cacheOptions(), plan.Indexes)
		if err != nil {
			return err
		}
		entry, latest, found := apt.LatestRepositoryVersion(index.Packages[key])
		if !found {
			if !strings.EqualFold(selector, "all") {
				return apperrors.New("version_not_found", installed.Name+" latest in channel "+pkgRepo)
			}
			result.Unavailable = append(result.Unavailable, installed)
			continue
		}
		comparison, compareErr := compareRepositoryVersions(latest, installed.Version, entry.Debian)
		if compareErr != nil {
			return apperrors.New("invalid_version", compareErr.Error())
		}
		if comparison <= 0 {
			continue
		}
		if onStart != nil {
			onStart()
			onStart = nil
		}
		if err := ResolvePackage(paths, settings, profileDB, plan, pkgRepo, installed.Name, latest, false); err != nil {
			return err
		}
		if err := config.SetEnabledPackage(&newSettings, installed.Name, latest); err != nil {
			return err
		}
	}
	available := make(map[string]domain.InstalledPackage, len(profileDB.Packages)+len(plan.Resolved))
	for key, pkg := range profileDB.Packages {
		available[key] = pkg
	}
	for key, pkg := range plan.Resolved {
		available[key] = pkg
	}
	closure, err := closureFromEnabledWithPlanned(paths, newSettings, available, plan.Resolved, verified)
	if err != nil {
		return err
	}
	plan.Resolved = closure
	result.Changes = packagePlanChanges(paths, profileDB.Packages, plan)
	for key, pkg := range profileDB.Packages {
		if _, retained := closure[key]; !retained {
			result.Changes = append(result.Changes, domain.PackageTransactionItem{Package: pkg, Action: "Remove"})
		}
	}
	if onPlan != nil {
		onPlan(result)
	}
	if opts.DryRun {
		return nil
	}
	if err := downloadPendingPackages(plan); err != nil {
		return err
	}
	active, err := loadActive()
	if err != nil {
		return err
	}
	newActive := active
	if active.ProfilePath == settings.ProfilePath {
		newActive = newSettings
	}
	return commitPackagePlan(paths, db, plan, settings, newSettings, active, newActive, false)
}

func compareRepositoryVersions(candidate, installed string, debian bool) (int, error) {
	if debian {
		return gversion.CompareDebian(candidate, installed)
	}
	return gversion.Compare(candidate, installed)
}

func UpdateProfileWithPlanWithOptions(paths platform.AppPaths, name string, makeCurrent bool, opts ExecutionOptions, onPlan func(PackageUpdatePlan)) error {
	var settings domain.Settings
	var err error
	if name == "" {
		settings, err = config.LoadDefaultSettingsWithOptions(paths, opts.DryRun)
	} else {
		settings, err = config.LoadNamedSettingsWithOptions(paths, name, opts.DryRun)
	}
	if err != nil {
		return err
	}
	active, err := config.LoadSettingsWithOptions(paths, opts.DryRun)
	if err != nil {
		return err
	}
	db, err := store.LoadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	return UpdateProfileLoaded(paths, makeCurrent, opts, onPlan, settings, active, db)
}

// UpdateProfileLoaded is UpdateProfileWithPlanWithOptions with
// caller-loaded state (PERF-11): settings is the target profile's
// settings (resolved by the caller from the profile name — the default
// profile when empty, else the named one), active the
// currently-loaded profile's, db the database snapshot. Callers must
// load with the same dry-run mode as opts.DryRun.
func UpdateProfileLoaded(paths platform.AppPaths, makeCurrent bool, opts ExecutionOptions, onPlan func(PackageUpdatePlan), settings, active domain.Settings, db domain.Database) error {
	newSettings := config.CloneSettings(settings)
	newSettings.Enabled = []string{}
	profileDB := store.DatabaseForProfile(db, settings)
	plan := newPackagePlanWithOptions(opts)
	plan.ParallelDownload = true
	for _, spec := range settings.Enabled {
		packageName, oldVersion, err := gversion.ParseStoredPackageVersion(spec)
		if err != nil {
			return err
		}
		preferredRepo := ""
		if installed, exists := profileDB.Packages[gversion.NormalizePackageName(packageName)]; exists {
			preferredRepo = installed.Source
		}
		repo, _, resolvedVersion, _, err := repositoryLoader.FindVersionCached(opts.context(), settings, packageName, oldVersion, preferredRepo, opts.cacheOptions(), plan.Indexes)
		if err != nil {
			return err
		}
		if err := ResolvePackage(paths, settings, profileDB, plan, repo, packageName, resolvedVersion, true); err != nil {
			return err
		}
		if strings.EqualFold(resolvedVersion, "latest") || !gversion.IsValid(resolvedVersion) {
			return apperrors.New("invalid_version", "resolver did not produce a concrete package version")
		}
		if err := config.SetEnabledPackage(&newSettings, packageName, resolvedVersion); err != nil {
			return err
		}
	}
	newActive := active
	if makeCurrent || active.ProfilePath == settings.ProfilePath {
		newActive = newSettings
	}
	if onPlan != nil {
		onPlan(PackageUpdatePlan{Changes: packagePlanChanges(paths, profileDB.Packages, plan), ResolvedCount: len(settings.Enabled)})
	}
	if opts.DryRun {
		return nil
	}
	changes := packagePlanChanges(paths, profileDB.Packages, plan)
	if plan.Resolved != nil {
		for key, pkg := range profileDB.Packages {
			if _, retained := plan.Resolved[key]; !retained {
				changes = append(changes, domain.PackageTransactionItem{Package: pkg, Action: "Remove"})
			}
		}
	}
	if err := downloadPendingPackages(plan); err != nil {
		return err
	}
	return commitPackagePlan(paths, db, plan, settings, newSettings, active, newActive, makeCurrent)
}

func packageChangeAction(previous, next domain.InstalledPackage, hadPrevious bool) string {
	if !hadPrevious {
		return "Install"
	}
	comparison, err := gversion.Compare(next.Version, previous.Version)
	if err == nil {
		switch {
		case comparison > 0:
			return "Update"
		case comparison < 0:
			return "Downgrade"
		}
	}
	return "Reinstall"
}

func cloneFileModes(modes map[string]uint32) map[string]uint32 {
	if modes == nil {
		return nil
	}
	clone := make(map[string]uint32, len(modes))
	for path, mode := range modes {
		clone[path] = mode
	}
	return clone
}
