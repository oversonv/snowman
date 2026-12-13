package snowman

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/repository/apt"
)

func envInstall(paths AppPaths, spec string) error {
	return envInstallWithPlan(paths, spec, nil)
}

type packageInstallPlan struct {
	Changes          []PackageTransactionItem
	Roots            []packageInstallRoot
	Root             InstalledPackage
	Previous         InstalledPackage
	HadPrevious      bool
	ExplicitlyAdded  bool
	ResolvedCount    int
	HostDependencies []string
}

type packageInstallRoot struct {
	Root            InstalledPackage
	Previous        InstalledPackage
	HadPrevious     bool
	ExplicitlyAdded bool
}

func envInstallWithPlan(paths AppPaths, spec string, onPlan func(packageInstallPlan)) error {
	return envInstallWithProgress(paths, spec, nil, onPlan)
}

func envInstallWithProgress(paths AppPaths, spec string, onStart func(), onPlan func(packageInstallPlan)) error {
	return envInstallForProfileWithProgress(paths, spec, "", onStart, onPlan)
}

func envInstallForProfileWithProgress(paths AppPaths, spec, profile string, onStart func(), onPlan func(packageInstallPlan)) error {
	return envInstallManyForProfileWithProgress(paths, []string{spec}, profile, onStart, onPlan)
}

type packageInstallRequest struct {
	Repo            string
	Name            string
	Version         string
	SelectedVersion string
	ResolvedRepo    string
}

func envInstallManyForProfileWithProgress(paths AppPaths, specs []string, profile string, onStart func(), onPlan func(packageInstallPlan)) error {
	return envInstallManyForProfileWithProgressWithOptions(paths, specs, profile, ExecutionOptions{}, onStart, onPlan)
}

