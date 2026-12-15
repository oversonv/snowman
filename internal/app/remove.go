package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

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
	return EnvRemoveManyLoaded(paths, specs, opts, onStart, onPlan, settings, active, db)
}

// EnvRemoveManyLoaded is EnvRemoveManyForProfileWithProgressWithOptions
// with caller-loaded state (PERF-11): settings is the target profile's
// settings, active the currently-loaded profile's, db the database
// snapshot. The CLI dispatcher passes its Bootstrap snapshot (loading
// target settings itself only for a named non-active profile); callers
// must load with the same dry-run mode as opts.DryRun.
func EnvRemoveManyLoaded(paths platform.AppPaths, specs []string, opts ExecutionOptions, onStart func(), onPlan func([]domain.PackageTransactionItem), settings, active domain.Settings, db domain.Database) error {
	if len(specs) == 0 {
		return apperrors.New("invalid_env_remove_format", "at least one package spec is required")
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
	if err := commitPackagePlan(paths, db, plan, settings, newSettings, active, newActive, false); err != nil {
		return err
	}
	if opts.DryRun {
		return nil
	}
	// Physical deletion: `env remove` answers about the store, not merely
	// the active profile (mirroring store-wide `env list`). Targets still
	// referenced by any profile closure are left untouched.
	removed := make([]domain.InstalledPackage, 0, len(targets))
	for _, installed := range targets {
		removed = append(removed, installed)
	}
	return deleteUnreferencedRemovedArtifacts(paths, removed)
}

// deleteUnreferencedRemovedArtifacts physically deletes the store
// artifacts of packages removed from a profile when no current profile
// closure (or legacy Packages record) still references them.
//
// The reference set is the union of the post-commit database's
// ProfileClosures values plus db.Packages[].Dir legacy references.
// Generations deliberately do NOT pin: a rollback to a generation that
// references a deleted artifact surfaces the normal missing-artifact
// closure error/repair path instead of silently retaining the artifact.
//
// commitPackagePlan may already have deleted some of these artifacts
// (when no retained generation referenced them either); this pass is
// idempotent for those and additionally removes generation-pinned ones.
func deleteUnreferencedRemovedArtifacts(paths platform.AppPaths, removed []domain.InstalledPackage) error {
	if len(removed) == 0 {
		return nil
	}
	db, err := store.LoadDatabaseWithOptions(paths.Database, false)
	if err != nil {
		return apperrors.Wrap("io_error", "reload database after env remove", err)
	}
	referenced := map[string]bool{}
	for _, closure := range db.ProfileClosures {
		for _, dir := range closure {
			referenced[dir] = true
		}
	}
	for _, pkg := range db.Packages {
		if pkg.Dir != "" {
			referenced[pkg.Dir] = true
		}
	}
	targets := append([]domain.InstalledPackage(nil), removed...)
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].Dir != targets[j].Dir {
			return targets[i].Dir < targets[j].Dir
		}
		return targets[i].Name < targets[j].Name
	})
	changed := false
	for _, installed := range targets {
		dir := installed.Dir
		if referenced[dir] {
			continue
		}
		if filepath.Base(dir) != dir {
			return apperrors.New("io_error", fmt.Sprintf("refusing to physically remove package %s with unsafe store dir %q", gversion.FormatPackageVersion(installed.Name, installed.Version), dir))
		}
		_, recordInArtifacts := db.Artifacts[dir]
		recordInPackages := false
		for _, pkg := range db.Packages {
			if pkg.Dir == dir {
				recordInPackages = true
				break
			}
		}
		_, statErr := os.Lstat(filepath.Join(paths.Store, dir))
		dirExisted := statErr == nil
		if statErr != nil && !os.IsNotExist(statErr) {
			return apperrors.Wrap("io_error", fmt.Sprintf("inspect store artifact for package %s", gversion.FormatPackageVersion(installed.Name, installed.Version)), statErr)
		}
		if err := os.RemoveAll(filepath.Join(paths.Store, dir)); err != nil {
			return apperrors.Wrap("io_error", fmt.Sprintf("physically remove package %s from store", gversion.FormatPackageVersion(installed.Name, installed.Version)), err)
		}
		if recordInArtifacts {
			delete(db.Artifacts, dir)
		}
		for key, pkg := range db.Packages {
			if pkg.Dir == dir {
				delete(db.Packages, key)
			}
		}
		if dirExisted || recordInArtifacts || recordInPackages {
			changed = true
		}
	}
	if changed {
		if err := store.SaveDatabase(paths.Database, db); err != nil {
			return apperrors.Wrap("io_error", "save database after physically removing packages from store", err)
		}
	}
	return nil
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
				// A package still on the current traversal stack is an
				// ancestor, not a finished (diamond) re-entry: reaching it
				// again through a selected dependency closes a cycle.
				// Check visiting before the memo hit, mirroring
				// store.ensureProfileClosure, or the back-edge is silently
				// accepted and committed here only to be rejected as
				// dependency_cycle on the next strict load.
				if visiting[key] {
					return apperrors.New("dependency_cycle", name)
				}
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
