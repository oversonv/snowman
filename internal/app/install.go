package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

type PackageInstallPlan struct {
	Changes          []domain.PackageTransactionItem
	Roots            []PackageInstallRoot
	Root             domain.InstalledPackage
	Previous         domain.InstalledPackage
	HadPrevious      bool
	ExplicitlyAdded  bool
	ResolvedCount    int
	HostDependencies []string
}

type PackageInstallRoot struct {
	Root            domain.InstalledPackage
	Previous        domain.InstalledPackage
	HadPrevious     bool
	ExplicitlyAdded bool
}

type packageInstallRequest struct {
	Repo            string
	Name            string
	Version         string
	SelectedVersion string
	ResolvedRepo    string
}

func parseInstallRequests(specs []string) ([]packageInstallRequest, error) {
	if len(specs) == 0 {
		return nil, apperrors.New("invalid_env_install_format", "at least one package spec is required")
	}
	requests := make([]packageInstallRequest, 0, len(specs))
	requestByName := map[string]packageInstallRequest{}
	for _, spec := range specs {
		repo, name, version, err := gversion.ParseInstallSpec(spec)
		if err != nil {
			return nil, err
		}
		if version == "" {
			return nil, apperrors.New("invalid_env_install_format", spec+"; version is required")
		}
		key := gversion.NormalizePackageName(name)
		if previous, exists := requestByName[key]; exists {
			if previous.Repo != repo || !sameRequestedVersion(previous.Version, version) {
				return nil, apperrors.New("dependency_conflict", name+" was requested more than once with different source or version")
			}
			continue
		}
		request := packageInstallRequest{Repo: repo, Name: name, Version: version}
		requestByName[key] = request
		requests = append(requests, request)
	}
	return requests, nil
}

// checkInstallRequestChannels is the per-request channel_not_found
// check. At base it ran after the target-settings load and BEFORE the
// active-settings and DB loads; the wrapper preserves that position
// exactly so direct callers keep the base error precedence and no
// writable active/DB migration runs on the channel-error path. The
// Loaded variant rechecks (harmless) for CLI callers whose state was
// already loaded by Bootstrap.
func checkInstallRequestChannels(requests []packageInstallRequest, settings domain.Settings) error {
	for _, request := range requests {
		if request.Repo != "" {
			if _, exists := apt.RepositoryChannel(settings, request.Repo); !exists {
				return apperrors.New("channel_not_found", request.Repo)
			}
		}
	}
	return nil
}