func envInstallManyForProfileWithProgressWithOptions(paths AppPaths, specs []string, profile string, opts ExecutionOptions, onStart func(), onPlan func(packageInstallPlan)) error {
	if len(specs) == 0 {
		return appError("invalid_env_install_format", "at least one package spec is required")
	}
	requests := make([]packageInstallRequest, 0, len(specs))
	requestByName := map[string]packageInstallRequest{}
	for _, spec := range specs {
		repo, name, version, err := parseInstallSpec(spec)
		if err != nil {
			return err
		}
		if version == "" {
			return appError("invalid_env_install_format", spec+"; version is required")
		}
		key := normalizePackageName(name)
		if previous, exists := requestByName[key]; exists {
			if previous.Repo != repo || !sameRequestedVersion(previous.Version, version) {
				return appError("dependency_conflict", name+" was requested more than once with different source or version")
			}
			continue
		}
		request := packageInstallRequest{Repo: repo, Name: name, Version: version}
		requestByName[key] = request
		requests = append(requests, request)
	}
	settings, err := loadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
	if err != nil {
		return err
	}
	for _, request := range requests {
		if request.Repo != "" {
			if _, exists := repositoryChannel(settings, request.Repo); !exists {
				return appError("channel_not_found", request.Repo)
			}
		}
	}
	active, err := loadSettingsWithOptions(paths, opts.DryRun)
	if err != nil {
		return err
	}
	newSettings := cloneSettings(settings)
	db, err := loadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	if err := ensureProfileClosureWithMissingArtifacts(paths, &db, settings, true); err != nil {
		return err
	}
	profileDB := databaseForProfile(db, settings)
	plan := newPackagePlanWithOptions(opts)
	plan.ParallelDownload = true
	// Validate that every explicitly requested package exists before showing
	// resolver progress. Invalid package names should fail without a spinner.
	for i := range requests {
		request := &requests[i]
		request.ResolvedRepo, _, request.SelectedVersion, _, err = apt.FindRepositoryVersionCached(opts.context(), settings, request.Name, request.Version, request.Repo, opts.cacheOptions(), plan.Indexes)
		if err != nil {
			return err
		}
	}
	if onStart != nil {
		onStart()
	}
	for _, request := range requests {
		if err := resolvePackage(paths, settings, profileDB, plan, request.ResolvedRepo, request.Name, request.SelectedVersion, false); err != nil {
			return err
		}
		root, ok := plan.Resolved[normalizePackageName(request.Name)]
		if !ok || !isValidVersion(root.Version) {
			return appError("invalid_version", "resolver did not produce a concrete package version for "+request.Name)
		}
		if err := setEnabledPackage(&newSettings, request.Name, root.Version); err != nil {
			return err
		}
	}
	for _, target := range newSettings.Enabled {
		rootName, rootVersion, parseErr := parseStoredPackageVersion(target)
		if parseErr != nil {
			return parseErr
		}
		if resolved, ok := plan.Resolved[normalizePackageName(rootName)]; ok && versionsEqual(resolved.Version, rootVersion) {
			continue
		}
		preferredRepo := ""
		if installed, exists := profileDB.Packages[normalizePackageName(rootName)]; exists {
			preferredRepo = installed.Source
		}
		rootRepo, _, selectedVersion, _, selectErr := apt.FindRepositoryVersionCached(opts.context(), settings, rootName, rootVersion, preferredRepo, opts.cacheOptions(), plan.Indexes)
		if selectErr != nil {
			return selectErr
		}
		if err := resolvePackage(paths, settings, profileDB, plan, rootRepo, rootName, selectedVersion, false); err != nil {
			return err
		}
	}
	changes := packagePlanChanges(paths, profileDB.Packages, plan)
	if onPlan != nil {
		resolvedCount := len(plan.Resolved)
		if resolvedCount == 0 {
			resolvedCount = len(requests)
		}
		rootResults := make([]packageInstallRoot, 0, len(requests))
		for _, request := range requests {
			key := normalizePackageName(request.Name)
			root := plan.Resolved[key]
			previous, hadPrevious := profileDB.Packages[key]
			if root.Name == "" && hadPrevious {
				root = previous
			}
			explicitlyEnabled := false
			for _, enabledSpec := range settings.Enabled {
				enabledName, _, parseErr := parseStoredPackageVersion(enabledSpec)
				if parseErr == nil && normalizePackageName(enabledName) == key {
					explicitlyEnabled = true
					break
				}
			}
			rootResults = append(rootResults, packageInstallRoot{Root: root, Previous: previous, HadPrevious: hadPrevious, ExplicitlyAdded: !explicitlyEnabled})
		}
		firstRoot := packageInstallRoot{}
		if len(rootResults) > 0 {
			firstRoot = rootResults[0]
		}
		onPlan(packageInstallPlan{
			Changes:         changes,
			Roots:           rootResults,
			Root:            firstRoot.Root,
			Previous:        firstRoot.Previous,
			HadPrevious:     firstRoot.HadPrevious,
			ExplicitlyAdded: firstRoot.ExplicitlyAdded,
			ResolvedCount:   resolvedCount,
		})
	}
	if opts.DryRun {
		return nil
	}
	if err := downloadPendingPackages(plan); err != nil {
		return err
	}
	newActive := active
	if active.ProfilePath == settings.ProfilePath {
		newActive = newSettings
	}
	return commitPackagePlan(paths, db, plan, settings, newSettings, active, newActive, false)
}

func sameRequestedVersion(a, b string) bool {
	if strings.EqualFold(a, "latest") || strings.EqualFold(b, "latest") {
		return strings.EqualFold(a, b)
	}
	return versionsEqual(a, b)
}

func packagePlanChanges(paths AppPaths, current map[string]InstalledPackage, plan *packagePlan) []PackageTransactionItem {
	changes := make([]PackageTransactionItem, 0)
	for key, pkg := range plan.Resolved {
		installed, exists := current[key]
		if exists && installed.Dir == pkg.Dir && !plan.Replace[key] {
			continue
		}
		item := PackageTransactionItem{Package: pkg, DownloadSize: plan.DownloadSizes[key], Action: packageChangeAction(installed, pkg, exists)}
		if artifact, ok := plan.Artifacts[key]; ok {
			item.InstalledSize = artifact.InstalledSize
		} else if size, err := packageStorePayloadSize(paths, pkg); err == nil {
			item.InstalledSize = size
		}
		changes = append(changes, item)
	}
	return changes
}

func packageClosureChanges(current, resolved map[string]InstalledPackage) []PackageTransactionItem {
	changes := make([]PackageTransactionItem, 0)
	for key, installed := range current {
		retained, exists := resolved[key]
		if !exists || retained.Dir != installed.Dir {
			changes = append(changes, PackageTransactionItem{Package: installed, Action: "Remove"})
		}
	}
	return changes
}

