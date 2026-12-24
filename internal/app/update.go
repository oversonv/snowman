package app

import (
	"fmt"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/config"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	repository "github.com/oversonv/snowman/internal/repository/spkg"
	"github.com/oversonv/snowman/internal/store"
	gversion "github.com/oversonv/snowman/internal/version"
)

func SetFreezeForProfile(paths platform.AppPaths, spec, profile string, frozen bool) error {
	_, _, err := setFreezeForProfile(paths, spec, frozen, false, func() (domain.Settings, domain.Database, error) {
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
	version, _, err := setFreezeForProfile(paths, spec, frozen, false, func() (domain.Settings, domain.Database, error) {
		return settings, db, nil
	}, func() (domain.Settings, error) {
		return active, nil
	})
	return version, err
}

// PreviewFreezeForProfileLoaded is SetFreezeForProfileLoaded without the
// commit (flags lane F3, --dry-run): it runs the same validation and
// returns the resolved version plus whether the registry would change
// (false when already frozen), writing nothing.
func PreviewFreezeForProfileLoaded(paths platform.AppPaths, spec string, frozen bool, settings, active domain.Settings, db domain.Database) (string, bool, error) {
	return setFreezeForProfile(paths, spec, frozen, true, func() (domain.Settings, domain.Database, error) {
		return settings, db, nil
	}, func() (domain.Settings, error) {
		return active, nil
	})
}

func setFreezeForProfile(paths platform.AppPaths, spec string, frozen bool, dryRun bool, loadState func() (domain.Settings, domain.Database, error), loadActive func() (domain.Settings, error)) (string, bool, error) {
	channel, name, version, err := gversion.ParseFreezeSpecWithChannel(spec)
	if err != nil {
		return "", false, err
	}
	settings, db, err := loadState()
	if err != nil {
		return "", false, err
	}
	// REVIEW-1.8 gate (same as P1): freeze/unfreeze seal a
	// generation, so refuse on duplicates / stored "latest" /
	// malformed enabled entries in the RAW profile file before
	// any closure check or commit — dry-run included (this
	// function serves both). Without this, NormalizeSettings'
	// silent max-pick would be sealed into the new generation.
	// Gate precedes EnsureProfileClosure so the refusal names
	// the raw offending entries rather than a downstream
	// closure mismatch on the normalized view.
	if _, err := gateTargetProfile(settings, nil); err != nil {
		return "", false, err
	}
	if err := store.EnsureProfileClosureForMutation(paths, &db, settings, false, nil); err != nil {
		return "", false, err
	}
	key := gversion.NormalizePackageName(name)
	// Freeze is a store property: the package must be physically in
	// the store (any artifact), not necessarily in the target
	// profile's closure. Freeze never removes the package from any
	// profile closure or Enabled set.
	p, ok := findStoreWidePackage(db, key, version)
	if !ok {
		return "", false, apperrors.New("package_not_installed", spec)
	}
	if detail, mismatch := specChannelMismatch(channel, p); mismatch {
		return "", false, apperrors.New("package_not_installed", spec+": "+detail)
	}
	version = p.Version
	// PERF-10 (local reuse only): no db mutation intervenes before
	// plan.Resolved below, so one build serves the lookup and the plan.
	profilePackages := store.PackagesForProfile(db, settings.ProfileName)
	// inProfileAtVersion: the target profile holds this exact version.
	// A per-profile pin is only valid then (closure validation rejects
	// pins referencing absent/different versions).
	inProfileAtVersion := false
	if profPkg, ok := profilePackages[key]; ok && gversion.Equal(profPkg.Version, version) {
		inProfileAtVersion = true
	}

	globalPinned := gversion.Equal(db.FrozenPackages[key], version)
	profilePinned := gversion.Equal(db.ProfileFrozen[settings.ProfileName][key], version)
	anyProfilePinned := false
	for _, frozen := range db.ProfileFrozen {
		if gversion.Equal(frozen[key], version) {
			anyProfilePinned = true
			break
		}
	}
	if frozen {
		// Already fully frozen (globally, and per-profile when the
		// package lives in the target profile): no-op success.
		if globalPinned && (!inProfileAtVersion || profilePinned) {
			return version, false, nil
		}
	} else {
		if !globalPinned && !profilePinned && !anyProfilePinned {
			return "", false, apperrors.New("package_not_frozen", spec)
		}
	}
	active, err := loadActive()
	if err != nil {
		return "", false, err
	}
	plan := NewPackagePlan()
	plan.ParallelDownload = true
	plan.Resolved = profilePackages
	plan.Frozen = map[string]string{}
	for packageName, packageVersion := range db.ProfileFrozen[settings.ProfileName] {
		plan.Frozen[packageName] = packageVersion
	}
	if frozen {
		// Dual write: global registry always; the target profile's
		// pins only when the profile holds this exact version (a
		// per-profile pin for an absent/different version would fail
		// closure validation).
		if inProfileAtVersion {
			plan.Frozen[key] = version
		}
	} else {
		delete(plan.Frozen, key)
	}
	plan.FrozenGlobal = map[string]string{}
	for packageName, packageVersion := range db.FrozenPackages {
		plan.FrozenGlobal[packageName] = packageVersion
	}
	if frozen {
		plan.FrozenGlobal[key] = version
	} else {
		delete(plan.FrozenGlobal, key)
		// Unfreeze is total: clear this name's pin in every profile.
		plan.FrozenProfiles = map[string]map[string]string{}
		for profile, frozenMap := range db.ProfileFrozen {
			replacement := map[string]string{}
			for packageName, packageVersion := range frozenMap {
				if gversion.NormalizePackageName(packageName) != key {
					replacement[packageName] = packageVersion
				}
			}
			plan.FrozenProfiles[profile] = replacement
		}
	}
	if dryRun {
		// Flags lane F3 preview: validation above already ran; the
		// registry would change (the no-op case returned earlier).
		// PROFILE-P3: also report destination collisions the real
		// commit would refuse (freeze seals a generation too).
		if err := validatePlanLinkCollisions(paths, db, plan, settings, settings); err != nil {
			return "", false, err
		}
		return version, true, nil
	}
	if err := commitPackagePlan(paths, db, plan, settings, settings, active, active, false); err != nil {
		return "", false, err
	}
	return version, true, nil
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

// UpdateEnvironmentForProfileWithPlanWithOptions upgrades the selected
// package(s) store-wide: every profile referencing an older version
// moves to the newest channel version (the profile argument only
// selects which settings provide channels and the plan's profile
// label), store-only artifacts are replaced, and frozen packages are
// skipped and reported. The channel is mandatory so an update never
// silently changes package source.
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

// isFrozenForUpdate reports whether updating name from its current
// version is blocked by a freeze (global registry or the given
// profile's pins — store.IsPackageFrozen is the union helper).
func isFrozenForUpdate(db domain.Database, profile, name, version string) bool {
	return store.IsPackageFrozen(db, profile, name, version)
}

type envUpdateJob struct {
	settings    domain.Settings
	newSettings domain.Settings
	plan        *PackagePlan
	storeOnly   bool
}

// LOCK-P1 exemption: env update INTENDS the newest versions, so it
// always resolves against the live index and never the lock snapshot
// (locked loads would defeat the update). Snapshot persistence at
// load time still records the new identities for later seals.
//
// updateEnvironmentLoaded is the store-wide env update: for the
// selected package(s) it resolves the latest version in the channel
// once, then updates EVERY profile whose closure references an older
// version (Enabled roots move to the new version; dependency-only
// references move when the new version satisfies dependents), replaces
// store-only artifacts, skips frozen packages with an explicit report,
// and finally physically deletes replaced artifacts that no current
// closure, retained generation, or legacy record references
// (deleteUnreferencedRemovedArtifacts).
//
// Commit route (ATOMIC-P4): planning, resolution AND downloads for
// all profiles happen first against the original snapshot (so the
// aggregated plan and DryRun are write-free, and a prepare-phase
// failure switches zero profiles); commits then run sequentially per
// profile via commitPackagePlan, reloading the DB from disk between
// jobs. Each job is journal-atomic; a failure during the switch phase
// rolls every already-committed profile back to its pre-update
// generation (see rollbackCommitted below), best effort per profile.
func updateEnvironmentLoaded(paths platform.AppPaths, spec string, opts ExecutionOptions, onStart func(), onPlan func(EnvUpdatePlan), settings domain.Settings, db domain.Database, loadActive func() (domain.Settings, error)) error {
	repo, selector, err := gversion.ParseUpdateSpec(spec)
	if err != nil {
		return err
	}
	// REVIEW-1.8 gate (same mechanism as P1, gateTargetProfile):
	// env update is store-wide and its per-profile commits seal
	// generations, so WITHOUT a gate NormalizeSettings' silent
	// duplicate max-pick (and tolerated stored "latest") would
	// be written back and sealed for every profile it touches.
	// Chosen granularity: UPFRONT-ALL — validate every profile
	// in the store (all ProfileClosures entries plus the target
	// profile) BEFORE any closure check, resolution, download,
	// or commit, and refuse the whole operation atomically,
	// naming the first offending profile (gateTargetProfile
	// prefixes the profile path and names both duplicate
	// entries verbatim). Dry-run is gated equally (the gate
	// sits ahead of the opts.DryRun branch). Profiles a given
	// update would not commit are still validated: the update
	// is store-wide, and refusing upfront is simpler and
	// safer than predicting which jobs resolution will create.
	{
		gateProfiles := make([]string, 0, len(db.ProfileClosures)+1)
		for profile := range db.ProfileClosures {
			gateProfiles = append(gateProfiles, profile)
		}
		sort.Strings(gateProfiles)
		targetInClosures := false
		for _, profile := range gateProfiles {
			if profile == settings.ProfileName {
				targetInClosures = true
				break
			}
		}
		if !targetInClosures {
			gateProfiles = append(gateProfiles, settings.ProfileName)
		}
		for _, profile := range gateProfiles {
			profSettings := settings
			if profile != settings.ProfileName {
				loaded, loadErr := config.LoadEnvironmentSettingsWithOptions(paths, strings.TrimSuffix(profile, ".toml"), opts.DryRun)
				if loadErr != nil {
					return loadErr
				}
				profSettings = loaded
			}
			if _, err := gateTargetProfile(profSettings, nil); err != nil {
				return err
			}
		}
	}
	verified := map[string]error{}
	if err := store.EnsureProfileClosureForMutation(paths, &db, settings, false, verified); err != nil {
		return err
	}
	if repo != "" {
		if _, exists := repository.RepositoryChannel(settings, repo); !exists {
			return apperrors.New("channel_not_found", repo)
		}
	}
	isAll := strings.EqualFold(selector, "all")
	selectedKey := gversion.NormalizePackageName(selector)

	// Physical store inventory grouped by normalized name. This must
	// enumerate every artifact Dir, NOT store.AllInstalledPackages:
	// that helper deduplicates by name#version for display (env list),
	// so two distinct artifacts of the same name#version (e.g. a
	// profile-referenced v1 and a store-only v1 from another channel)
	// collapse to one — whichever the map iteration hits last. The
	// store-only replacement pass below then randomly picked the
	// referenced artifact, found it referenced, and never queued the
	// store-only one for replacement/deletion (flaky
	// TestEnvUpdateStoreWideAcrossProfilesAndStoreOnly, CI run
	// 49640959467). Deduplicate by Dir (legacy Packages records are
	// promoted into Artifacts on load, so the Packages pass only adds
	// Dirs not already present) and sort by Dir for determinism.
	byDir := map[string]domain.InstalledPackage{}
	for dir, pkg := range db.Artifacts {
		if pkg.Dir == "" {
			pkg.Dir = dir
		}
		byDir[pkg.Dir] = pkg
	}
	for _, pkg := range db.Packages {
		if pkg.Dir == "" {
			continue
		}
		if _, ok := byDir[pkg.Dir]; !ok {
			byDir[pkg.Dir] = pkg
		}
	}
	artifactDirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		artifactDirs = append(artifactDirs, dir)
	}
	sort.Strings(artifactDirs)
	byName := map[string][]domain.InstalledPackage{}
	for _, dir := range artifactDirs {
		pkg := byDir[dir]
		key := gversion.NormalizePackageName(pkg.Name)
		byName[key] = append(byName[key], pkg)
	}

	sharedIndexes := map[string]domain.RepositoryIndex{}
	candidateKeys := []string{}
	// Legacy update form (<package>#latest, repo==""): derive the
	// channel from the installed record so an unqualified update never
	// silently changes source. "all" has no installed record to derive
	// from and stays channel-mandatory.
	if repo == "" {
		if isAll {
			return apperrors.New("invalid_env_update_format", spec+"; update all requires a channel: <channel>#all#latest")
		}
		key := gversion.NormalizePackageName(selector)
		for _, pkg := range byName[key] {
			if pkg.Source != "" && pkg.Source != "legacy" {
				if _, exists := repository.RepositoryChannel(settings, pkg.Source); exists {
					repo = pkg.Source
					break
				}
			}
		}
		if repo == "" {
			// No usable installed Source: fall back to searching every
			// configured channel for the package's latest version.
			resolvedRepo, _, _, _, findErr := repositoryLoader.FindVersionCached(opts.context(), settings, selector, "latest", "", opts.cacheOptions(), sharedIndexes)
			if findErr != nil {
				return findErr
			}
			repo = resolvedRepo
		}
	}
	if isAll {
		channel, exists := repository.RepositoryChannel(settings, repo)
		if !exists {
			return apperrors.New("channel_not_found", repo)
		}
		index, err := repositoryLoader.LoadIndexCached(opts.context(), channel, opts.cacheOptions(), sharedIndexes)
		if err != nil {
			return err
		}
		for key, pkgs := range byName {
			match := false
			for _, pkg := range pkgs {
				if pkg.Source == repo {
					match = true
					break
				}
			}
			if !match {
				// Source absent (empty) on some artifact: fall back
				// to resolvability by name in this channel.
				for _, pkg := range pkgs {
					if pkg.Source == "" {
						if _, resolvable := index.Packages[key]; resolvable {
							match = true
						}
						break
					}
				}
			}
			if match {
				candidateKeys = append(candidateKeys, key)
			}
		}
	} else {
		if _, ok := byName[selectedKey]; !ok {
			return apperrors.New("package_not_installed", selector+" in the store")
		}
		candidateKeys = []string{selectedKey}
	}
	sort.Strings(candidateKeys)

	channelLabel := repo
	if channelLabel == "" {
		channelLabel = "all"
	}
	result := EnvUpdatePlan{Channel: channelLabel, Selector: selector, Profile: strings.TrimSuffix(settings.ProfileName, ".toml"), TargetCount: len(candidateKeys)}

	frozenSeen := map[string]bool{}
	addFrozen := func(pkg domain.InstalledPackage) {
		line := gversion.FormatPackageVersion(pkg.Name, pkg.Version)
		if !frozenSeen[line] {
			frozenSeen[line] = true
			result.Frozen = append(result.Frozen, pkg)
		}
	}
	unavailableSeen := map[string]bool{}
	addUnavailable := func(pkg domain.InstalledPackage) {
		line := gversion.FormatPackageVersion(pkg.Name, pkg.Version)
		if !unavailableSeen[line] {
			unavailableSeen[line] = true
			result.Unavailable = append(result.Unavailable, pkg)
		}
	}

	// Referenced artifact dirs and referencing profiles (original snapshot).
	referencedDirs := map[string]bool{}
	profileNames := make([]string, 0, len(db.ProfileClosures))
	for profile, closure := range db.ProfileClosures {
		profileNames = append(profileNames, profile)
		for _, dir := range closure {
			referencedDirs[dir] = true
		}
	}
	sort.Strings(profileNames)

	profileSettingsCache := map[string]domain.Settings{}
	loadProfileSettings := func(profile string) (domain.Settings, error) {
		if cached, ok := profileSettingsCache[profile]; ok {
			return cached, nil
		}
		var profSettings domain.Settings
		var err error
		if profile == settings.ProfileName {
			profSettings = settings
		} else {
			profSettings, err = config.LoadEnvironmentSettingsWithOptions(paths, strings.TrimSuffix(profile, ".toml"), opts.DryRun)
			if err != nil {
				return domain.Settings{}, err
			}
			dbCopy := db
			if err := store.EnsureProfileClosureForMutation(paths, &dbCopy, profSettings, false, verified); err != nil {
				return domain.Settings{}, err
			}
		}
		profileSettingsCache[profile] = profSettings
		return profSettings, nil
	}

	started := false
	markStarted := func() {
		if onStart != nil && !started {
			onStart()
			started = true
		}
	}

	var jobs []envUpdateJob
	var deletionCandidates []domain.InstalledPackage
	deletionSeen := map[string]bool{}
	addDeletionCandidate := func(pkg domain.InstalledPackage) {
		if pkg.Dir == "" || deletionSeen[pkg.Dir] {
			return
		}
		deletionSeen[pkg.Dir] = true
		deletionCandidates = append(deletionCandidates, pkg)
	}

	for _, key := range candidateKeys {
		channel, exists := repository.RepositoryChannel(settings, repo)
		if !exists {
			return apperrors.New("channel_not_found", repo)
		}
		index, err := repositoryLoader.LoadIndexCached(opts.context(), channel, opts.cacheOptions(), sharedIndexes)
		if err != nil {
			return err
		}
		_, latest, found := repository.LatestRepositoryVersion(index.Packages[key])
		if !found {
			if !isAll {
				best, _ := findStoreWidePackage(db, key, "")
				return apperrors.New("version_not_found", best.Name+" latest in channel "+repo)
			}
			if best, ok := findStoreWidePackage(db, key, ""); ok {
				addUnavailable(best)
			}
			continue
		}

		profileJobsForKey := 0
		anyProfileReferencesKey := false
		for _, profile := range profileNames {
			profSettings, err := loadProfileSettings(profile)
			if err != nil {
				return err
			}
			profileDB := store.DatabaseForProfile(db, profSettings)
			oldPkg, ok := profileDB.Packages[key]
			if !ok {
				continue
			}
			anyProfileReferencesKey = true
			if gversion.Equal(oldPkg.Version, latest) {
				continue
			}
			comparison, compareErr := compareRepositoryVersions(latest, oldPkg.Version)
			if compareErr != nil {
				return apperrors.New("invalid_version", compareErr.Error())
			}
			if comparison <= 0 {
				continue
			}
			// Qualified entries pin their update source: a newer
			// version offered by a different channel is not taken
			// for this profile.
			pinnedChannel := ""
			for _, enabled := range profSettings.Enabled {
				if ch, enabledName, _, qualified, parseErr := gversion.ParseStoredSpec(enabled); parseErr == nil && qualified && gversion.NormalizePackageName(enabledName) == key {
					pinnedChannel = ch
					break
				}
			}
			if pinnedChannel != "" && pinnedChannel != repo {
				continue
			}
			if isFrozenForUpdate(db, profile, key, oldPkg.Version) {
				addFrozen(oldPkg)
				continue
			}
			markStarted()
			plan := newPackagePlanWithOptions(opts)
			plan.Indexes = sharedIndexes
			seedPlanVerifiedDirs(plan, verified)
			plan.ParallelDownload = true
			if err := ResolvePackage(paths, profSettings, profileDB, plan, repo, oldPkg.Name, latest, false); err != nil {
				return err
			}
			newSettings := config.CloneSettings(profSettings)
			for _, enabled := range profSettings.Enabled {
				enabledChannel, enabledName, _, enabledQualified, parseErr := gversion.ParseStoredSpec(enabled)
				if parseErr != nil {
					return parseErr
				}
				if gversion.NormalizePackageName(enabledName) == key {
					deltaChannel := ""
					if enabledQualified {
						deltaChannel = enabledChannel
					}
					if err := config.SetEnabledPackageQualified(&newSettings, oldPkg.Name, latest, deltaChannel); err != nil {
						return err
					}
					// Phase 2 env-update delta scope: ONLY the entry of
					// a package this update actually bumped (and only
					// when it is an enabled root here) may be rewritten
					// to the new concrete version (qualification
					// preserved); every other entry — and profiles
					// whose package was not updated — stays
					// byte-preserved.
					plan.DeclarationDeltas = append(plan.DeclarationDeltas, profileDeclarationDelta{Name: oldPkg.Name, Version: latest, Channel: deltaChannel})
				}
			}
			available := make(map[string]domain.InstalledPackage, len(profileDB.Packages)+len(plan.Resolved))
			for availKey, pkg := range profileDB.Packages {
				available[availKey] = pkg
			}
			for availKey, pkg := range plan.Resolved {
				available[availKey] = pkg
			}
			closure, err := closureFromEnabledWithPlanned(paths, newSettings, available, plan.Resolved, verified)
			if err != nil {
				return err
			}
			plan.Resolved = closure
			result.Changes = append(result.Changes, packagePlanChanges(paths, profileDB.Packages, plan)...)
			for pkgKey, pkg := range profileDB.Packages {
				if _, retained := closure[pkgKey]; !retained {
					result.Changes = append(result.Changes, domain.PackageTransactionItem{Package: pkg, Action: "Remove"})
				}
			}
			jobs = append(jobs, envUpdateJob{settings: profSettings, newSettings: newSettings, plan: plan})
			profileJobsForKey++
			addDeletionCandidate(oldPkg)
		}

		// Store-only artifacts for this name: replaced when a profile
		// job for this name exists in this invocation, or when no
		// profile references the name at all. (An unrelated older
		// store-only artifact left behind by a previous install is
		// not garbage-collected by an update that changes nothing.)
		if profileJobsForKey > 0 || !anyProfileReferencesKey {
			var qualifying []domain.InstalledPackage
			for _, pkg := range byName[key] {
				if referencedDirs[pkg.Dir] {
					continue
				}
				if gversion.Equal(pkg.Version, latest) {
					continue
				}
				comparison, compareErr := compareRepositoryVersions(latest, pkg.Version)
				if compareErr != nil {
					return apperrors.New("invalid_version", compareErr.Error())
				}
				if comparison <= 0 {
					continue
				}
				qualifying = append(qualifying, pkg)
			}
			if len(qualifying) > 0 {
				var unfrozen []domain.InstalledPackage
				for _, pkg := range qualifying {
					if isFrozenForUpdate(db, "", key, pkg.Version) {
						addFrozen(pkg)
					} else {
						unfrozen = append(unfrozen, pkg)
					}
				}
				if len(unfrozen) > 0 {
					best := unfrozen[0]
					for _, pkg := range unfrozen[1:] {
						if cmp, cmpErr := gversion.Compare(pkg.Version, best.Version); cmpErr == nil && cmp > 0 {
							best = pkg
						}
					}
					markStarted()
					plan := newPackagePlanWithOptions(opts)
					plan.Indexes = sharedIndexes
					seedPlanVerifiedDirs(plan, verified)
					plan.ParallelDownload = true
					targetDB := store.DatabaseForProfile(db, settings)
					if err := ResolvePackage(paths, settings, targetDB, plan, repo, best.Name, latest, false); err != nil {
						return err
					}
					if newPkg, ok := plan.Resolved[key]; ok && newPkg.Dir != best.Dir {
						result.Changes = append(result.Changes, domain.PackageTransactionItem{Package: newPkg, Action: packageChangeAction(best, newPkg, true)})
					}
					jobs = append(jobs, envUpdateJob{settings: settings, newSettings: settings, plan: plan, storeOnly: true})
					for _, pkg := range unfrozen {
						addDeletionCandidate(pkg)
					}
				}
			}
		}
	}

	sort.Slice(result.Frozen, func(i, j int) bool {
		return gversion.FormatPackageVersion(result.Frozen[i].Name, result.Frozen[i].Version) < gversion.FormatPackageVersion(result.Frozen[j].Name, result.Frozen[j].Version)
	})
	sort.Slice(result.Unavailable, func(i, j int) bool {
		return gversion.FormatPackageVersion(result.Unavailable[i].Name, result.Unavailable[i].Version) < gversion.FormatPackageVersion(result.Unavailable[j].Name, result.Unavailable[j].Version)
	})
	if onPlan != nil {
		onPlan(result)
	}
	if opts.DryRun {
		// PROFILE-P3: dry-run reports destination collisions per job
		// (store-only jobs validate against the unchanged closure,
		// mirroring their Resolved=nil commit below).
		for _, job := range jobs {
			jobPlan := job.plan
			if job.storeOnly {
				planCopy := *job.plan
				planCopy.Resolved = nil
				jobPlan = &planCopy
			}
			if err := validatePlanLinkCollisions(paths, db, jobPlan, job.settings, job.newSettings); err != nil {
				return err
			}
		}
		return nil
	}
	if len(jobs) == 0 {
		return nil
	}

	currentActive, err := loadActive()
	if err != nil {
		return err
	}
	// ATOMIC-P4 prepare-all phase: every job's downloads complete
	// BEFORE any profile switches, so a download failure leaves zero
	// profiles switched. Resolution for all jobs already happened
	// against the original snapshot above; per-job extraction still
	// runs inside commitPackagePlan's Phase A (staging only, no
	// visible writes), and a failure there during the switch phase is
	// covered by the rollback loop below.
	for _, job := range jobs {
		if err := downloadPendingPackages(job.plan); err != nil {
			return err
		}
	}
	// Pre-switch generation per affected profile (first job wins; a
	// profile may appear in several jobs). Recorded before any commit
	// so a mid-switch failure can reactivate the exact previous
	// generation for every already-committed profile.
	previousGeneration := map[string]string{}
	for _, job := range jobs {
		if job.storeOnly {
			continue
		}
		if _, seen := previousGeneration[job.settings.ProfileName]; !seen {
			prevID, prevErr := profilefiles.ReadCurrent(paths.Profiles, job.settings.ProfileName)
			if prevErr != nil {
				return prevErr
			}
			previousGeneration[job.settings.ProfileName] = prevID
		}
	}
	// rollbackCommitted reactivates each already-switched profile's
	// previous generation (reverse commit order) through the regular
	// journaled generation-rollback commit, which also recomputes
	// links/DB closure/declaration for that profile. Best effort: a
	// profile with no previous generation (legacy cohort) or a failed
	// rollback commit is reported in the returned error; the affected
	// profile then needs `profiles rollback` to its retained prior
	// generation (or a repair reconcile) to converge.
	var committedProfiles []string
	committedSet := map[string]bool{}
	rollbackCommitted := func(cause error) error {
		var failures []string
		for i := len(committedProfiles) - 1; i >= 0; i-- {
			profile := committedProfiles[i]
			prevID := previousGeneration[profile]
			name := strings.TrimSuffix(profile, ".toml")
			if prevID == "" {
				failures = append(failures, fmt.Sprintf("%s: no previous generation to restore", profile))
				continue
			}
			if rbErr := RollbackProfileWithPlan(paths, name, prevID, nil); rbErr != nil {
				failures = append(failures, fmt.Sprintf("%s: rollback to %s failed: %v", profile, prevID, rbErr))
			}
		}
		if len(failures) > 0 {
			return fmt.Errorf("%w; env update rollback incomplete (%s); affected profiles keep their switched generations until rolled back manually", cause, strings.Join(failures, "; "))
		}
		return cause
	}
	currentDB := db
	for _, job := range jobs {
		if opts.ProfileCommitHook != nil && !job.storeOnly {
			if hookErr := opts.ProfileCommitHook(job.settings.ProfileName); hookErr != nil {
				return rollbackCommitted(hookErr)
			}
		}
		newActive := currentActive
		if !job.storeOnly && currentActive.ProfilePath == job.settings.ProfilePath {
			newActive = job.newSettings
		}
		plan := job.plan
		if job.storeOnly {
			// Artifact-only commit: no profile closure is rewritten.
			plan.Resolved = nil
		}
		if err := commitPackagePlan(paths, currentDB, plan, job.settings, job.newSettings, currentActive, newActive, false); err != nil {
			return rollbackCommitted(err)
		}
		if !job.storeOnly && !committedSet[job.settings.ProfileName] {
			committedSet[job.settings.ProfileName] = true
			committedProfiles = append(committedProfiles, job.settings.ProfileName)
		}
		if !job.storeOnly && currentActive.ProfilePath == job.settings.ProfilePath {
			currentActive = job.newSettings
		}
		reloaded, err := store.LoadDatabaseWithOptions(paths.Database, false)
		if err != nil {
			return rollbackCommitted(err)
		}
		currentDB = reloaded
	}
	// Physical pass: replaced artifacts unreferenced by current closures,
	// retained generations, and legacy records are deleted through the
	// single L1 mechanism.
	if len(deletionCandidates) > 0 {
		if err := deleteUnreferencedRemovedArtifacts(paths, deletionCandidates); err != nil {
			return err
		}
	}
	return nil
}

func compareRepositoryVersions(candidate, installed string) (int, error) {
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

// readCurrentGeneration reads the profile's current generation
// manifest. found=false means there is no current generation
// pointer (no generation sealed yet).
func readCurrentGeneration(paths platform.AppPaths, settings domain.Settings) (domain.ProfileGeneration, bool, error) {
	if settings.ProfileName == "" {
		return domain.ProfileGeneration{}, false, nil
	}
	generationID, err := profilefiles.ReadCurrent(paths.Profiles, settings.ProfileName)
	if err != nil {
		return domain.ProfileGeneration{}, false, err
	}
	if generationID == "" {
		return domain.ProfileGeneration{}, false, nil
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, settings.ProfileName, generationID)
	if err != nil {
		return domain.ProfileGeneration{}, false, err
	}
	generation, err := profilefiles.ReadManifest(manifestPath, settings.ProfileName, generationID)
	if err != nil {
		return domain.ProfileGeneration{}, false, err
	}
	return generation, true, nil
}

// channelSnapshotFormatCompatible reports whether a lock-snapshot
// channel format can be served by a currently configured channel.
// Configured channels have no format field of their own (every
// channel resolves through the SPKG loader), and new snapshots
// always record "spkg"; an empty snapshot format (legacy witness)
// is compatible, any other recorded format is not.
func channelSnapshotFormatCompatible(format string) bool {
	return format == "" || strings.EqualFold(format, "spkg")
}

// channelRebasesForProfile computes lock-snapshot channel rebases
// for profiles update ONLY: for each qualified entry whose channel
// is no longer configured, if the current generation's lock
// snapshot recorded that channel with a URL that a configured
// channel now serves under a different name (format compatible),
// the entry rebinds to that configured channel. This is the
// channel-rename migration: the snapshot proves the two names
// denote the same repository (same URL), whereas a URL change
// proves nothing and keeps today's refusal. Any snapshot-read
// failure yields no rebases, so the P1 gate below refuses exactly
// as it did before rebasing existed. env install/remove never
// consult this helper (see gateTargetProfileWithRebases).
func channelRebasesForProfile(paths platform.AppPaths, settings domain.Settings) map[string]string {
	configured := map[string]bool{}
	for _, ch := range settings.Channels {
		configured[ch.Name] = true
	}
	raw, err := readRawEnabled(settings)
	if err != nil {
		return nil
	}
	unknown := map[string]bool{}
	for _, entry := range raw {
		canonical, _, canonErr := gversion.CanonicalizeStoredSpec(entry)
		if canonErr != nil {
			continue
		}
		entryChannel, _, _, qualified, parseErr := gversion.ParseStoredSpec(canonical)
		if parseErr != nil || !qualified {
			continue
		}
		if !configured[entryChannel] {
			unknown[entryChannel] = true
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	generation, found, genErr := readCurrentGeneration(paths, settings)
	if genErr != nil || !found || len(generation.Channels) == 0 {
		// No current generation, pre-P2 generation (no snapshot),
		// or an unreadable manifest: no rebind evidence. The gate
		// refuses unknown channels as today.
		return nil
	}
	rebases := map[string]string{}
	for _, locked := range generation.Channels {
		if !unknown[locked.Name] || locked.URL == "" || !channelSnapshotFormatCompatible(locked.Format) {
			continue
		}
		for _, ch := range settings.Channels {
			if ch.URL == locked.URL {
				// First configured channel (settings order is the
				// documented preference order) serving the locked
				// URL wins when several names share one URL.
				rebases[locked.Name] = ch.Name
				break
			}
		}
	}
	if len(rebases) == 0 {
		return nil
	}
	return rebases
}

// applyLockedGeneration preloads plan.Indexes with the snapshot-store
// indexes locked by the profile's current generation manifest
// (ProfileGeneration.Channels), so Find/Select/Resolve all resolve
// against the locked identities. Missing snapshots warn and leave
// that channel to live resolution; a corrupt/mismatched snapshot is
// a hard error from repository.LoadIndexSnapshot. A locked channel
// renamed in configuration (rebases) preloads under its new
// configured name, since URL+format match proves same repository;
// the rebind itself is warned about (once) by UpdateProfileLoaded.
func applyLockedGeneration(paths platform.AppPaths, settings domain.Settings, opts ExecutionOptions, plan *PackagePlan, rebases map[string]string) error {
	generation, found, err := readCurrentGeneration(paths, settings)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if len(generation.Channels) == 0 {
		// Pre-P2 generation: no lock was recorded. Resolve live
		// (existing behavior) with no warning — absence of a lock
		// is the expected state, not a degraded one.
		return nil
	}
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = paths.Cache
	}
	for _, locked := range generation.Channels {
		if locked.IndexIdentity == "" {
			config.ReportWarning(fmt.Sprintf("lock snapshot for channel %s has no index identity; resolving against live index", locked.Name))
			continue
		}
		channelName := locked.Name
		if newName, rebound := rebases[locked.Name]; rebound {
			channelName = newName
		}
		channel, ok := repository.RepositoryChannel(settings, channelName)
		if !ok {
			config.ReportWarning(fmt.Sprintf("locked channel %s is not configured; resolving against live indexes", locked.Name))
			continue
		}
		if locked.URL != "" && channel.URL != locked.URL {
			// The channel moved since the lock was sealed; the
			// locked identity belongs to another URL. Resolve live.
			config.ReportWarning(fmt.Sprintf("channel %s URL changed since generation %s was sealed; lock snapshot not applied, resolving against live index", locked.Name, generation.ID))
			continue
		}
		index, found, err := repository.LoadIndexSnapshot(cacheDir, channel, locked.IndexIdentity)
		if err != nil {
			return err
		}
		if !found {
			config.ReportWarning(fmt.Sprintf("lock snapshot missing for channel %s; resolving against live index", locked.Name))
			continue
		}
		plan.Indexes[repository.RepositoryIndexCacheKey(channel)] = index
	}
	return nil
}

// UpdateProfileLoaded is UpdateProfileWithPlanWithOptions with
// caller-loaded state (PERF-11): settings is the target profile's
// settings (resolved by the caller from the profile name — the default
// profile when empty, else the named one), active the
// currently-loaded profile's, db the database snapshot. Callers must
// load with the same dry-run mode as opts.DryRun.
func UpdateProfileLoaded(paths platform.AppPaths, makeCurrent bool, opts ExecutionOptions, onPlan func(PackageUpdatePlan), settings, active domain.Settings, db domain.Database) error {
	if settings.ProfileDeclarationError != "" {
		return apperrors.New("invalid_config", settings.ProfileDeclarationError)
	}
	// Channel-rename rebind (profiles update ONLY): a qualified
	// entry whose channel was renamed in configuration rebinds to
	// the configured channel now serving the lock snapshot's URL
	// (see channelRebasesForProfile). env install/remove keep
	// refusing unknown channels at their gate.
	rebases := channelRebasesForProfile(paths, settings)
	// PROFILE-P1 gate: refuse on an invalid RAW enabled list
	// (duplicates, "latest", malformed entries) before any
	// resolution/download/commit — dry-run included. A valid
	// staged profile is applied as-is below (manually added
	// packages resolve and install; manually removed ones drop).
	if _, err := gateTargetProfileWithRebases(settings, nil, rebases); err != nil {
		return err
	}
	newSettings := config.CloneSettings(settings)
	// Phase 2 + qualified specs: profiles update applies the
	// declaration to the generation; the file is rewritten ONLY by
	// qualification-migration deltas for legacy entries (below) plus
	// legacy == canonicalization. Already-qualified files stay
	// byte-identical. A stored "latest" never reaches here — the P1
	// gate above refuses it.
	newSettings.Enabled = []string{}
	profileDB := store.DatabaseForProfile(db, settings)
	plan := newPackagePlanWithOptions(opts)
	plan.ParallelDownload = true
	// LOCK-P1: profiles update re-resolves the profile's EXISTING
	// closure, so by default it resolves against the lock snapshot
	// of the current generation (identity-verified at load; mismatch
	// is a hard error). --refresh (ForceRefresh) only skips the lock
	// preload (and bypasses the disk index cache via cacheOptions):
	// roots still resolve at their EXACT stored concrete versions,
	// now against the live index. Newest-bumping remains env update.
	// A missing snapshot falls back to the live index with a
	// warning; a pre-P2 generation (no Channels) resolves live with
	// no warning.
	if !opts.ForceRefresh {
		if err := applyLockedGeneration(paths, settings, opts, plan, rebases); err != nil {
			return err
		}
	}
	for _, spec := range settings.Enabled {
		entryChannel, packageName, oldVersion, qualified, err := gversion.ParseStoredSpec(spec)
		if err != nil {
			return err
		}
		preferredRepo := ""
		rebasedFrom := ""
		if qualified {
			// Qualified entries resolve ONLY via their channel.
			preferredRepo = entryChannel
			if newName, rebound := rebases[entryChannel]; rebound {
				rebasedFrom = entryChannel
				preferredRepo = newName
			}
		} else if installed, exists := profileDB.Packages[gversion.NormalizePackageName(packageName)]; exists {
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
		if err := config.SetEnabledPackageQualified(&newSettings, packageName, resolvedVersion, repo); err != nil {
			return err
		}
		if !qualified {
			// Qualification migration (profiles update ONLY): rewrite
			// the legacy entry to the qualified canonical form using
			// the channel actually resolved from (version unchanged —
			// profiles update resolves exact stored versions). The
			// delta rides the same journaled commit as the generation
			// seal, so file and generation move atomically.
			plan.DeclarationDeltas = append(plan.DeclarationDeltas, profileDeclarationDelta{Name: packageName, Version: resolvedVersion, Channel: repo})
			if !opts.DryRun {
				config.ReportWarning(fmt.Sprintf("qualified legacy entry %s to %s", spec, gversion.FormatQualifiedPackageVersion(repo, packageName, resolvedVersion)))
			}
		} else if rebasedFrom != "" {
			// Channel-rename rebind (profiles update ONLY), the
			// same journaled declaration-delta mechanics as the
			// qualification migration above: rewrite the entry to
			// the new channel name in the same commit that seals
			// the new generation, and warn once per rebound entry.
			plan.DeclarationDeltas = append(plan.DeclarationDeltas, profileDeclarationDelta{Name: packageName, Version: resolvedVersion, Channel: repo})
			if !opts.DryRun {
				config.ReportWarning(fmt.Sprintf("rebased entry %s: channel %s was renamed to %s (same URL in lock snapshot); declaration rewritten to %s", spec, rebasedFrom, repo, gversion.FormatQualifiedPackageVersion(repo, packageName, resolvedVersion)))
			}
		}
	}
	if opts.NoDeps {
		// Lane F2 (spec 02 §A): profiles update --no-deps resolves the
		// named (enabled) packages only, with no dependency pull-in.
		// Dependency closure was skipped during resolution, so retain
		// the previously installed closure entries instead of dropping
		// them from the profile; commit validation forgives only
		// new/changed requirers for --no-deps plans (M-1, see
		// commitPackagePlan).
		for key, pkg := range profileDB.Packages {
			if _, ok := plan.Resolved[key]; !ok {
				plan.Resolved[key] = pkg
			}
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
		// PROFILE-P3: dry-run reports destination collisions that the
		// real commit would refuse (no writes by construction).
		return validatePlanLinkCollisions(paths, db, plan, settings, newSettings)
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
