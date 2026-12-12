package snowman

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
)

// DownloadProgressItem describes a package scheduled for download.
type DownloadProgressItem struct {
	Name  string
	Total int64
}

// ExecutionOptions carries explicit per-invocation context, caching, dry-run,
// confirmation, and progress controls into application operations.
type ExecutionOptions struct {
	Ctx                context.Context
	DryRun             bool
	Yes                bool
	CacheDir           string
	ForceRefresh       bool
	StopProgress       func()
	OnResolveStart     func()
	OnResolveStep      func(name, version string)
	OnDownloadStart    func(items []DownloadProgressItem)
	OnDownloadProgress func(name string, done, total int64)
	OnInstallStart     func(total int)
	OnInstallProgress  func(done, total int)
}

func (o ExecutionOptions) context() context.Context {
	if o.Ctx != nil {
		return o.Ctx
	}
	return context.Background()
}

func (o ExecutionOptions) cacheOptions() apt.CacheOptions {
	return apt.CacheOptions{
		CacheDir:     o.CacheDir,
		ForceRefresh: o.ForceRefresh,
		DryRun:       o.DryRun,
	}
}

type pendingPackageDownload struct {
	ChannelURL string
	Name       string
	Version    string
	Entry      RepositoryVersion
	Repo       string
}

type packagePlan struct {
	Artifacts          map[string]PackageArtifact
	Resolved           map[string]InstalledPackage
	Frozen             map[string]string
	ActivateGeneration string
	Resolving          map[string]bool
	Replace            map[string]bool
	Indexes            map[string]RepositoryIndex
	DownloadSizes      map[string]int64
	PendingDownloads   map[string]pendingPackageDownload
	RemoveArtifacts    []InstalledPackage
	VerifiedDirs       map[string]error
	ParallelDownload   bool
	Opts               ExecutionOptions
	resolveStartOnce   *sync.Once
}

func newPackagePlan() *packagePlan {
	return newPackagePlanWithOptions(ExecutionOptions{})
}

func newPackagePlanWithOptions(opts ExecutionOptions) *packagePlan {
	return &packagePlan{
		Artifacts:        map[string]PackageArtifact{},
		Resolved:         map[string]InstalledPackage{},
		Resolving:        map[string]bool{},
		Replace:          map[string]bool{},
		Indexes:          map[string]RepositoryIndex{},
		DownloadSizes:    map[string]int64{},
		PendingDownloads: map[string]pendingPackageDownload{},
		VerifiedDirs:     map[string]error{},
		Opts:             opts,
		resolveStartOnce: &sync.Once{},
	}
}

func clonePackagePlan(source *packagePlan) *packagePlan {
	clone := newPackagePlanWithOptions(source.Opts)
	clone.Indexes = source.Indexes
	clone.RemoveArtifacts = append([]InstalledPackage(nil), source.RemoveArtifacts...)
	for key, value := range source.Artifacts {
		clone.Artifacts[key] = value
	}
	for key, value := range source.DownloadSizes {
		clone.DownloadSizes[key] = value
	}
	for key, value := range source.PendingDownloads {
		clone.PendingDownloads[key] = value
	}
	clone.ParallelDownload = source.ParallelDownload
	clone.resolveStartOnce = source.resolveStartOnce
	for key, value := range source.Resolved {
		clone.Resolved[key] = value
	}
	if source.Frozen != nil {
		clone.Frozen = map[string]string{}
		for key, value := range source.Frozen {
			clone.Frozen[key] = value
		}
	}
	clone.ActivateGeneration = source.ActivateGeneration
	for key, value := range source.Resolving {
		clone.Resolving[key] = value
	}
	for key, value := range source.Replace {
		clone.Replace[key] = value
	}
	return clone
}

