package snowman

import (
	"fmt"
	"github.com/oversonv/snowman/internal/store"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/config"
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
	settings, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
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
	active, err := config.LoadSettingsWithOptions(paths, opts.DryRun)
	if err != nil {
		return err
	}
	newSettings := config.CloneSettings(settings)
	db, err := store.LoadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return err
	}
	if err := store.EnsureProfileClosureWithMissingArtifacts(paths, &db, settings, true); err != nil {
		return err
	}
	profileDB := store.DatabaseForProfile(db, settings)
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
		if err := config.SetEnabledPackage(&newSettings, request.Name, root.Version); err != nil {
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