func packageStorePayloadSize(paths AppPaths, pkg InstalledPackage) (int64, error) {
	root := filepath.Join(paths.Store, pkg.Dir, "payload")
	var size int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			if info.Size() > int64(^uint64(0)>>1)-size {
				return fmt.Errorf("package payload size overflows int64")
			}
			size += info.Size()
		}
		return nil
	})
	return size, err
}

func envRemove(paths AppPaths, spec string) error {
	return envRemoveWithPlan(paths, spec, nil)
}

func envRemoveWithPlan(paths AppPaths, spec string, onPlan func([]PackageTransactionItem)) error {
	return envRemoveWithProgress(paths, spec, nil, onPlan)
}

func envRemoveWithProgress(paths AppPaths, spec string, onStart func(), onPlan func([]PackageTransactionItem)) error {
	return envRemoveForProfileWithProgress(paths, spec, "", onStart, onPlan)
}

func envRemoveForProfileWithProgress(paths AppPaths, spec, profile string, onStart func(), onPlan func([]PackageTransactionItem)) error {
	return envRemoveManyForProfileWithProgress(paths, []string{spec}, profile, onStart, onPlan)
}

func envRemoveManyForProfileWithProgress(paths AppPaths, specs []string, profile string, onStart func(), onPlan func([]PackageTransactionItem)) error {
	return envRemoveManyForProfileWithProgressWithOptions(paths, specs, profile, ExecutionOptions{}, onStart, onPlan)
}

func envRemoveManyForProfileWithProgressWithOptions(paths AppPaths, specs []string, profile string, opts ExecutionOptions, onStart func(), onPlan func([]PackageTransactionItem)) error {
	if len(specs) == 0 {
		return appError("invalid_env_remove_format", "at least one package spec is required")
	}
	settings, err := loadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
	if err != nil {
		return err
	}
	active, err := loadSettingsWithOptions(paths, opts.DryRun)
	if err != nil {
		return err
	}
	db, err := loadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	if err := ensureProfileClosure(paths, &db, settings); err != nil {
		return err
	}
	available := packagesForProfile(db, settings.ProfileName)
	targets := map[string]InstalledPackage{}
	for _, spec := range specs {
		name, version, parseErr := parseRemoveSpec(spec)
		if parseErr != nil {
			return parseErr
		}
		key := normalizePackageName(name)
		installed, exists := available[key]
		if !exists || (!strings.EqualFold(version, "latest") && !versionsEqual(installed.Version, version)) {
			return appError("package_not_installed", spec)
		}
		if previous, duplicate := targets[key]; duplicate {
			if !versionsEqual(previous.Version, installed.Version) {
				return appError("dependency_conflict", name+" was requested for removal with conflicting versions")
			}
			continue
		}
		targets[key] = installed
	}
	if onStart != nil {
		onStart()
	}
	newSettings := cloneSettings(settings)
	for _, installed := range targets {
		if err := removeEnabledPackage(&newSettings, installed.Name, installed.Version); err != nil {
			return err
		}
	}
	closure, err := closureFromEnabled(paths, newSettings, available)
	if err != nil {
		return err
	}
	for key, installed := range targets {
		if _, stillRequired := closure[key]; stillRequired {
			return appError("package_required", formatPackageVersion(installed.Name, installed.Version)+" is required by another installed package")
		}
	}
	plan := newPackagePlanWithOptions(opts)
	plan.ParallelDownload = true
	plan.Resolved = closure
	for _, installed := range targets {
		plan.RemoveArtifacts = append(plan.RemoveArtifacts, installed)
	}
	if onPlan != nil {
		onPlan(packageClosureChanges(available, closure))
	}
	newActive := active
	if active.ProfilePath == settings.ProfilePath {
		newActive = newSettings
	}
	return commitPackagePlan(paths, db, plan, settings, newSettings, active, newActive, false)
}

func closureFromEnabled(paths AppPaths, settings Settings, available map[string]InstalledPackage) (map[string]InstalledPackage, error) {
	return closureFromEnabledWithPlanned(paths, settings, available, nil)
}