func commitResolvedPlan(destination, source *packagePlan) {
	destination.Artifacts = source.Artifacts
	destination.DownloadSizes = source.DownloadSizes
	destination.PendingDownloads = source.PendingDownloads
	destination.Resolved = source.Resolved
	destination.Frozen = source.Frozen
	destination.ActivateGeneration = source.ActivateGeneration
	destination.Resolving = source.Resolving
	destination.Replace = source.Replace
	destination.Indexes = source.Indexes
	destination.RemoveArtifacts = source.RemoveArtifacts
	destination.VerifiedDirs = source.VerifiedDirs
}

func verifyStoredPackageCached(paths AppPaths, plan *packagePlan, p InstalledPackage) error {
	if plan != nil && plan.VerifiedDirs != nil && p.Dir != "" {
		if cachedErr, ok := plan.VerifiedDirs[p.Dir]; ok {
			return cachedErr
		}
		err := verifyStoredPackage(paths, p)
		plan.VerifiedDirs[p.Dir] = err
		return err
	}
	return verifyStoredPackage(paths, p)
}

func resolvePackage(paths AppPaths, settings Settings, db Database, plan *packagePlan, repo, name, version string, allowDowngrade bool) error {
	key := normalizePackageName(name)
	if existing, ok := plan.Artifacts[key]; ok {
		cmp, compareErr := compareVersions(existing.Manifest.Version, version)
		if compareErr != nil || cmp != 0 {
			return appError("dependency_conflict", name+" requires incompatible versions")
		}
		return nil
	}
	if plan.Resolving[key] {
		return appError("dependency_cycle", name)
	}
	channel, ok := repositoryChannel(settings, repo)
	if !ok {
		return appError("channel_not_found", repo)
	}
	if plan.resolveStartOnce == nil {
		plan.resolveStartOnce = &sync.Once{}
	}
	plan.resolveStartOnce.Do(func() {
		if plan.Opts.OnResolveStart != nil {
			plan.Opts.OnResolveStart()
		}
	})
	index, err := apt.LoadRepositoryIndexCached(plan.Opts.context(), channel, plan.Opts.cacheOptions(), plan.Indexes)
	if err != nil {
		return err
	}
	var entry RepositoryVersion
	var resolvedVersion string
	var found bool
	if strings.EqualFold(version, "latest") {
		entry, resolvedVersion, found = latestRepositoryVersion(index.Packages[key])
	} else {
		entry, resolvedVersion, found = lookupRepositoryVersion(index.Packages[key], version)
	}
	if !found {
		return appError("version_not_found", name+" "+version)
	}
	version = resolvedVersion
	if conflictErr := checkPackageConflicts(name, entry.Conflicts, plan, db); conflictErr != nil {
		return conflictErr
	}

	installed, installedExists := db.Packages[key]
	useInstalled := false
	if installedExists {
		if versionsEqual(installed.Version, version) {
			if verifyStoredPackageCached(paths, plan, installed) == nil {
				useInstalled = true
			} else {
				plan.Replace[key] = true
			}
		}
		if installed.Frozen && !versionsEqual(installed.Version, version) {
			return appError("package_frozen", formatPackageVersion(installed.Name, installed.Version))
		}
		cmp, compareErr := compareVersions(version, installed.Version)
		if compareErr != nil {
			return appError("invalid_version", compareErr.Error())
		}
		if cmp < 0 && !allowDowngrade {
			return appError("downgrade_requires_set_update", installed.Name+" "+installed.Version+" -> "+version)
		}
	}

	plan.Resolving[key] = true
	var artifact *PackageArtifact
	var cachedArtifact *InstalledPackage
	var plannedPkg *InstalledPackage
	dependencies := []string{}
	if useInstalled {
		dependencies = append(dependencies, installed.Dependencies...)
	} else {
		for _, candidate := range db.Artifacts {
			if normalizePackageName(candidate.Name) != key || !versionsEqual(candidate.Version, version) || !strings.EqualFold(candidate.Hash, entry.SHA256) {
				continue
			}
			if verifyStoredPackageCached(paths, plan, candidate) == nil {
				manifestRaw, readErr := os.ReadFile(filepath.Join(paths.Store, candidate.Dir, "package.toml"))
				manifest, parseErr := parsePackageTOML(manifestRaw)
				if readErr != nil || parseErr != nil || entry.Architecture != "" && !strings.EqualFold(goArchitectureForDebian(entry.Architecture), manifest.Architecture) {
					continue
				}
				copy := candidate
				cachedArtifact = &copy
				break
			}
		}
		if cachedArtifact != nil {
			dependencies = append(dependencies, cachedArtifact.Dependencies...)
		} else if plan.Opts.DryRun || (plan.ParallelDownload && entry.Debian) {
			parsedDeps, depErr := parseDebDependencies(entry.Dependencies)
			if depErr != nil {
				delete(plan.Resolving, key)
				return appError("invalid_repository", depErr.Error())
			}
			dependencies = append(dependencies, parsedDeps...)
			plan.DownloadSizes[key] = entry.Size
			if !plan.Opts.DryRun {
				plan.PendingDownloads[key] = pendingPackageDownload{
					ChannelURL: channel.URL,
					Name:       name,
					Version:    version,
					Entry:      entry,
					Repo:       repo,
				}
			}
			plannedPkg = &InstalledPackage{
				Name:         name,
				Version:      version,
				Hash:         entry.SHA256,
				Dir:          packageDirectory(entry.SHA256, name, version),
				Source:       repo,
				Dependencies: append([]string{}, dependencies...),
			}
		} else {
			resolved, downloadErr := downloadRepositoryPackageWithContext(plan.Opts.context(), channel.URL, name, version, entry, repo)
			if downloadErr != nil {
				delete(plan.Resolving, key)
				return downloadErr
			}
			if entry.Architecture != "" && !strings.EqualFold(goArchitectureForDebian(entry.Architecture), resolved.Manifest.Architecture) {
				delete(plan.Resolving, key)
				return appError("invalid_package", "DEB Architecture does not match the APT Packages index")
			}
			artifact = &resolved
			plan.DownloadSizes[key] = entry.Size
			dependencies = append(dependencies, resolved.Manifest.Dependencies...)
		}
	}

	for _, dependency := range dependencies {
		if dependencyErr := resolveDependencyGroup(paths, settings, db, plan, dependency, repo, allowDowngrade); dependencyErr != nil {
			delete(plan.Resolving, key)
			return wrapAppError("dependency_not_found", name+" requires "+dependency, dependencyErr)
		}
	}
	delete(plan.Resolving, key)
	if artifact != nil {
		plan.Artifacts[key] = *artifact
		plan.Resolved[key] = installedPackageFromArtifact(*artifact)
	} else if cachedArtifact != nil {
		plan.Resolved[key] = *cachedArtifact
	} else if plannedPkg != nil {
		plan.Resolved[key] = *plannedPkg
	} else if useInstalled {
		plan.Resolved[key] = installed
	}
	if resolved, ok := plan.Resolved[key]; ok && entry.Description != "" {
		resolved.Description = entry.Description
		resolved.Architecture = entry.Architecture
		resolved.Size = entry.Size
		resolved.Provides = entry.Provides
		plan.Resolved[key] = resolved
	}
	if plan.Opts.OnResolveStep != nil {
		plan.Opts.OnResolveStep(name, version)
	}
	return nil
}

