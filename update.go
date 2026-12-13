package snowman

import (
	"github.com/oversonv/snowman/internal/store"
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/repository/apt"
	"sort"
)

func setFreeze(paths AppPaths, spec string, frozen bool) error {
	return setFreezeForProfile(paths, spec, "", frozen)
}

func setFreezeForProfile(paths AppPaths, spec, profile string, frozen bool) error {
	name, version, err := parseFreezeSpec(spec)
	if err != nil {
		return err
	}
	settings, err := config.LoadEnvironmentSettings(paths, profile)
	if err != nil {
		return err
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		return err
	}
	if err := store.EnsureProfileClosure(paths, &db, settings); err != nil {
		return err
	}
	key := normalizePackageName(name)
	p, ok := store.PackagesForProfile(db, settings.ProfileName)[key]
	if !ok {
		return appError("package_not_installed", spec)
	}
	if version == "" {
		version = p.Version
	} else if !versionsEqual(p.Version, version) {
		return appError("package_not_installed", spec)
	}
	currentlyFrozen := versionsEqual(db.ProfileFrozen[settings.ProfileName][key], version)
	if currentlyFrozen == frozen {
		if frozen {
			return nil
		}
		return appError("package_not_frozen", spec)
	}
	active, err := config.LoadSettings(paths)
	if err != nil {
		return err
	}
	plan := newPackagePlan()
	plan.ParallelDownload = true
	plan.Resolved = store.PackagesForProfile(db, settings.ProfileName)
	plan.Frozen = map[string]string{}
	for packageName, packageVersion := range db.ProfileFrozen[settings.ProfileName] {
		plan.Frozen[packageName] = packageVersion
	}
	if frozen {
		plan.Frozen[key] = version
	} else {
		delete(plan.Frozen, key)
	}
	return commitPackagePlan(paths, db, plan, settings, settings, active, active, false)
}

func setUpdate(paths AppPaths) error {
	return updateProfile(paths, "", true)
}

func updateProfile(paths AppPaths, name string, makeCurrent bool) error {
	return updateProfileWithPlan(paths, name, makeCurrent, nil)
}

type packageUpdatePlan struct {
	Changes       []PackageTransactionItem
	ResolvedCount int
}

type envUpdatePlan struct {
	Channel     string
	Selector    string
	Profile     string
	TargetCount int
	Changes     []PackageTransactionItem
	Frozen      []InstalledPackage
	Unavailable []InstalledPackage
}

// updateEnvironmentWithPlan upgrades roots in the currently loaded profile.
// The channel is mandatory so an update never silently changes package source.
func updateEnvironmentWithPlan(paths AppPaths, spec string, onStart func(), onPlan func(envUpdatePlan)) error {
	return updateEnvironmentForProfileWithPlan(paths, spec, "", onStart, onPlan)
}

func updateEnvironmentForProfileWithPlan(paths AppPaths, spec, profile string, onStart func(), onPlan func(envUpdatePlan)) error {
	return updateEnvironmentForProfileWithPlanWithOptions(paths, spec, profile, ExecutionOptions{}, onStart, onPlan)
}

