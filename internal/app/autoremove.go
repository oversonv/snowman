package app

import (
	"sort"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

// EnvAutoremoveResult reports an autoremove run: the packages removed
// (or that would be removed under DryRun) and the unreachable frozen
// packages that were kept.
type EnvAutoremoveResult struct {
	Removed        []domain.InstalledPackage `json:"removed"`
	SkippedFrozen  []domain.InstalledPackage `json:"skipped_frozen"`
	InstalledCount int                       `json:"installed_count"`
}

// EnvAutoremoveForProfileWithProgressWithOptions is the
// loading entry point mirroring EnvRemoveManyForProfileWithProgressWithOptions.
func EnvAutoremoveForProfileWithProgressWithOptions(paths platform.AppPaths, profile string, opts ExecutionOptions, onStart func(), onPlan func([]domain.PackageTransactionItem)) (EnvAutoremoveResult, error) {
	settings, err := config.LoadEnvironmentSettingsWithOptions(paths, profile, opts.DryRun)
	if err != nil {
		return EnvAutoremoveResult{}, err
	}
	active, err := config.LoadSettingsWithOptions(paths, opts.DryRun)
	if err != nil {
		return EnvAutoremoveResult{}, err
	}
	db, err := store.LoadDatabaseWithOptions(paths.Database, opts.DryRun)
	if err != nil {
		return EnvAutoremoveResult{}, err
	}
	return EnvAutoremoveLoaded(paths, opts, onStart, onPlan, settings, active, db)
}

// EnvAutoremoveLoaded removes installed packages of the target
// profile that are unreachable from its enabled roots.
//
// Reachability mirrors the closure walk in closureFromEnabledWithPlanned:
// walk from enabled root NAMES (raw entries, qualified or legacy, by
// normalized name, version ignored) through installed packages'
// dependency groups; for each group the first satisfying alternative
// wins — a system package satisfying the group pulls nothing from
// the store, otherwise the satisfying installed candidate is pulled.
// Unreachable frozen packages are kept (and kept as reachability
// roots so their exclusive dependencies survive with them). Staged
// additions (enabled but not installed) are ignored: autoremove
// never installs anything — `profiles update` applies staged edits.
// Staged removals (installed but not enabled) are unreachable and
// are removed. Removal itself goes through EnvRemoveManyLoaded, so
// generation sealing, physical store semantics and other profiles'
// references behave exactly like `env remove`.
func EnvAutoremoveLoaded(paths platform.AppPaths, opts ExecutionOptions, onStart func(), onPlan func([]domain.PackageTransactionItem), settings, active domain.Settings, db domain.Database) (EnvAutoremoveResult, error) {
	installed := store.PackagesForProfile(db, settings.ProfileName)
	// PROFILE-P1 gate first: a broken profile (duplicates, stored
	// "latest", malformed entries) refuses before anything is computed.
	gate, err := gateTargetProfile(settings, installed)
	if err != nil {
		return EnvAutoremoveResult{}, err
	}
	if gate.staged {
		gate.notice(settings)
	}
	rootNames := make([]string, 0, len(gate.rawCanonical))
	for _, canonical := range gate.rawCanonical {
		name, _, parseErr := gversion.ParseStoredPackageVersion(canonical)
		if parseErr != nil {
			return EnvAutoremoveResult{}, parseErr
		}
		rootNames = append(rootNames, name)
	}
	reachable := reachableByEnabledNames(rootNames, installed)
	var skippedFrozen []domain.InstalledPackage
	frozenRoots := []string{}
	for key, pkg := range installed {
		if !reachable[key] && store.IsPackageFrozen(db, settings.ProfileName, pkg.Name, pkg.Version) {
			skippedFrozen = append(skippedFrozen, pkg)
			frozenRoots = append(frozenRoots, pkg.Name)
		}
	}
	if len(frozenRoots) > 0 {
		reachable = reachableByEnabledNames(append(append([]string(nil), rootNames...), frozenRoots...), installed)
	}
	var targets []domain.InstalledPackage
	for key, pkg := range installed {
		if reachable[key] {
			continue
		}
		if store.IsPackageFrozen(db, settings.ProfileName, pkg.Name, pkg.Version) {
			continue
		}
		targets = append(targets, pkg)
	}
	sortInstalledPackages(targets)
	sortInstalledPackages(skippedFrozen)
	result := EnvAutoremoveResult{
		Removed:        targets,
		SkippedFrozen:  skippedFrozen,
		InstalledCount: len(installed),
	}
	if len(targets) == 0 {
		if onPlan != nil {
			onPlan([]domain.PackageTransactionItem{})
		}
		return result, nil
	}
	specs := make([]string, 0, len(targets))
	for _, pkg := range targets {
		specs = append(specs, gversion.FormatPackageVersion(pkg.Name, pkg.Version))
	}
	removeOpts := opts
	removeOpts.NoDeps = false
	if err := EnvRemoveManyLoaded(paths, specs, removeOpts, onStart, onPlan, settings, active, db); err != nil {
		return EnvAutoremoveResult{}, err
	}
	return result, nil
}

func sortInstalledPackages(pkgs []domain.InstalledPackage) {
	sort.Slice(pkgs, func(i, j int) bool {
		if pkgs[i].Name != pkgs[j].Name {
			return pkgs[i].Name < pkgs[j].Name
		}
		return pkgs[i].Version < pkgs[j].Version
	})
}

// reachableByEnabledNames walks installed dependency groups from
// the given root names, mirroring closureFromEnabledWithPlanned's
// alternative selection: system-satisfied groups pull nothing,
// otherwise the first satisfying installed alternative is pulled.
func reachableByEnabledNames(rootNames []string, installed map[string]domain.InstalledPackage) map[string]bool {
	reachable := map[string]bool{}
	var visit func(key string)
	visit = func(key string) {
		if reachable[key] {
			return
		}
		pkg, ok := installed[key]
		if !ok {
			return
		}
		reachable[key] = true
		for _, dependency := range pkg.Dependencies {
			alternatives, err := store.ParseDependencyGroup(dependency)
			if err != nil {
				continue
			}
			for _, alternative := range alternatives {
				name, constraint := alternative[0], alternative[1]
				if systemVersion, ok := SystemPackageVersion(name); ok {
					if matches, checkErr := gversion.Satisfies(systemVersion, constraint); checkErr == nil && matches {
						break
					}
				}
				candidate, ok := installed[gversion.NormalizePackageName(name)]
				if !ok {
					continue
				}
				if matches, checkErr := gversion.Satisfies(candidate.Version, constraint); checkErr == nil && matches {
					visit(gversion.NormalizePackageName(name))
					break
				}
			}
		}
	}
	for _, name := range rootNames {
		visit(gversion.NormalizePackageName(name))
	}
	return reachable
}