func EnvInstallManyForProfileWithProgressWithOptions(paths platform.AppPaths, specs []string, profile string, opts ExecutionOptions, onStart func(), onPlan func(PackageInstallPlan)) error {
	// Parse before loading, preserving the original error precedence.
	requests, err := parseInstallRequests(specs)
	if err != nil {
		return err
	}
	settings, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
	if err != nil {
		return err
	}
	if err := checkInstallRequestChannels(requests, settings); err != nil {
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
	return EnvInstallManyLoaded(paths, specs, opts, onStart, onPlan, settings, active, db)
}

// EnvInstallManyLoaded is EnvInstallManyForProfileWithProgressWithOptions
// with caller-loaded state (PERF-11): settings is the target profile's
// settings (the profile argument of the loading variant), active is the
// currently-loaded profile's settings, and db is the database snapshot.
// The CLI dispatcher passes its Bootstrap snapshot (loading the target
// profile settings itself only when a non-active profile was named), so
// one invocation loads each input once. Callers must load with the same
// dry-run mode as opts.DryRun.
func EnvInstallManyLoaded(paths platform.AppPaths, specs []string, opts ExecutionOptions, onStart func(), onPlan func(PackageInstallPlan), settings, active domain.Settings, db domain.Database) error {
	requests, err := parseInstallRequests(specs)
	if err != nil {
		return err
	}
	if err := checkInstallRequestChannels(requests, settings); err != nil {
		return err
	}
	newSettings := config.CloneSettings(settings)
	verified := map[string]error{}
	if err := store.EnsureProfileClosureWithMissingArtifactsWithCache(paths, &db, settings, true, verified); err != nil {
		return err
	}
	profileDB := store.DatabaseForProfile(db, settings)
	plan := newPackagePlanWithOptions(opts)
	seedPlanVerifiedDirs(plan, verified)
	plan.ParallelDownload = true
	// Validate that every explicitly requested package exists before showing
	// resolver progress. Invalid package names should fail without a spinner.
	for i := range requests {
		request := &requests[i]
		request.ResolvedRepo, _, request.SelectedVersion, _, err = repositoryLoader.FindVersionCached(opts.context(), settings, request.Name, request.Version, request.Repo, opts.cacheOptions(), plan.Indexes)
		if err != nil {
			return err
		}
		// Lane F2 (spec 02 §B.1): record every command-line pin BEFORE
		// any root resolves, so dependency resolution prefers a
		// satisfying pin regardless of argument order. The pin set
		// also marks the explicit roots --reinstall applies to.
		pinKey := gversion.NormalizePackageName(request.Name)
		plan.ExplicitPins[pinKey] = explicitPin{Repo: request.ResolvedRepo, Name: request.Name, Version: request.SelectedVersion}
		plan.ExplicitRoots[pinKey] = true
	}
	if onStart != nil {
		onStart()
	}
	for _, request := range requests {
		if err := ResolvePackage(paths, settings, profileDB, plan, request.ResolvedRepo, request.Name, request.SelectedVersion, false); err != nil {
			return err
		}
		root, ok := plan.Resolved[gversion.NormalizePackageName(request.Name)]
		if !ok || !gversion.IsValid(root.Version) {
			return apperrors.New("invalid_version", "resolver did not produce a concrete package version for "+request.Name)
		}
		if err := config.SetEnabledPackage(&newSettings, request.Name, root.Version); err != nil {
			return err
		}
	}
	for _, target := range newSettings.Enabled {
		rootName, rootVersion, parseErr := gversion.ParseStoredPackageVersion(target)
		if parseErr != nil {
			return parseErr
		}
		if resolved, ok := plan.Resolved[gversion.NormalizePackageName(rootName)]; ok && gversion.Equal(resolved.Version, rootVersion) {
			continue
		}
		// Untouched enabled roots whose stored spec still matches the
		// installed artifact are seeded from the installed state (see
		// seedInstalledRootClosure) instead of being re-resolved through
		// the repository index: the rolling Termux index keeps only the
		// newest versions, so an unrelated install must neither fail with
		// version_not_found for a root that fell out of the index nor
		// silently upgrade one. Roots that are not seed-eligible (spec
		// differs from the installed version, artifact unverified, an
		// explicit pin/reinstall targets them, or the installed closure
		// cannot be walked) keep the index-resolution path below.
		if seedInstalledRootClosure(paths, plan, profileDB, rootName, rootVersion, verified) {
			continue
		}
		preferredRepo := ""
		if installed, exists := profileDB.Packages[gversion.NormalizePackageName(rootName)]; exists {
			preferredRepo = installed.Source
		}
		rootRepo, _, selectedVersion, _, selectErr := repositoryLoader.FindVersionCached(opts.context(), settings, rootName, rootVersion, preferredRepo, opts.cacheOptions(), plan.Indexes)
		if selectErr != nil {
			return selectErr
		}
		if err := ResolvePackage(paths, settings, profileDB, plan, rootRepo, rootName, selectedVersion, false); err != nil {
			return err
		}
	}
	if opts.NoDeps {
		// --no-deps skipped dependency closure for every resolve above,
		// including the pre-existing enabled roots re-resolved here for
		// the profile closure. Retain whatever was already in the
		// profile closure so installing one package with --no-deps
		// does not silently drop previously installed dependencies of
		// other roots (or of the named package itself); nothing new is
		// pulled in.
		for key, pkg := range profileDB.Packages {
			if _, ok := plan.Resolved[key]; !ok {
				plan.Resolved[key] = pkg
			}
		}
	}
	changes := packagePlanChanges(paths, profileDB.Packages, plan)
	if onPlan != nil {
		resolvedCount := len(plan.Resolved)
		if resolvedCount == 0 {
			resolvedCount = len(requests)
		}
		rootResults := make([]PackageInstallRoot, 0, len(requests))
		for _, request := range requests {
			key := gversion.NormalizePackageName(request.Name)
			root := plan.Resolved[key]
			previous, hadPrevious := profileDB.Packages[key]
			if root.Name == "" && hadPrevious {
				root = previous
			}
			explicitlyEnabled := false
			for _, enabledSpec := range settings.Enabled {
				enabledName, _, parseErr := gversion.ParseStoredPackageVersion(enabledSpec)
				if parseErr == nil && gversion.NormalizePackageName(enabledName) == key {
					explicitlyEnabled = true
					break
				}
			}
			rootResults = append(rootResults, PackageInstallRoot{Root: root, Previous: previous, HadPrevious: hadPrevious, ExplicitlyAdded: !explicitlyEnabled})
		}
		firstRoot := PackageInstallRoot{}
		if len(rootResults) > 0 {
			firstRoot = rootResults[0]
		}
		onPlan(PackageInstallPlan{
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

// seedInstalledRootClosure seeds plan.Resolved with the installed
// package for an untouched enabled root plus its transitive installed
// closure, without any repository-index lookup, and reports whether
// seeding succeeded. It succeeds only when ALL of the following hold:
//
//   - profileDB has the root and its version equals the stored spec
//     version (a bumped spec keeps the index-resolution path, which
//     surfaces the intended Update);
//   - the root is not an explicit command-line root/pin at a different
//     version and is not marked for replacement (--reinstall);
//   - every package in the transitive installed closure verifies
//     against the store (via the invocation-wide verified cache, so
//     artifacts the strict closure pass already hashed are not
//     re-read), with dependency alternatives satisfied by an installed
//     package, a satisfying system package, or a satisfying explicit
//     pin already resolved into the plan.
//
// On any failure nothing is merged into the plan and the caller falls
// through to the previous index-resolution behavior, preserving its
// errors (version_not_found, downgrade/freeze guards, repair of
// unverified artifacts) for roots that are not seed-eligible.
func seedInstalledRootClosure(paths platform.AppPaths, plan *PackagePlan, profileDB domain.Database, rootName, rootVersion string, verified map[string]error) bool {
	if plan == nil || plan.Resolved == nil {
		return false
	}
	key := gversion.NormalizePackageName(rootName)
	if plan.ExplicitRoots[key] || plan.Replace[key] {
		return false
	}
	root, exists := profileDB.Packages[key]
	if !exists || !gversion.Equal(root.Version, rootVersion) {
		return false
	}
	if pin, pinned := plan.ExplicitPins[key]; pinned && !gversion.Equal(pin.Version, root.Version) {
		return false
	}

	collected := map[string]domain.InstalledPackage{}
	visiting := map[string]bool{}
	var include func(pkg domain.InstalledPackage) bool
	include = func(pkg domain.InstalledPackage) bool {
		pkgKey := gversion.NormalizePackageName(pkg.Name)
		if visiting[pkgKey] {
			return false
		}
		if existing, ok := collected[pkgKey]; ok {
			return gversion.Equal(existing.Version, pkg.Version) && existing.Dir == pkg.Dir
		}
		if resolved, ok := plan.Resolved[pkgKey]; ok {
			return gversion.Equal(resolved.Version, pkg.Version) && resolved.Dir == pkg.Dir
		}
		if artifact, ok := plan.Artifacts[pkgKey]; ok {
			return gversion.Equal(artifact.Manifest.Version, pkg.Version)
		}
		if plan.Replace[pkgKey] {
			return false
		}
		if pin, pinned := plan.ExplicitPins[pkgKey]; pinned && !gversion.Equal(pin.Version, pkg.Version) {
			return false
		}
		if store.VerifyStoredPackageWithCache(paths, pkg, verified) != nil {
			return false
		}
		visiting[pkgKey] = true
		defer delete(visiting, pkgKey)
		collected[pkgKey] = pkg
		for _, dependency := range pkg.Dependencies {
			alternatives, err := store.ParseDependencyGroup(dependency)
			if err != nil {
				return false
			}
			satisfied := false
			for _, alternative := range alternatives {
				depName, constraint := alternative[0], alternative[1]
				depKey := gversion.NormalizePackageName(depName)
				if pin, pinned := plan.ExplicitPins[depKey]; pinned {
					if matches, checkErr := gversion.Satisfies(pin.Version, constraint); checkErr == nil && matches {
						satisfied = true
						break
					}
					continue
				}
				if systemVersion, ok := SystemPackageVersion(depName); ok {
					if matches, checkErr := gversion.Satisfies(systemVersion, constraint); checkErr == nil && matches {
						satisfied = true
						break
					}
				}
				if candidate, ok := profileDB.Packages[depKey]; ok {
					if matches, checkErr := gversion.Satisfies(candidate.Version, constraint); checkErr == nil && matches && include(candidate) {
						satisfied = true
						break
					}
				}
				if resolved, ok := plan.Resolved[depKey]; ok {
					if matches, checkErr := gversion.Satisfies(resolved.Version, constraint); checkErr == nil && matches {
						satisfied = true
						break
					}
				}
			}
			if !satisfied {
				return false
			}
		}
		return true
	}

	if !include(root) {
		return false
	}
	for pkgKey, pkg := range collected {
		if _, ok := plan.Resolved[pkgKey]; !ok {
			plan.Resolved[pkgKey] = pkg
		}
	}
	return true
}

func sameRequestedVersion(a, b string) bool {
	if strings.EqualFold(a, "latest") || strings.EqualFold(b, "latest") {
		return strings.EqualFold(a, b)
	}
	return gversion.Equal(a, b)
}

func packagePlanChanges(paths platform.AppPaths, current map[string]domain.InstalledPackage, plan *PackagePlan) []domain.PackageTransactionItem {
	changes := make([]domain.PackageTransactionItem, 0)
	for key, pkg := range plan.Resolved {
		installed, exists := current[key]
		if exists && installed.Dir == pkg.Dir && !plan.Replace[key] {
			continue
		}
		item := domain.PackageTransactionItem{Package: pkg, DownloadSize: plan.DownloadSizes[key], Action: packageChangeAction(installed, pkg, exists)}
		if artifact, ok := plan.Artifacts[key]; ok {
			item.InstalledSize = artifact.InstalledSize
		} else if size, err := packageStorePayloadSize(paths, pkg); err == nil {
			item.InstalledSize = size
		}
		changes = append(changes, item)
	}
	return changes
}

func packageClosureChanges(current, resolved map[string]domain.InstalledPackage) []domain.PackageTransactionItem {
	changes := make([]domain.PackageTransactionItem, 0)
	for key, installed := range current {
		retained, exists := resolved[key]
		if !exists || retained.Dir != installed.Dir {
			changes = append(changes, domain.PackageTransactionItem{Package: installed, Action: "Remove"})
		}
	}
	return changes
}

func packageStorePayloadSize(paths platform.AppPaths, pkg domain.InstalledPackage) (int64, error) {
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