func closureFromEnabledWithPlanned(paths AppPaths, settings Settings, available, planned map[string]InstalledPackage) (map[string]InstalledPackage, error) {
	closure := map[string]InstalledPackage{}
	visiting := map[string]bool{}
	var include func(string, string) error
	include = func(name, version string) error {
		key := normalizePackageName(name)
		if existing, ok := closure[key]; ok {
			if versionsEqual(existing.Version, version) {
				return nil
			}
			return appError("dependency_conflict", name+" has incompatible profile versions")
		}
		pkg, ok := available[key]
		plannedPackage := false
		if candidate, exists := planned[key]; exists && versionsEqual(candidate.Version, version) {
			pkg = candidate
			ok = true
			plannedPackage = true
		}
		if !ok || !versionsEqual(pkg.Version, version) || !plannedPackage && verifyStoredPackage(paths, pkg) != nil {
			return appError("package_not_installed", formatPackageVersion(name, version)+"; run profiles update to repair the profile closure")
		}
		if visiting[key] {
			return appError("dependency_cycle", name)
		}
		visiting[key] = true
		closure[key] = pkg
		for _, dependency := range pkg.Dependencies {
			alternatives, err := parseDependencyGroup(dependency)
			if err != nil {
				return err
			}
			satisfied := false
			for _, alternative := range alternatives {
				dependencyName, constraint := alternative[0], alternative[1]
				if systemVersion, ok := systemPackageVersion(dependencyName); ok {
					if match, _ := versionSatisfies(systemVersion, constraint); match {
						satisfied = true
						break
					}
				}
				if candidate, ok := available[normalizePackageName(dependencyName)]; ok {
					if match, _ := versionSatisfies(candidate.Version, constraint); match {
						if err := include(dependencyName, candidate.Version); err != nil {
							return err
						}
						satisfied = true
						break
					}
				}
			}
			if !satisfied {
				return appError("dependency_not_found", pkg.Name+" requires "+dependency)
			}
		}
		delete(visiting, key)
		return nil
	}
	for _, spec := range settings.Enabled {
		name, version, err := parseStoredPackageVersion(spec)
		if err != nil {
			return nil, err
		}
		if err := include(name, version); err != nil {
			return nil, err
		}
	}
	return closure, nil
}

func setFreeze(paths AppPaths, spec string, frozen bool) error {
	return setFreezeForProfile(paths, spec, "", frozen)
}

func setFreezeForProfile(paths AppPaths, spec, profile string, frozen bool) error {
	name, version, err := parseFreezeSpec(spec)
	if err != nil {
		return err
	}
	settings, err := loadEnvironmentSettings(paths, profile)
	if err != nil {
		return err
	}
	db, err := loadDatabase(paths.Database)
	if err != nil {
		return err
	}
	if err := ensureProfileClosure(paths, &db, settings); err != nil {
		return err
	}
	key := normalizePackageName(name)
	p, ok := packagesForProfile(db, settings.ProfileName)[key]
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
	active, err := loadSettings(paths)
	if err != nil {
		return err
	}
	plan := newPackagePlan()
	plan.ParallelDownload = true
	plan.Resolved = packagesForProfile(db, settings.ProfileName)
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
	settings, err := loadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
	if err != nil {
		return err
	}
	db, err := loadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	if err := ensureProfileClosure(paths, &db, settings); err != nil {
		return err
	}
	profileDB := databaseForProfile(db, settings)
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
	sortStrings(updateKeys)
	if len(updateKeys) == 0 {
		if onPlan != nil {
			onPlan(result)
		}
		return nil
	}
	plan := newPackagePlanWithOptions(opts)
	plan.ParallelDownload = true
	newSettings := cloneSettings(settings)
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
		if err := setEnabledPackage(&newSettings, installed.Name, latest); err != nil {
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
	active, err := loadSettingsWithOptions(paths, opts.DryRun)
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
		settings, err = loadDefaultSettingsWithOptions(paths, opts.DryRun)
	} else {
		settings, err = loadNamedSettingsWithOptions(paths, name, opts.DryRun)
	}
	if err != nil {
		return err
	}
	newSettings := cloneSettings(settings)
	newSettings.Enabled = []string{}
	active, err := loadSettingsWithOptions(paths, opts.DryRun)
	if err != nil {
		return err
	}
	db, err := loadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	profileDB := databaseForProfile(db, settings)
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
		if err := setEnabledPackage(&newSettings, packageName, resolvedVersion); err != nil {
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
