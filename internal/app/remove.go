package app

import (
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

func EnvRemove(paths platform.AppPaths, spec string) error {
	return EnvRemoveWithPlan(paths, spec, nil)
}

func EnvRemoveWithPlan(paths platform.AppPaths, spec string, onPlan func([]domain.PackageTransactionItem)) error {
	return EnvRemoveWithProgress(paths, spec, nil, onPlan)
}

func EnvRemoveWithProgress(paths platform.AppPaths, spec string, onStart func(), onPlan func([]domain.PackageTransactionItem)) error {
	return EnvRemoveForProfileWithProgress(paths, spec, "", onStart, onPlan)
}

func EnvRemoveForProfileWithProgress(paths platform.AppPaths, spec, profile string, onStart func(), onPlan func([]domain.PackageTransactionItem)) error {
	return EnvRemoveManyForProfileWithProgress(paths, []string{spec}, profile, onStart, onPlan)
}

func EnvRemoveManyForProfileWithProgress(paths platform.AppPaths, specs []string, profile string, onStart func(), onPlan func([]domain.PackageTransactionItem)) error {
	return EnvRemoveManyForProfileWithProgressWithOptions(paths, specs, profile, ExecutionOptions{}, onStart, onPlan)
}

func EnvRemoveManyForProfileWithProgressWithOptions(paths platform.AppPaths, specs []string, profile string, opts ExecutionOptions, onStart func(), onPlan func([]domain.PackageTransactionItem)) error {
	if len(specs) == 0 {
		return apperrors.New("invalid_env_remove_format", "at least one package spec is required")
	}
	settings, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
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
	// One invocation-wide verification cache: the strict closure pass
	// below hashes every artifact once; closureFromEnabled reuses those
	// results for retained packages instead of re-hashing them.
	verified := map[string]error{}
	if err := store.EnsureProfileClosureWithCache(paths, &db, settings, verified); err != nil {
		return err
	}
	available := store.PackagesForProfile(db, settings.ProfileName)
	targets := map[string]domain.InstalledPackage{}
	for _, spec := range specs {
		name, version, parseErr := gversion.ParseRemoveSpec(spec)
		if parseErr != nil {
			return parseErr
		}
		key := gversion.NormalizePackageName(name)
		installed, exists := available[key]
		if !exists || (!strings.EqualFold(version, "latest") && !gversion.Equal(installed.Version, version)) {
			return apperrors.New("package_not_installed", spec)
		}
		if previous, duplicate := targets[key]; duplicate {
			if !gversion.Equal(previous.Version, installed.Version) {
				return apperrors.New("dependency_conflict", name+" was requested for removal with conflicting versions")
			}
			continue
		}
		targets[key] = installed
	}
	if onStart != nil {
		onStart()
	}
	newSettings := config.CloneSettings(settings)
	for _, installed := range targets {
		if err := config.RemoveEnabledPackage(&newSettings, installed.Name, installed.Version); err != nil {
			return err
		}
	}
	closure, err := closureFromEnabledWithPlanned(paths, newSettings, available, nil, verified)
	if err != nil {
		return err
	}
	for key, installed := range targets {
		if _, stillRequired := closure[key]; stillRequired {
			return apperrors.New("package_required", gversion.FormatPackageVersion(installed.Name, installed.Version)+" is required by another installed package")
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

func closureFromEnabled(paths platform.AppPaths, settings domain.Settings, available map[string]domain.InstalledPackage) (map[string]domain.InstalledPackage, error) {
	return closureFromEnabledWithPlanned(paths, settings, available, nil, nil)
}

func closureFromEnabledWithPlanned(paths platform.AppPaths, settings domain.Settings, available, planned map[string]domain.InstalledPackage, verified map[string]error) (map[string]domain.InstalledPackage, error) {
	closure := map[string]domain.InstalledPackage{}
	visiting := map[string]bool{}
	var include func(string, string) error
	include = func(name, version string) error {
		key := gversion.NormalizePackageName(name)
		if existing, ok := closure[key]; ok {
			if gversion.Equal(existing.Version, version) {
				return nil
			}
			return apperrors.New("dependency_conflict", name+" has incompatible profile versions")
		}
		pkg, ok := available[key]
		plannedPackage := false
		if candidate, exists := planned[key]; exists && gversion.Equal(candidate.Version, version) {
			pkg = candidate
			ok = true
			plannedPackage = true
		}
		if !ok || !gversion.Equal(pkg.Version, version) || !plannedPackage && store.VerifyStoredPackageWithCache(paths, pkg, verified) != nil {
			return apperrors.New("package_not_installed", gversion.FormatPackageVersion(name, version)+"; run profiles update to repair the profile closure")
		}
		if visiting[key] {
			return apperrors.New("dependency_cycle", name)
		}
		visiting[key] = true
		closure[key] = pkg
		for _, dependency := range pkg.Dependencies {
			alternatives, err := store.ParseDependencyGroup(dependency)
			if err != nil {
				return err
			}
			satisfied := false
			for _, alternative := range alternatives {
				dependencyName, constraint := alternative[0], alternative[1]
				if systemVersion, ok := SystemPackageVersion(dependencyName); ok {
					if match, _ := gversion.Satisfies(systemVersion, constraint); match {
						satisfied = true
						break
					}
				}
				if candidate, ok := available[gversion.NormalizePackageName(dependencyName)]; ok {
					if match, _ := gversion.Satisfies(candidate.Version, constraint); match {
						if err := include(dependencyName, candidate.Version); err != nil {
							return err
						}
						satisfied = true
						break
					}
				}
			}
			if !satisfied {
				return apperrors.New("dependency_not_found", pkg.Name+" requires "+dependency)
			}
		}
		delete(visiting, key)
		return nil
	}
	for _, spec := range settings.Enabled {
		name, version, err := gversion.ParseStoredPackageVersion(spec)
		if err != nil {
			return nil, err
		}
		if err := include(name, version); err != nil {
			return nil, err
		}
	}
	return closure, nil
}

// seedPlanVerifiedDirs carries successful verifications from an
// invocation-wide store cache into a plan's Dir-keyed cache, so the
// resolver and commit do not re-hash artifacts the strict closure
// pass already verified in this same invocation. Only successes are
// seeded; failures still re-verify (and trigger repair) downstream.
func seedPlanVerifiedDirs(plan *PackagePlan, verified map[string]error) {
	if plan == nil || plan.VerifiedDirs == nil {
		return
	}
	for _, dir := range store.SuccessfulVerifiedDirs(verified) {
		plan.VerifiedDirs[dir] = nil
	}
}