func updateEnvironmentForProfileWithPlanWithOptions(paths AppPaths, spec, profile string, opts ExecutionOptions, onStart func(), onPlan func(envUpdatePlan)) error {
	repo, selector, err := parseUpdateSpec(spec)
	if err != nil {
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
	if err := store.EnsureProfileClosure(paths, &db, settings); err != nil {
		return err
	}
	profileDB := store.DatabaseForProfile(db, settings)
	if repo != "" {
		if _, exists := repositoryChannel(settings, repo); !exists {
			return appError("channel_not_found", repo)
		}
	}
	selected := map[string]InstalledPackage{}
	selectedKey := normalizePackageName(selector)
	for _, enabled := range settings.Enabled {
		name, _, parseErr := parseStoredPackageVersion(enabled)
		if parseErr != nil {
			return parseErr
		}
		pkg, installed := profileDB.Packages[normalizePackageName(name)]
		if !installed {
			continue
		}
		if strings.EqualFold(selector, "all") {
			if repo == "" || pkg.Source == repo {
				selected[normalizePackageName(name)] = pkg
			}
		} else if normalizePackageName(name) == selectedKey {
			selected[normalizePackageName(name)] = pkg
		}
	}
	if !strings.EqualFold(selector, "all") && len(selected) == 0 {
		return appError("package_not_installed", selector+" in the currently loaded profile")
	}

	channelLabel := repo
	if channelLabel == "" {
		channelLabel = "all"
	}
	result := envUpdatePlan{Channel: channelLabel, Selector: selector, Profile: strings.TrimSuffix(settings.ProfileName, ".toml"), TargetCount: len(selected)}
	if len(selected) == 0 {
		if onPlan != nil {
			onPlan(result)
		}
		return nil
	}
	updateKeys := make([]string, 0, len(selected))
	for key, pkg := range selected {
		if pkg.Frozen {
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
	plan.ParallelDownload = true
	newSettings := config.CloneSettings(settings)
	for _, key := range updateKeys {
		installed := selected[key]
		pkgRepo := repo
		if pkgRepo == "" {
			pkgRepo = installed.Source
		}
		channel, exists := repositoryChannel(settings, pkgRepo)
		if !exists {
			return appError("channel_not_found", pkgRepo)
		}
		index, err := apt.LoadRepositoryIndexCached(opts.context(), channel, opts.cacheOptions(), plan.Indexes)
		if err != nil {
			return err
		}
		entry, latest, found := latestRepositoryVersion(index.Packages[key])
		if !found {
			if !strings.EqualFold(selector, "all") {
				return appError("version_not_found", installed.Name+" latest in channel "+pkgRepo)
			}
			result.Unavailable = append(result.Unavailable, installed)
			continue
		}
		comparison, compareErr := compareRepositoryVersions(latest, installed.Version, entry.Debian)
		if compareErr != nil {
			return appError("invalid_version", compareErr.Error())
		}
		if comparison <= 0 {
			continue
		}
		if onStart != nil {
			onStart()
			onStart = nil
		}
		if err := resolvePackage(paths, settings, profileDB, plan, pkgRepo, installed.Name, latest, false); err != nil {
			return err
		}
		if err := config.SetEnabledPackage(&newSettings, installed.Name, latest); err != nil {
			return err
		}
	}
	available := make(map[string]InstalledPackage, len(profileDB.Packages)+len(plan.Resolved))
	for key, pkg := range profileDB.Packages {
		available[key] = pkg
	}
	for key, pkg := range plan.Resolved {
		available[key] = pkg
	}
	closure, err := closureFromEnabledWithPlanned(paths, newSettings, available, plan.Resolved)
	if err != nil {
		return err
	}
	plan.Resolved = closure
	result.Changes = packagePlanChanges(paths, profileDB.Packages, plan)
	for key, pkg := range profileDB.Packages {
		if _, retained := closure[key]; !retained {
			result.Changes = append(result.Changes, PackageTransactionItem{Package: pkg, Action: "Remove"})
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
	active, err := config.LoadSettingsWithOptions(paths, opts.DryRun)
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
		return compareDebianVersions(candidate, installed)
	}
	return compareVersions(candidate, installed)
}

func updateProfileWithPlan(paths AppPaths, name string, makeCurrent bool, onPlan func(packageUpdatePlan)) error {
	return updateProfileWithPlanWithOptions(paths, name, makeCurrent, ExecutionOptions{}, onPlan)
}

func updateProfileWithPlanWithOptions(paths AppPaths, name string, makeCurrent bool, opts ExecutionOptions, onPlan func(packageUpdatePlan)) error {
	var settings Settings
	var err error
	if name == "" {
		settings, err = config.LoadDefaultSettingsWithOptions(paths, opts.DryRun)
	} else {
		settings, err = config.LoadNamedSettingsWithOptions(paths, name, opts.DryRun)
	}
	if err != nil {
		return err
	}
	newSettings := config.CloneSettings(settings)
	newSettings.Enabled = []string{}
	active, err := config.LoadSettingsWithOptions(paths, opts.DryRun)
	if err != nil {
		return err
	}
	db, err := store.LoadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	profileDB := store.DatabaseForProfile(db, settings)
	plan := newPackagePlanWithOptions(opts)
	plan.ParallelDownload = true
	for _, spec := range settings.Enabled {
		packageName, oldVersion, err := parseStoredPackageVersion(spec)
		if err != nil {
			return err
		}
		preferredRepo := ""
		if installed, exists := profileDB.Packages[normalizePackageName(packageName)]; exists {
			preferredRepo = installed.Source
		}
		repo, _, resolvedVersion, _, err := apt.FindRepositoryVersionCached(opts.context(), settings, packageName, oldVersion, preferredRepo, opts.cacheOptions(), plan.Indexes)
		if err != nil {
			return err
		}
		if err := resolvePackage(paths, settings, profileDB, plan, repo, packageName, resolvedVersion, true); err != nil {
			return err
		}
		if strings.EqualFold(resolvedVersion, "latest") || !isValidVersion(resolvedVersion) {
			return appError("invalid_version", "resolver did not produce a concrete package version")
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
		onPlan(packageUpdatePlan{Changes: packagePlanChanges(paths, profileDB.Packages, plan), ResolvedCount: len(settings.Enabled)})
	}
	if opts.DryRun {
		return nil
	}
	changes := packagePlanChanges(paths, profileDB.Packages, plan)
	if plan.Resolved != nil {
		for key, pkg := range profileDB.Packages {
			if _, retained := plan.Resolved[key]; !retained {
				changes = append(changes, PackageTransactionItem{Package: pkg, Action: "Remove"})
			}
		}
	}
	if err := downloadPendingPackages(plan); err != nil {
		return err
	}
	return commitPackagePlan(paths, db, plan, settings, newSettings, active, newActive, makeCurrent)
}

func packageChangeAction(previous, next InstalledPackage, hadPrevious bool) string {
	if !hadPrevious {
		return "Install"
	}
	comparison, err := compareVersions(next.Version, previous.Version)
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
