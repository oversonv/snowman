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
	// PROFILE-P1 gate: validate the target profile's RAW enabled
	// list before any resolution/download/commit (dry-run included).
	// A valid-but-staged profile (enabled != installed closure) is
	// operated on from the INSTALLED state: manual additions are
	// not installed here and manually removed packages are retained.
	profileDBEarly := store.DatabaseForProfile(db, settings)
	gate, err := gateTargetProfile(settings, profileDBEarly.Packages)
	if err != nil {
		return err
	}
	if gate.staged {
		gate.notice(settings)
	}
	if err := checkInstallRequestChannels(requests, settings); err != nil {
		return err
	}
	newSettings := config.CloneSettings(settings)
	verified := map[string]error{}
	if gate.staged {
		if err := store.EnsureProfileClosureStaged(paths, &db, settings, true, verified); err != nil {
			return err
		}
	} else if err := store.EnsureProfileClosureForMutation(paths, &db, settings, true, verified); err != nil {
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
		deltaChannel := root.Source
		if deltaChannel == "" {
			deltaChannel = request.ResolvedRepo
		}
		if err := config.SetEnabledPackageQualified(&newSettings, request.Name, root.Version, deltaChannel); err != nil {
			return err
		}
		// Phase 2 named delta: this explicit request is the only
		// declaration edit the commit may write. Qualified form seals
		// the channel actually resolved from; upsert is by normalized
		// name, so an existing legacy entry for the same package is
		// replaced in place by the qualified form.
		plan.DeclarationDeltas = append(plan.DeclarationDeltas, profileDeclarationDelta{Name: request.Name, Version: root.Version, Channel: deltaChannel})
	}
	// PROFILE-P1 staged semantics: the seed/resolve loop below walks
	// only roots that are enabled AND installed at the same version
	// (matchedRoots), plus explicitly requested roots (already
	// resolved above — the loop-top check skips them). Manual
	// additions (enabled but not installed) are NOT resolved here;
	// only 'profiles update' applies them. When nothing is staged
	// this is exactly the previous enabled list.
	matchedSet := map[string]bool{}
	for _, canonical := range gate.matchedRoots {
		matchedSet[canonical] = true
	}
	requestedKeys := map[string]bool{}
	for _, request := range requests {
		requestedKeys[gversion.NormalizePackageName(request.Name)] = true
	}
	seedTargets := make([]string, 0, len(newSettings.Enabled))
	for _, entry := range newSettings.Enabled {
		entryName, _, parseErr := gversion.ParseStoredPackageVersion(entry)
		if parseErr != nil {
			return parseErr
		}
		entryKey := gversion.NormalizePackageName(entryName)
		if matchedSet[entry] || requestedKeys[entryKey] {
			seedTargets = append(seedTargets, entry)
		}
	}
	for _, target := range seedTargets {
		targetChannel, rootName, rootVersion, targetQualified, parseErr := gversion.ParseStoredSpec(target)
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
		if seedInstalledRootClosureQualified(paths, settings, plan, profileDB, rootName, rootVersion, targetChannel, verified) {
			// Phase 2: the former F1/STRAY-D7948FF concretize-on-seed
			// write-back (latest -> concrete via SetEnabledPackage) is
			// DELETED. A stored "latest" is refused by the P1 gate on
			// every mutating op before this loop runs, so that path was
			// unreachable; and a seed of an untouched root is not a
			// named delta, so it must never rewrite the declaration.
			// seedInstalledRootClosure's latest tolerance stays as
			// defense in depth for non-gated internal callers.
			continue
		}
		preferredRepo := ""
		if targetQualified {
			// Qualified entries constrain resolution to their channel
			// (a source mismatch is an intended source switch via the
			// index path, surfacing as a Replace/update in Changes).
			preferredRepo = targetChannel
		} else if installed, exists := profileDB.Packages[gversion.NormalizePackageName(rootName)]; exists {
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
	// PROFILE-P1: retain manually removed packages (installed but
	// no longer enabled, hence unreachable from matchedRoots) in the
	// resolved closure so this install does not drop them. Their
	// enabled entries stay absent from newSettings — the staged
	// removal remains staged until 'profiles update'.
	for key, pkg := range gate.retained {
		if _, ok := plan.Resolved[key]; !ok {
			plan.Resolved[key] = pkg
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
		// PROFILE-P3: dry-run reports destination collisions that the
		// real commit would refuse (no writes by construction).
		return validatePlanLinkCollisions(paths, db, plan, settings, newSettings)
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
//     version (a legacy stored "latest" spec matches whatever concrete
//     version is installed; a bumped concrete spec keeps the
//     index-resolution path, which surfaces the intended Update);
//   - the root is not an explicit command-line root/pin at a different
//     version and is not marked for replacement (--reinstall);
//   - the root and every transitively included package verifies
//     against the store (via the invocation-wide verified cache, so
//     artifacts the strict closure pass already hashed are not
//     re-read), with dependency alternatives satisfied by an installed
//     package, a satisfying system package, or a satisfying explicit
//     pin already resolved into the plan. A transitive dependency
//     whose artifact does not verify is the one exception: it is
//     repaired from the index after seeding (see below).
//
// On any failure nothing is merged into the plan and the caller falls
// through to the previous index-resolution behavior, preserving its
// errors (version_not_found, downgrade/freeze guards, repair of
// unverified artifacts) for roots that are not seed-eligible.
//
// Exception: a broken TRANSITIVE dependency artifact (missing/corrupt)
// does not disqualify the root. The root seeds from installed state
// and only the broken dependency is repaired from the index (via
// resolveDependencyGroup). Re-resolving the root for that would fail
// with version_not_found once the root version leaves the rolling
// index, bricking unrelated installs with an error naming the root.
func seedInstalledRootClosure(paths platform.AppPaths, settings domain.Settings, plan *PackagePlan, profileDB domain.Database, rootName, rootVersion string, verified map[string]error) bool {
	return seedInstalledRootClosureQualified(paths, settings, plan, profileDB, rootName, rootVersion, "", verified)
}

// seedInstalledRootClosureQualified is seedInstalledRootClosure with a
// channel constraint: a non-empty channel requires the installed root's
// Source to equal it (a qualified entry installed from another channel
// is not seed-eligible; resolution goes through that channel's index).
func seedInstalledRootClosureQualified(paths platform.AppPaths, settings domain.Settings, plan *PackagePlan, profileDB domain.Database, rootName, rootVersion, channel string, verified map[string]error) bool {
	if plan == nil || plan.Resolved == nil {
		return false
	}
	key := gversion.NormalizePackageName(rootName)
	if plan.ExplicitRoots[key] || plan.Replace[key] {
		return false
	}
	root, exists := profileDB.Packages[key]
	if !exists || !(gversion.Equal(root.Version, rootVersion) || strings.EqualFold(rootVersion, "latest")) {
		return false
	}
	if channel != "" && root.Source != channel {
		return false
	}
	if pin, pinned := plan.ExplicitPins[key]; pinned && !gversion.Equal(pin.Version, root.Version) {
		return false
	}

	collected := map[string]domain.InstalledPackage{}
	visiting := map[string]bool{}
	type repairDep struct {
		dependency string
		repo       string
		// Installed dep identity for the F2 exact-version preference:
		// try the exact installed version from the index first, and
		// only fall back to newest-satisfying constraint resolution
		// when the exact version is absent/unresolvable.
		name    string
		version string
	}
	var repairDeps []repairDep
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
					if matches, checkErr := gversion.Satisfies(candidate.Version, constraint); checkErr == nil && matches {
						if store.VerifyStoredPackageWithCache(paths, candidate, verified) != nil {
							// Broken dependency artifact: a satisfying
							// already-resolved copy makes repair
							// unnecessary; otherwise record the group
							// for index repair after seeding (below)
							// and treat it as tentatively satisfied.
							if resolved, ok := plan.Resolved[depKey]; ok {
								if resolvedMatches, err := gversion.Satisfies(resolved.Version, constraint); err == nil && resolvedMatches {
									satisfied = true
									break
								}
							}
							repairDeps = append(repairDeps, repairDep{dependency: dependency, repo: candidate.Source, name: candidate.Name, version: candidate.Version})
							satisfied = true
							break
						}
						if include(candidate) {
							satisfied = true
							break
						}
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
	if len(repairDeps) == 0 {
		for pkgKey, pkg := range collected {
			if _, ok := plan.Resolved[pkgKey]; !ok {
				plan.Resolved[pkgKey] = pkg
			}
		}
		return true
	}
	// Repair only the broken transitive dependencies from the index;
	// the root and its intact closure seed from installed state. The
	// merge is atomic: snapshot the journaled plan maps first and
	// restore them wholesale if any repair fails, so a failed seed
	// leaves the plan exactly as the caller handed it over.
	resolvedSnapshot := make(map[string]domain.InstalledPackage, len(plan.Resolved))
	for k, v := range plan.Resolved {
		resolvedSnapshot[k] = v
	}
	var artifactsSnapshot map[string]domain.PackageArtifact
	if plan.Artifacts != nil {
		artifactsSnapshot = make(map[string]domain.PackageArtifact, len(plan.Artifacts))
		for k, v := range plan.Artifacts {
			artifactsSnapshot[k] = v
		}
	}
	// F3: snapshot VALUES (not just keys) for the remaining journaled
	// maps, so a failed repair restores pre-existing entries a repair
	// attempt overwrote, exactly like the wholesale Resolved/Artifacts
	// snapshots above.
	var pendingSnapshot map[string]pendingPackageDownload
	if plan.PendingDownloads != nil {
		pendingSnapshot = make(map[string]pendingPackageDownload, len(plan.PendingDownloads))
		for k, v := range plan.PendingDownloads {
			pendingSnapshot[k] = v
		}
	}
	var downloadSnapshot map[string]int64
	if plan.DownloadSizes != nil {
		downloadSnapshot = make(map[string]int64, len(plan.DownloadSizes))
		for k, v := range plan.DownloadSizes {
			downloadSnapshot[k] = v
		}
	}
	var replaceSnapshot map[string]bool
	if plan.Replace != nil {
		replaceSnapshot = make(map[string]bool, len(plan.Replace))
		for k, v := range plan.Replace {
			replaceSnapshot[k] = v
		}
	}
	for pkgKey, pkg := range collected {
		if _, ok := plan.Resolved[pkgKey]; !ok {
			plan.Resolved[pkgKey] = pkg
		}
	}
	seenRepair := map[string]bool{}
	for _, repair := range repairDeps {
		if seenRepair[repair.dependency] {
			continue
		}
		seenRepair[repair.dependency] = true
		repo := repair.repo
		if repo == "" {
			repo = root.Source
		}
		// F2: prefer the dep's EXACT installed version from the index
		// (preferred repo = installed.Source, carried in repair.repo)
		// so repairing a broken artifact does not silently upgrade it
		// to the newest satisfying version. Only when the exact
		// version is absent from the index or fails to resolve fall
		// back to constraint resolution (newest satisfying). An
		// explicit pin for the dep keeps the pinned path inside
		// resolveDependencyGroup untouched. The exact attempt runs
		// under an undo checkpoint like resolveDependencyGroup's own
		// attempts, so a failed exact resolve leaves no partial writes
		// before the fallback.
		repairErr := func() error {
			if repair.name != "" && repair.version != "" {
				if _, pinned := plan.ExplicitPins[gversion.NormalizePackageName(repair.name)]; !pinned {
					if exactRepo, _, exactVersion, entry, findErr := repositoryLoader.FindVersionCached(plan.Opts.context(), settings, repair.name, repair.version, repo, plan.Opts.cacheOptions(), plan.Indexes); findErr == nil && gversion.Equal(exactVersion, repair.version) {
						resolveName := repair.name
						if entry.Package != "" && gversion.NormalizePackageName(entry.Package) != gversion.NormalizePackageName(repair.name) {
							resolveName = entry.Package
						}
						plan.undoMark()
						if resolveErr := ResolvePackage(paths, settings, profileDB, plan, exactRepo, resolveName, exactVersion, false); resolveErr == nil {
							plan.undoSuccess()
							return nil
						} else {
							plan.undoRollback()
						}
					}
				}
			}
			return resolveDependencyGroup(paths, settings, profileDB, plan, repair.dependency, repo, false)
		}()
		if repairErr != nil {
			// F3: drop temp artifact files created by the rolled-back
			// repair (new/changed vs the snapshot) before restoring,
			// so they are not orphaned once Artifacts is restored.
			for k, artifact := range plan.Artifacts {
				if prior, ok := artifactsSnapshot[k]; ok && prior.RawPath == artifact.RawPath {
					continue
				}
				removeArtifactRawPath(artifact)
			}
			plan.Resolved = resolvedSnapshot
			if artifactsSnapshot != nil {
				plan.Artifacts = artifactsSnapshot
			}
			if pendingSnapshot != nil {
				plan.PendingDownloads = pendingSnapshot
			}
			if downloadSnapshot != nil {
				plan.DownloadSizes = downloadSnapshot
			}
			if replaceSnapshot != nil {
				plan.Replace = replaceSnapshot
			}
			return false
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