func checkPackageConflicts(name, conflictsField string, plan *packagePlan, db Database) error {
	if strings.TrimSpace(conflictsField) == "" {
		return nil
	}
	groups, err := parseDebDependencies(conflictsField)
	if err != nil {
		return nil
	}
	selfKey := normalizePackageName(name)
	for _, group := range groups {
		alts, altErr := parseDependencyGroup(group)
		if altErr != nil {
			continue
		}
		for _, alt := range alts {
			cKey := normalizePackageName(alt[0])
			if cKey == selfKey {
				continue
			}
			constraint := alt[1]
			if resolved, ok := plan.Resolved[cKey]; ok {
				if satisfied, err := versionSatisfies(resolved.Version, constraint); err == nil && satisfied {
					return appError("dependency_conflict", name+" conflicts with "+formatPackageVersion(resolved.Name, resolved.Version))
				}
			}
			if installed, ok := db.Packages[cKey]; ok {
				if satisfied, err := versionSatisfies(installed.Version, constraint); err == nil && satisfied {
					return appError("dependency_conflict", name+" conflicts with installed "+formatPackageVersion(installed.Name, installed.Version))
				}
			}
		}
	}
	return nil
}

func downloadPendingPackages(plan *packagePlan) error {
	if len(plan.PendingDownloads) == 0 {
		return nil
	}
	keys := make([]string, 0, len(plan.PendingDownloads))
	for k := range plan.PendingDownloads {
		keys = append(keys, k)
	}
	sortStrings(keys)
	if plan.Opts.OnDownloadStart != nil {
		items := make([]DownloadProgressItem, 0, len(keys))
		for _, k := range keys {
			item := plan.PendingDownloads[k]
			items = append(items, DownloadProgressItem{Name: item.Name, Total: item.Entry.Size})
		}
		plan.Opts.OnDownloadStart(items)
	}

	workers := 4
	if len(keys) < workers {
		workers = len(keys)
	}
	jobs := make(chan string, len(keys))
	for _, k := range keys {
		jobs <- k
	}
	close(jobs)

	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				mu.Lock()
				failed := firstErr != nil
				mu.Unlock()
				if failed {
					return
				}
				item := plan.PendingDownloads[k]
				var lastTotal int64 = item.Entry.Size
				resolved, downloadErr := downloadRepositoryPackageWithProgress(plan.Opts.context(), item.ChannelURL, item.Name, item.Version, item.Entry, item.Repo, func(done, total int64) {
					if total > 0 {
						lastTotal = total
					}
					if plan.Opts.OnDownloadProgress != nil {
						plan.Opts.OnDownloadProgress(item.Name, done, lastTotal)
					}
				})
				if downloadErr == nil && plan.Opts.OnDownloadProgress != nil {
					if lastTotal <= 0 {
						lastTotal = int64(len(resolved.Raw))
					}
					plan.Opts.OnDownloadProgress(item.Name, lastTotal, lastTotal)
				}
				if downloadErr == nil && item.Entry.Architecture != "" && !strings.EqualFold(goArchitectureForDebian(item.Entry.Architecture), resolved.Manifest.Architecture) {
					downloadErr = appError("invalid_package", "DEB Architecture does not match the APT Packages index")
				}
				mu.Lock()
				if downloadErr != nil {
					if firstErr == nil {
						firstErr = downloadErr
					}
				} else {
					plan.Artifacts[k] = resolved
					plan.Resolved[k] = installedPackageFromArtifact(resolved)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	plan.PendingDownloads = map[string]pendingPackageDownload{}
	return nil
}

func installedPackageFromArtifact(artifact PackageArtifact) InstalledPackage {
	return InstalledPackage{
		Name: artifact.Manifest.Name, Version: artifact.Manifest.Version,
		Hash: artifact.Hash, ManifestHash: artifact.ManifestHash,
		ChecksumsHash: artifact.ChecksumsHash,
		Dir:           packageDirectory(artifact.Hash, artifact.Manifest.Name, artifact.Manifest.Version),
		Source:        artifact.Source, Dependencies: append([]string{}, artifact.Manifest.Dependencies...),
		Files: append([]string{}, artifact.Files...), Entrypoints: append([]string{}, artifact.Manifest.Entrypoints...),
		MaintainerScripts: append([]string{}, artifact.Manifest.MaintainerScripts...),
		Modes:             cloneFileModes(artifact.Modes),
	}
}

func resolveDependencyGroup(paths AppPaths, settings Settings, db Database, plan *packagePlan, dependency, preferredRepo string, allowDowngrade bool) error {
	alternatives, err := parseDependencyGroup(dependency)
	if err != nil {
		return err
	}
	var lastErr error
	for _, alternative := range alternatives {
		name, constraint := alternative[0], alternative[1]
		key := normalizePackageName(name)
		if planned, exists := plan.Artifacts[key]; exists {
			if satisfied, checkErr := versionSatisfies(planned.Manifest.Version, constraint); checkErr == nil && satisfied {
				return nil
			}
		} else if resolved, exists := plan.Resolved[key]; exists {
			if satisfied, checkErr := versionSatisfies(resolved.Version, constraint); checkErr == nil && satisfied {
				return nil
			}
		}
		if installed, exists := db.Packages[key]; exists {
			if satisfied, checkErr := versionSatisfies(installed.Version, constraint); checkErr == nil && satisfied && verifyStoredPackageCached(paths, plan, installed) == nil {
				candidatePlan := clonePackagePlan(plan)
				if closureErr := ensureInstalledDependencies(paths, settings, db, candidatePlan, installed, installed.Source, allowDowngrade); closureErr == nil {
					// Keep reused dependencies in the resulting profile closure. Merely
					// checking an installed package here made re-installing an existing
					// root silently drop its transitive dependencies from the closure.
					candidatePlan.Resolved[key] = installed
					commitResolvedPlan(plan, candidatePlan)
					return nil
				} else {
					lastErr = closureErr
				}
			}
		}
		if systemVersion, exists := systemPackageVersion(name); exists {
			if satisfied, checkErr := versionSatisfies(systemVersion, constraint); checkErr == nil && satisfied {
				return nil
			}
		}
	}

	for _, alternative := range alternatives {
		name, constraint := alternative[0], alternative[1]
		repo, _, resolvedVersion, _, selectErr := apt.SelectRepositoryVersionCached(plan.Opts.context(), settings, name, constraint, preferredRepo, plan.Opts.cacheOptions(), plan.Indexes)
		if selectErr != nil {
			lastErr = selectErr
			continue
		}
		candidatePlan := clonePackagePlan(plan)
		if resolveErr := resolvePackage(paths, settings, db, candidatePlan, repo, name, resolvedVersion, allowDowngrade); resolveErr != nil {
			lastErr = resolveErr
			continue
		}
		commitResolvedPlan(plan, candidatePlan)
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return appError("dependency_not_found", dependency)
}

func ensureInstalledDependencies(paths AppPaths, settings Settings, db Database, plan *packagePlan, installed InstalledPackage, preferredRepo string, allowDowngrade bool) error {
	key := normalizePackageName(installed.Name)
	if plan.Resolving[key] {
		return appError("dependency_cycle", installed.Name)
	}
	plan.Resolving[key] = true
	defer func() {
		delete(plan.Resolving, key)
	}()
	for _, dependency := range installed.Dependencies {
		if err := resolveDependencyGroup(paths, settings, db, plan, dependency, preferredRepo, allowDowngrade); err != nil {
			return fmt.Errorf("%s requires %s: %w", installed.Name, dependency, err)
		}
	}
	return nil
}

func commitPackagePlan(paths AppPaths, db Database, plan *packagePlan, oldSettings, newSettings, oldActive, newActive Settings, switchLoaded bool) error {
	if err := plan.Opts.context().Err(); err != nil {
		return err
	}
	if plan.Opts.DryRun {
		return nil
	}
	if err := normalizeSettings(&newSettings); err != nil {
		return err
	}
	profileChanged := oldSettings.EnabledNeedsNormalization || encodeProfileTOML(oldSettings.Enabled) != encodeProfileTOML(newSettings.Enabled)
	loadedChanged := switchLoaded && oldActive.ProfileName != newActive.ProfileName
	activeChanged := encodeProfileTOML(oldActive.Enabled) != encodeProfileTOML(newActive.Enabled) || oldActive.ProfileName != newActive.ProfileName
	closureChanged := db.SchemaVersion < databaseSchemaVersion
	metadataChanged := false
	if plan.Resolved != nil {
		for _, pkg := range plan.Resolved {
			old, exists := db.Artifacts[pkg.Dir]
			if !exists || old.Description != pkg.Description || old.Architecture != pkg.Architecture || old.Size != pkg.Size || old.Provides != pkg.Provides {
				metadataChanged = true
				break
			}
		}
	}
	if plan.Resolved != nil && newSettings.ProfileName != "" {
		oldClosure := db.ProfileClosures[newSettings.ProfileName]
		if len(oldClosure) != len(plan.Resolved) {
			closureChanged = true
		} else {
			for name, pkg := range plan.Resolved {
				if oldClosure[name] != pkg.Dir {
					closureChanged = true
					break
				}
			}
		}
	}
	frozenChanged := false
	if plan.Frozen != nil && newSettings.ProfileName != "" {
		currentFrozen := db.ProfileFrozen[newSettings.ProfileName]
		if len(currentFrozen) != len(plan.Frozen) {
			frozenChanged = true
		} else {
			for name, version := range plan.Frozen {
				if !versionsEqual(currentFrozen[normalizePackageName(name)], version) {
					frozenChanged = true
					break
				}
			}
		}
	}
	activeGeneration := ""
	if newSettings.ProfileName != "" {
		var generationErr error
		activeGeneration, generationErr = readCurrentGeneration(paths, newSettings.ProfileName)
		if generationErr != nil {
			return generationErr
		}
	}
	if plan.ActivateGeneration != "" && plan.ActivateGeneration != activeGeneration {
		closureChanged = true
	}
	if len(plan.Artifacts) == 0 && !profileChanged && !closureChanged && !metadataChanged && !frozenChanged && !loadedChanged && !activeChanged {
		return nil
	}
	if err := ensureDirectory(paths.Store, 0o755); err != nil {
		return appError("io_error", err.Error())
	}
	if err := ensureDirectory(paths.Bin, 0o755); err != nil {
		return appError("io_error", err.Error())
	}
	if err := ensureDirectory(paths.Staging, 0o755); err != nil {
		return appError("io_error", err.Error())
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-")
	if err != nil {
		return appError("io_error", err.Error())
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageRoot)
		}
	}()
	oldDB := db
	newDB := cloneDatabase(db)
	keys := make([]string, 0, len(plan.Artifacts))
	for k := range plan.Artifacts {
		keys = append(keys, k)
	}
	sortStrings(keys)
	if len(keys) > 0 && plan.Opts.OnInstallStart != nil {
		plan.Opts.OnInstallStart(len(keys))
		plan.Opts.OnInstallProgress(0, len(keys))
	}
	moves := []transactionMove{}
	for idx, key := range keys {
		a := plan.Artifacts[key]
		dir := packageDirectory(a.Hash, a.Manifest.Name, a.Manifest.Version)
		final := filepath.Join(paths.Store, dir)
		needsExtract := plan.Replace[key]
		if _, statErr := os.Lstat(final); statErr == nil {
			checkRecord := InstalledPackage{Name: a.Manifest.Name, Version: a.Manifest.Version, Dir: dir, Files: a.Files, Dependencies: a.Manifest.Dependencies, Entrypoints: a.Manifest.Entrypoints, MaintainerScripts: a.Manifest.MaintainerScripts, Modes: a.Modes}
			if verifyStoredPackageCached(paths, plan, checkRecord) != nil {
				needsExtract = true
			}
		} else if os.IsNotExist(statErr) {
			needsExtract = true
		} else {
			return appError("io_error", statErr.Error())
		}
		if needsExtract {
			if _, statErr := os.Lstat(final); statErr == nil {
				backup := filepath.Join(stageRoot, "old", dir)
				moves = append(moves, transactionMove{Kind: "remove", Source: final, Destination: backup})
			}
			stage := filepath.Join(stageRoot, "new", dir)
			if _, err := extractPackageArchive(a.Raw, stage, a.Manifest); err != nil {
				return appError("invalid_package", err.Error())
			}
			moves = append(moves, transactionMove{Kind: "install", Source: stage, Destination: final})
		}
		pkg := installedPackageFromArtifact(a)
		newDB.Artifacts[dir] = pkg
		if plan.Opts.OnInstallProgress != nil {
			plan.Opts.OnInstallProgress(idx+1, len(keys))
		}
	}
	if plan.Resolved != nil && newSettings.ProfileName != "" {
		setProfileClosure(&newDB, newSettings.ProfileName, plan.Resolved)
		if plan.Frozen != nil {
			newDB.ProfileFrozen[newSettings.ProfileName] = map[string]string{}
			for name, version := range plan.Frozen {
				newDB.ProfileFrozen[newSettings.ProfileName][normalizePackageName(name)] = version
			}
		}
	}
	removedDirs := make(map[string]InstalledPackage)
	for _, requested := range plan.RemoveArtifacts {
		for dir, artifact := range newDB.Artifacts {
			if dir != requested.Dir || normalizePackageName(artifact.Name) != normalizePackageName(requested.Name) || artifactReferencedByClosure(newDB.ProfileClosures, dir) {
				continue
			}
			retainedByHistory, historyErr := artifactReferencedByGenerations(paths, dir)
			if historyErr != nil {
				return historyErr
			}
			if retainedByHistory {
				continue
			}
			if _, err := os.Lstat(filepath.Join(paths.Store, dir)); err == nil {
				removedDirs[dir] = artifact
			} else if !os.IsNotExist(err) {
				return wrapAppError("io_error", "inspect package Store artifact", err)
			}
		}
	}
	for dir := range removedDirs {
		delete(newDB.Artifacts, dir)
		for key, pkg := range newDB.Packages {
			if pkg.Dir == dir {
				delete(newDB.Packages, key)
			}
		}
		for key, pkg := range newDB.LegacyPackages {
			if pkg.Dir == dir {
				delete(newDB.LegacyPackages, key)
			}
		}
		moves = append(moves, transactionMove{Kind: "remove", Source: filepath.Join(paths.Store, dir), Destination: filepath.Join(stageRoot, "old", dir)})
	}
	profileDB := Database{Packages: packagesForProfile(newDB, newSettings.ProfileName)}
	if err := validateInstalledDependencies(profileDB); err != nil {
		return err
	}
	fileChanges := []transactionFileChange{}
	if plan.ActivateGeneration != "" {
		newSettings.GenerationID = plan.ActivateGeneration
		if newActive.ProfilePath == newSettings.ProfilePath {
			newActive.GenerationID = plan.ActivateGeneration
		}
		pointerChange, changeErr := generationPointerChange(paths, newSettings.ProfileName, plan.ActivateGeneration)
		if changeErr != nil {
			return changeErr
		}
		fileChanges = append(fileChanges, pointerChange)
	} else if newSettings.ProfileName != "" && (profileChanged || closureChanged || frozenChanged) {
		generation, generationErr := newProfileGeneration(newSettings.ProfileName, newSettings, newDB)
		if generationErr != nil {
			return generationErr
		}
		newSettings.GenerationID = generation.ID
		if newActive.ProfilePath == newSettings.ProfilePath {
			newActive.GenerationID = generation.ID
		}
		manifestChange, changeErr := generationManifestChange(paths, generation)
		if changeErr != nil {
			return changeErr
		}
		pointerChange, changeErr := generationPointerChange(paths, newSettings.ProfileName, generation.ID)
		if changeErr != nil {
			return changeErr
		}
		fileChanges = append(fileChanges, manifestChange, pointerChange)
	}
	launcherChanges, launcherErr := profileLauncherChanges(paths, newDB, newSettings)
	if launcherErr != nil {
		return launcherErr
	}
	fileChanges = append(fileChanges, launcherChanges...)
	links, err := buildLinkChanges(paths, oldDB, newDB, oldActive, newActive)
	if err != nil {
		return err
	}
	exists, backup, err := databaseBackup(paths.Database)
	if err != nil {
		return appError("io_error", err.Error())
	}
	journal := transactionJournal{StageRoot: stageRoot, DatabaseExisted: exists, DatabaseBackup: backup, Moves: moves, Links: links, Files: fileChanges}
	if profileChanged {
		profileExisted, profileBackup, profileErr := databaseBackup(newSettings.ProfilePath)
		if profileErr != nil {
			return appError("io_error", profileErr.Error())
		}
		journal.ProfileChanged = true
		journal.ProfileName = newSettings.ProfileName
		journal.ProfileExisted = profileExisted
		journal.ProfileBackup = profileBackup
		journal.ProfileContent = []byte(encodeProfileTOML(newSettings.Enabled))
	}
	if loadedChanged {
		currentExisted, currentBackup, currentErr := databaseBackup(paths.CurrentProfile)
		if currentErr != nil {
			return appError("io_error", currentErr.Error())
		}
		journal.CurrentProfileChanged = true
		journal.CurrentProfileExisted = currentExisted
		journal.CurrentProfileBackup = currentBackup
		journal.CurrentProfileContent = []byte(newActive.ProfileName + "\n")
	}
	if err := plan.Opts.context().Err(); err != nil {
		return err
	}
	cleanupStage = false
	if err := applyTransaction(paths, journal, newDB); err != nil {
		return appError("transaction_failed", err.Error())
	}
	return nil
}

func validateInstalledDependencies(db Database) error {
	for _, pkg := range db.Packages {
		for _, dep := range pkg.Dependencies {
			alternatives, err := parseDependencyGroup(dep)
			if err != nil {
				return err
			}
			if !dependencyGroupSatisfiedInDatabase(db, alternatives) {
				return appError("dependency_conflict", pkg.Name+" requires "+dep)
			}
		}
	}
	return nil
}

func dependencyGroupSatisfiedInDatabase(db Database, alternatives [][2]string) bool {
	for _, alternative := range alternatives {
		name, constraint := alternative[0], alternative[1]
		if installed, ok := db.Packages[normalizePackageName(name)]; ok {
			if satisfies, err := versionSatisfies(installed.Version, constraint); err == nil && satisfies {
				return true
			}
		}
		if version, ok := systemPackageVersion(name); ok {
			if satisfies, err := versionSatisfies(version, constraint); err == nil && satisfies {
				return true
			}
		}
	}
	return false
}

func systemPackageVersion(name string) (string, bool) {
	return platform.SystemPackageVersion(name)
}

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

func hostDependenciesForPlan(plan *packagePlan, profileDB Database) []string {
	found := map[string]bool{}
	for _, artifact := range plan.Artifacts {
		for _, group := range artifact.Manifest.Dependencies {
			alternatives, err := parseDependencyGroup(group)
			if err != nil {
				continue
			}
			satisfied := false
			for _, alt := range alternatives {
				if pkg, ok := plan.Resolved[normalizePackageName(alt[0])]; ok {
					if ok, _ := versionSatisfies(pkg.Version, alt[1]); ok {
						satisfied = true
						break
					}
				}
				if pkg, ok := profileDB.Packages[normalizePackageName(alt[0])]; ok {
					if ok, _ := versionSatisfies(pkg.Version, alt[1]); ok {
						satisfied = true
						break
					}
				}
			}
			if satisfied {
				continue
			}
			for _, alt := range alternatives {
				if version, ok := systemPackageVersion(alt[0]); ok {
					if sat, _ := versionSatisfies(version, alt[1]); sat {
						found[formatPackageVersion(alt[0], version)] = true
						break
					}
				}
			}
		}
	}
	result := make([]string, 0, len(found))
	for dep := range found {
		result = append(result, dep)
	}
	sort.Strings(result)
	return result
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
