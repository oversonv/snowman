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
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

// Profile lifecycle orchestration (ARCH-01/ARCH-11): install/use/prune/
// rollback/remove and their generation-retention helpers live in app,
// which owns the package planner/commit machinery. config retains
// settings/profile-file IO, generation listing/selection, journal
// format hooks and link builders.

func InstallProfile(paths platform.AppPaths, name string) error {
	if err := config.EnsureConfiguration(paths); err != nil {
		return err
	}
	filename, err := config.ProfileFilename(name)
	if err != nil {
		return err
	}
	path, err := config.ProfilePath(paths, filename)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return apperrors.New("profile_exists", name)
	} else if !os.IsNotExist(err) {
		return apperrors.Wrap("io_error", "inspect profile path", err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		return err
	}
	newDB := store.CloneDatabase(db)
	newDB.ProfileClosures[filename] = map[string]string{}
	newDB.ProfileFrozen[filename] = map[string]string{}
	settings := domain.Settings{Enabled: []string{}, ProfileName: filename, ProfilePath: path}
	generation, err := profilefiles.NewGeneration(settings.Enabled, newDB.ProfileClosures[filename], newDB.ProfileFrozen[filename], filename)
	if err != nil {
		return err
	}
	// DERIVED-DB M-1: seal the current global freeze registry like
	// every other post-change generation.
	generation, err = profilefiles.WithFrozenGlobal(generation, newDB.FrozenPackages)
	if err != nil {
		return err
	}
	seq, err := profilefiles.NextSeq(paths.Profiles, filename)
	if err != nil {
		return err
	}
	generation.Seq = seq
	profileChange, err := transaction.CaptureFileChange(path, []byte(settingsformat.EncodeProfileTOML(nil)), 0o644, false)
	if err != nil {
		return err
	}
	manifestChange, err := config.GenerationManifestChange(paths, generation)
	if err != nil {
		return err
	}
	pointerChange, err := config.GenerationPointerChange(paths, filename, generation.ID)
	if err != nil {
		return err
	}
	if err := platform.EnsureDirectory(paths.Staging, 0o755); err != nil {
		return apperrors.Wrap("io_error", "prepare profile creation transaction", err)
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-profile-create-")
	if err != nil {
		return apperrors.Wrap("io_error", "prepare profile creation transaction", err)
	}
	existed, backup, err := transaction.DatabaseBackup(paths.Database)
	if err != nil {
		_ = os.RemoveAll(stageRoot)
		return apperrors.Wrap("io_error", "save profile creation recovery data", err)
	}
	journal := transaction.Journal{StageRoot: stageRoot, DatabaseExisted: existed, DatabaseBackup: backup, Files: []transaction.FileChange{profileChange, manifestChange, pointerChange}}
	if err := transaction.Apply(paths, journal, newDB, config.JournalHooks()); err != nil {
		return apperrors.Wrap("transaction_failed", "create profile", err)
	}
	// ENV-ROOTS: env roots are per-profile and lazy — created here at
	// profile creation (empty; links arrive on first commit) and never
	// through the global catalog list. CloneProfileDeclaration does not
	// create one: a clone is declaration-only until its first commit.
	if envBin, envErr := profilefiles.EnvBinPath(paths.Profiles, filename); envErr == nil {
		if err := platform.EnsureDirectory(envBin, 0o755); err != nil {
			return apperrors.Wrap("io_error", "create profile env root", err)
		}
	}
	return nil
}

// UseProfile changes which saved profile is active without resolving newer
// repository versions. The selected profile's pinned closure stays unchanged.
func UseProfile(paths platform.AppPaths, name string) error {
	// Orphaned generations (generations dir present, declaration
	// gone) are listed by `profiles list` but are not selectable:
	// refuse naming the missing declaration file rather than the
	// generic missing-profile error. Missing profiles without a
	// generations dir keep the loader's existing error below.
	if orphan, orphanErr := config.IsOrphanGenerationProfile(paths, name); orphanErr != nil {
		return orphanErr
	} else if orphan {
		filename, _ := config.ProfileFilename(name)
		return apperrors.New("profile_not_found", filepath.Join(paths.Profiles, filename)+": profile declaration file is missing (only orphaned generations remain); restore the profile file to use this profile")
	}
	if err := config.EnsureConfiguration(paths); err != nil {
		return err
	}
	target, err := config.LoadNamedSettings(paths, name)
	if err != nil {
		return err
	}
	active, err := config.LoadSettings(paths)
	if err != nil {
		return err
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		return err
	}
	if err := store.EnsureProfileClosure(paths, &db, target); err != nil {
		return err
	}
	plan := NewPackagePlan()
	plan.Resolved = store.PackagesForProfile(db, target.ProfileName)
	return commitPackagePlan(paths, db, plan, target, target, active, target, true)
}

// retainedGenerationIDs computes the generations kept by a prune: the
// current generation is always retained, then newest first up to keep
// generations in total. Note current counts toward keep even when empty,
// matching PruneProfileGenerations' long-standing behavior.
func retainedGenerationIDs(generations []domain.ProfileGeneration, current string, keep int) map[string]bool {
	retain := map[string]bool{current: true}
	for i := len(generations) - 1; i >= 0 && len(retain) < keep; i-- {
		retain[generations[i].ID] = true
	}
	return retain
}

// CountPrunableGenerations reports how many generations a prune with the
// given keep count would remove, without mutating anything. It shares the
// retention rule with PruneProfileGenerations so dry-run counts cannot drift
// from real prune behavior. Callers must pass keep >= 1 (enforced by
// PruneProfileGenerations and the CLI argument validation).
func CountPrunableGenerations(generations []domain.ProfileGeneration, current string, keep int) int {
	retain := retainedGenerationIDs(generations, current, keep)
	count := 0
	for _, generation := range generations {
		if !retain[generation.ID] {
			count++
		}
	}
	return count
}

// launcherCleanupChanges enumerates profiles/<name>/launchers/<generation>/<cmd>
// launcher scripts for journaled deletion. When retain is non-nil, generations
// in retain are left untouched (prune); when nil, every generation is included
// (profile removal). Only real directories and regular files are accepted:
// symlinked directories/files or other entry kinds are rejected rather than
// followed, mirroring the strict checks on the generations directory. The
// returned generation dirs (and launchersDir) are for empty-directory removal
// after the transaction commits; file contents themselves are deleted inside
// the transaction as mode-0o755 FileChanges (kind "launcher"), so a rollback
// or crash recovery restores them exactly like generation manifests.
// Launchers are deterministically regenerated from a generation's closure on
// activation/rollback (profileLauncherChanges in internal/app), so deleting
// launchers of pruned generations cannot strand a retained generation.
func launcherCleanupChanges(paths platform.AppPaths, filename string, retain map[string]bool) ([]transaction.FileChange, []string, string, error) {
	profileDir := filepath.Join(paths.Profiles, strings.TrimSuffix(filename, ".toml"))
	launchersDir := filepath.Join(profileDir, "launchers")
	info, err := os.Lstat(launchersDir)
	if os.IsNotExist(err) {
		return nil, nil, launchersDir, nil
	}
	if err != nil {
		return nil, nil, "", apperrors.Wrap("io_error", "inspect profile launchers", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, "", apperrors.New("invalid_database", "profile launchers path must be a real directory")
	}
	genEntries, err := os.ReadDir(launchersDir)
	if err != nil {
		return nil, nil, "", apperrors.Wrap("io_error", "list profile launchers", err)
	}
	changes := []transaction.FileChange{}
	genDirs := []string{}
	for _, genEntry := range genEntries {
		genID := genEntry.Name()
		if retain != nil && retain[genID] {
			continue
		}
		if !profilefiles.ValidID(genID) {
			return nil, nil, "", apperrors.New("invalid_database", "profile launchers directory contains an unsupported entry")
		}
		genDir := filepath.Join(launchersDir, genID)
		genInfo, err := os.Lstat(genDir)
		if err != nil {
			return nil, nil, "", apperrors.Wrap("io_error", "inspect profile launcher generation", err)
		}
		if !genInfo.IsDir() || genInfo.Mode()&os.ModeSymlink != 0 {
			return nil, nil, "", apperrors.New("invalid_database", "profile launcher generation must be a real directory")
		}
		fileEntries, err := os.ReadDir(genDir)
		if err != nil {
			return nil, nil, "", apperrors.Wrap("io_error", "list profile launcher generation", err)
		}
		for _, fileEntry := range fileEntries {
			path, err := profilefiles.LauncherPath(paths.Profiles, filename, genID, fileEntry.Name())
			if err != nil {
				return nil, nil, "", apperrors.New("invalid_database", "profile launchers directory contains an unsupported entry")
			}
			fileInfo, err := os.Lstat(path)
			if err != nil {
				return nil, nil, "", apperrors.Wrap("io_error", "inspect profile launcher", err)
			}
			if !fileInfo.Mode().IsRegular() {
				return nil, nil, "", apperrors.New("invalid_database", "profile launcher must be a regular file")
			}
			change, err := transaction.CaptureFileChange(path, nil, 0o755, true)
			if err != nil {
				return nil, nil, "", apperrors.Wrap("io_error", "prepare profile launcher cleanup", err)
			}
			changes = append(changes, change)
		}
		genDirs = append(genDirs, genDir)
	}
	return changes, genDirs, launchersDir, nil
}

// removeEmptyDirectory removes dir only when it is an empty real directory.
// Missing directories are success. When strict is false, a non-empty
// directory is also success (e.g. the launchers parent of retained
// generations); when strict is true it is an error, since callers have
// already journaled deletion of every expected entry.
func removeEmptyDirectory(dir string, strict bool) error {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		if strict {
			return apperrors.New("invalid_database", "profile directory cleanup expected a real directory: "+dir)
		}
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		if strict {
			return apperrors.New("invalid_database", "profile directory is not empty after cleanup: "+dir)
		}
		return nil
	}
	return os.Remove(dir)
}

func removeEmptyDirectories(dirs []string, launchersDir string) error {
	for _, dir := range dirs {
		if err := removeEmptyDirectory(dir, true); err != nil {
			return apperrors.Wrap("io_error", "remove empty profile launcher directory", err)
		}
	}
	if launchersDir != "" {
		if err := removeEmptyDirectory(launchersDir, false); err != nil {
			return apperrors.Wrap("io_error", "remove empty profile launchers directory", err)
		}
	}
	return nil
}

// PruneProfileGenerations removes old history manifests but always retains the
// current generation. Store artifacts are collected separately by `store gc`.
func PruneProfileGenerations(paths platform.AppPaths, name string, keep int) (int, error) {
	if keep < 1 {
		return 0, apperrors.New("invalid_config", "generation retention count must be at least one")
	}
	if err := config.EnsureConfiguration(paths); err != nil {
		return 0, err
	}
	generations, current, err := config.ListProfileGenerations(paths, name)
	if err != nil {
		return 0, err
	}
	retain := retainedGenerationIDs(generations, current, keep)
	changes := []transaction.FileChange{}
	manifestCount := 0
	for _, generation := range generations {
		if retain[generation.ID] {
			continue
		}
		path, err := profilefiles.ManifestPath(paths.Profiles, generation.Profile, generation.ID)
		if err != nil {
			return 0, err
		}
		change, err := transaction.CaptureFileChange(path, nil, 0o644, true)
		if err != nil {
			return 0, apperrors.Wrap("io_error", "prepare profile history cleanup", err)
		}
		changes = append(changes, change)
		manifestCount++
	}
	// Launcher scripts follow the same retention as their generation
	// manifests, in the same transaction. Enumerating by directory (not by
	// the pruned-generation list) also reclaims orphan launcher dirs left
	// by manifests pruned before this cleanup existed. The returned count
	// stays the number of pruned generations, as before.
	filename, err := config.ProfileFilename(name)
	if err != nil {
		return 0, err
	}
	launcherChanges, launcherGenDirs, launchersDir, err := launcherCleanupChanges(paths, filename, retain)
	if err != nil {
		return 0, err
	}
	changes = append(changes, launcherChanges...)
	if len(changes) == 0 {
		// Nothing journaled: only empty launcher dirs can remain.
		if err := removeEmptyDirectories(launcherGenDirs, launchersDir); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if err := platform.EnsureDirectory(paths.Staging, 0o755); err != nil {
		return 0, err
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-profile-prune-")
	if err != nil {
		return 0, apperrors.Wrap("io_error", "prepare profile history cleanup", err)
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		_ = os.RemoveAll(stageRoot)
		return 0, err
	}
	existed, backup, err := transaction.DatabaseBackup(paths.Database)
	if err != nil {
		_ = os.RemoveAll(stageRoot)
		return 0, err
	}
	journal := transaction.Journal{StageRoot: stageRoot, DatabaseExisted: existed, DatabaseBackup: backup, Files: changes}
	if err := transaction.Apply(paths, journal, db, config.JournalHooks()); err != nil {
		return 0, apperrors.Wrap("transaction_failed", "prune profile history", err)
	}
	if err := removeEmptyDirectories(launcherGenDirs, launchersDir); err != nil {
		return manifestCount, err
	}
	return manifestCount, nil
}

func RollbackProfileWithPlan(paths platform.AppPaths, name, id string, onPlan func([]domain.PackageTransactionItem)) error {
	if err := config.EnsureConfiguration(paths); err != nil {
		return err
	}
	filename, err := config.ProfileFilename(name)
	if err != nil {
		return err
	}
	gens, currentID, listErr := config.ListProfileGenerations(paths, name)
	if listErr != nil {
		return listErr
	}
	resolved, err := config.ResolveGenerationSelector(gens, currentID, id, config.GenerationSelectorPrevious)
	if err != nil {
		if profilefiles.ValidID(id) {
			manifestPath, pathErr := profilefiles.ManifestPath(paths.Profiles, filename, id)
			if pathErr == nil {
				if _, statErr := os.Lstat(manifestPath); statErr == nil {
					if _, manifestErr := profilefiles.ReadManifest(manifestPath, filename, id); manifestErr != nil {
						return apperrors.Wrap("invalid_database", "profile generation "+id+" is corrupt", manifestErr)
					}
				}
			}
		}
		return err
	}
	id = resolved.ID
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, filename, id)
	if err != nil {
		return err
	}
	generation, err := profilefiles.ReadManifest(manifestPath, filename, id)
	if err != nil {
		return err
	}
	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		return err
	}
	if err := store.ValidateProfileGeneration(paths, generation, db); err != nil {
		return err
	}
	settings, err := config.LoadNamedSettings(paths, name)
	if err != nil {
		return err
	}
	active, err := config.LoadSettings(paths)
	if err != nil {
		return err
	}
	plan := NewPackagePlan()
	plan.Frozen = generation.Frozen
	plan.ActivateGeneration = generation.ID
	plan.Resolved = make(map[string]domain.InstalledPackage, len(generation.Closure))
	for name, artifactID := range generation.Closure {
		pkg, exists := db.Artifacts[artifactID]
		if !exists {
			// LOCK-P1: rollback never re-resolves against the live
			// index. Name the generation, the locked channels, and
			// the missing artifact so the refusal is actionable
			// (restore the artifact or roll to another generation).
			locked := make([]string, 0, len(generation.Channels))
			for _, ch := range generation.Channels {
				short := ch.IndexIdentity
				if len(short) > 12 {
					short = short[:12]
				}
				locked = append(locked, ch.Name+"="+short)
			}
			detail := fmt.Sprintf("generation %s references a missing Store artifact %s for package %s", generation.ID, artifactID, name)
			if len(locked) > 0 {
				detail += fmt.Sprintf(" (locked channels: %s)", strings.Join(locked, ", "))
			}
			detail += "; rollback refuses to re-resolve against the live index"
			return apperrors.New("invalid_database", detail)
		}
		plan.Resolved[pkgversion.NormalizePackageName(name)] = pkg
	}
	newSettings := config.CloneSettings(settings)
	// LEG-03 ingest point: canonicalize the sealed generation's enabled
	// specs in memory before they seed newSettings (and, via the clone
	// below, newActive). A pre-1.0.1 generation may carry name==version
	// entries; the strict stored parser used downstream (e.g.
	// transaction.PackageLinkMap on newActive) would reject them, while
	// the commit-time NormalizeSettings normalization only reaches
	// newSettings. The sealed manifest itself is never rewritten —
	// canonicalization touches only this in-memory copy, so its digest
	// and bytes are unaffected. Entries that are already canonical pass
	// through unflagged; malformed entries error exactly as
	// NormalizeSettings reports them. Duplicates that collapse after
	// canonicalization are left as-is for NormalizeSettings' existing
	// downstream dedupe (newer version wins); no new dedupe here. The
	// commit-time NormalizeSettings remains as a backstop and sees
	// #-only entries, so it does not warn a second time.
	enabled := make([]string, 0, len(generation.Enabled))
	for _, spec := range generation.Enabled {
		canonical, migrated, err := pkgversion.CanonicalizeStoredSpec(spec)
		if err != nil {
			return apperrors.New("invalid_config", "enabled entry must be name#version: "+spec)
		}
		if migrated {
			config.ReportWarning(fmt.Sprintf("legacy enabled entry %q migrated to %q; update the profile file to the name#version form", spec, canonical))
		}
		enabled = append(enabled, canonical)
	}
	// Phase 2 exception: rollback's explicit purpose is restoring
	// the sealed generation, declaration included — existing
	// rollback tests pin the file returning to generation.Enabled.
	// It is the ONLY wholesale declaration replacement
	// (plan.DeclarationReplacement); newSettings.Enabled stays the
	// internal canonical copy for link computation.
	plan.DeclarationReplacement = append([]string(nil), enabled...)
	plan.HasDeclarationReplacement = true
	newSettings.Enabled = enabled
	newActive := active
	if active.ProfileName == filename {
		newActive = config.CloneSettings(newSettings)
	}
	if onPlan != nil {
		current := store.PackagesForProfile(db, filename)
		changes := packagePlanChanges(paths, current, plan)
		for key, pkg := range current {
			if _, retained := plan.Resolved[key]; !retained {
				changes = append(changes, domain.PackageTransactionItem{Package: pkg, Action: "Remove"})
			}
		}
		onPlan(changes)
	}
	return commitPackagePlan(paths, db, plan, settings, newSettings, active, newActive, false)
}

func RemoveProfile(paths platform.AppPaths, name string) error {
	if err := config.EnsureConfiguration(paths); err != nil {
		return err
	}
	filename, err := config.ProfileFilename(name)
	if err != nil {
		return err
	}
	path, err := config.ProfilePath(paths, filename)
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return apperrors.New("profile_not_found", name)
	}
	if err != nil {
		return apperrors.New("io_error", err.Error())
	}
	if !info.Mode().IsRegular() {
		return apperrors.New("invalid_config", "profile is not a regular file")
	}
	profiles, err := config.ListProfileFilenames(paths)
	if err != nil {
		return apperrors.New("io_error", err.Error())
	}
	remaining := make([]string, 0, len(profiles)-1)
	for _, candidate := range profiles {
		if candidate != filename {
			remaining = append(remaining, candidate)
		}
	}
	defaultProfile, err := config.ReadProfileLock(paths)
	if err != nil {
		return err
	}
	currentProfile, err := config.ReadCurrentProfile(paths)
	if err != nil {
		return err
	}
	newDefault := defaultProfile
	if defaultProfile == filename {
		newDefault = ""
		if len(remaining) > 0 {
			// remaining preserves ListProfileFilenames' sorted order.
			newDefault = remaining[0]
		}
	}
	newCurrent := currentProfile
	if currentProfile == filename {
		newCurrent = newDefault
		if newCurrent == "" && len(remaining) > 0 {
			newCurrent = remaining[0]
		}
	}

	db, err := store.LoadDatabase(paths.Database)
	if err != nil {
		return err
	}
	active, err := config.LoadProfileSettings(paths, currentProfile)
	if err != nil {
		return err
	}
	var next domain.Settings
	if newCurrent != "" {
		next, err = config.LoadProfileSettings(paths, newCurrent)
		if err != nil {
			return err
		}
	} else {
		channels, _, channelErr := config.ReadChannels(paths.Channels)
		if channelErr != nil {
			return channelErr
		}
		next = domain.Settings{Channels: channels, Enabled: []string{}}
	}
	if currentProfile == filename && next.ProfileName != "" {
		if err := store.EnsureProfileClosure(paths, &db, next); err != nil {
			return err
		}
	}

	newDB := store.CloneDatabase(db)
	delete(newDB.ProfileClosures, filename)
	delete(newDB.ProfileFrozen, filename)
	farmActive, farmNext := active, next
	if next.ProfileName != "" && next.ProfileName != filename && active.ProfileName != next.ProfileName {
		farmActive = generationEffectiveSettingsForced(paths, active)
		farmNext = generationEffectiveSettingsForced(paths, next)
	}
	links, err := config.BuildLinkChanges(paths, db, newDB, farmActive, farmNext)
	if err != nil {
		return err
	}
	// ENV-ROOTS M-1: removing the active profile flips the farm to
	// `next`; materialize next's env root from its sealed generation
	// in this journal, ordered before the farm flip (prepended below
	// after the removed profile's own env deletions are collected).
	var destEnvLinks []transaction.Link
	if next.ProfileName != "" && next.ProfileName != filename {
		dest := generationEffectiveSettingsForced(paths, next)
		destEnvLinks, err = config.BuildEnvMaterializeChanges(paths, newDB, dest)
		if err != nil {
			return err
		}
	}
	// ENV-ROOTS: the removed profile's env-root links are deleted inside
	// the same transaction (Dir-scoped links, journaled rollback), and
	// the env root tree itself is removed after commit below.
	envBin, envErr := profilefiles.EnvBinPath(paths.Profiles, filename)
	if envErr != nil {
		return envErr
	}
	envRoot := filepath.Dir(envBin)
	if entries, readErr := os.ReadDir(envBin); readErr == nil {
		for _, entry := range entries {
			path := filepath.Join(envBin, entry.Name())
			info, statErr := os.Lstat(path)
			if statErr != nil {
				return apperrors.Wrap("io_error", "inspect profile env link", statErr)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				return apperrors.New("invalid_database", "profile env bin contains a non-link entry: "+entry.Name())
			}
			target, statErr := os.Readlink(path)
			if statErr != nil {
				return apperrors.Wrap("io_error", "read profile env link", statErr)
			}
			links = append(links, transaction.Link{Name: entry.Name(), OldTarget: target, NewTarget: "", Dir: envBin})
		}
	} else if !os.IsNotExist(readErr) {
		return apperrors.Wrap("io_error", "list profile env bin", readErr)
	}
	// Destination env materialization first (before the farm flip in
	// `links`), then the farm links, then the removed profile's env
	// deletions collected above.
	links = append(destEnvLinks, links...)
	if err := platform.EnsureDirectory(paths.Staging, 0o755); err != nil {
		return apperrors.Wrap("io_error", "prepare profile removal transaction", err)
	}
	stageRoot, err := os.MkdirTemp(paths.Staging, "txn-profile-remove-")
	if err != nil {
		return apperrors.Wrap("io_error", "prepare profile removal transaction", err)
	}
	cleanupStage := func() { _ = os.RemoveAll(stageRoot) }
	files := make([]transaction.FileChange, 0, 5)
	profileChange, err := transaction.CaptureFileChange(path, nil, 0o644, true)
	if err != nil {
		cleanupStage()
		return err
	}
	files = append(files, profileChange)

	generationDir, err := profilefiles.Directory(paths.Profiles, filename)
	if err != nil {
		cleanupStage()
		return err
	}
	if entries, readErr := os.ReadDir(generationDir); readErr == nil {
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".json") {
				cleanupStage()
				return apperrors.New("invalid_database", "profile generation directory contains an unsupported entry")
			}
			change, changeErr := transaction.CaptureFileChange(filepath.Join(generationDir, entry.Name()), nil, 0o644, true)
			if changeErr != nil {
				cleanupStage()
				return changeErr
			}
			files = append(files, change)
		}
	} else if !os.IsNotExist(readErr) {
		cleanupStage()
		return apperrors.Wrap("io_error", "list profile generation files", readErr)
	}
	// All launcher scripts of this profile follow the profile into the same
	// transaction (retain=nil); their (now empty) directories are removed
	// strictly after commit below.
	launcherChanges, launcherGenDirs, launchersDir, launcherErr := launcherCleanupChanges(paths, filename, nil)
	if launcherErr != nil {
		cleanupStage()
		return launcherErr
	}
	files = append(files, launcherChanges...)
	if pointer, pointerErr := profilefiles.PointerPath(paths.Profiles, filename); pointerErr == nil {
		change, changeErr := transaction.CaptureFileChange(pointer, nil, 0o600, true)
		if changeErr != nil {
			cleanupStage()
			return changeErr
		}
		files = append(files, change)
	} else {
		cleanupStage()
		return pointerErr
	}
	if newDefault == "" {
		change, changeErr := transaction.CaptureFileChange(paths.ProfilesLock, nil, 0o600, true)
		if changeErr != nil {
			cleanupStage()
			return changeErr
		}
		files = append(files, change)
	} else {
		change, changeErr := transaction.CaptureFileChange(paths.ProfilesLock, []byte(newDefault+"\n"), 0o600, false)
		if changeErr != nil {
			cleanupStage()
			return changeErr
		}
		files = append(files, change)
	}
	if newCurrent == "" {
		change, changeErr := transaction.CaptureFileChange(paths.CurrentProfile, nil, 0o600, true)
		if changeErr != nil {
			cleanupStage()
			return changeErr
		}
		files = append(files, change)
	} else if currentProfile == filename {
		change, changeErr := transaction.CaptureFileChange(paths.CurrentProfile, []byte(newCurrent+"\n"), 0o600, false)
		if changeErr != nil {
			cleanupStage()
			return changeErr
		}
		files = append(files, change)
	}
	exists, backup, err := transaction.DatabaseBackup(paths.Database)
	if err != nil {
		cleanupStage()
		return apperrors.Wrap("io_error", "save profile removal recovery data", err)
	}
	journal := transaction.Journal{StageRoot: stageRoot, DatabaseExisted: exists, DatabaseBackup: backup, Links: links, Files: files}
	if err := transaction.Apply(paths, journal, newDB, config.JournalHooks()); err != nil {
		return apperrors.Wrap("transaction_failed", "remove profile", err)
	}
	// Propagate directory-cleanup failures instead of silently orphaning
	// the profile tree: every expected entry was journaled above, so each
	// directory must now be empty (or already gone).
	for _, dir := range launcherGenDirs {
		if err := removeEmptyDirectory(dir, true); err != nil {
			return apperrors.Wrap("io_error", "remove empty profile launcher directory", err)
		}
	}
	// Every env link was journaled above; the env root tree (bin dir
	// included) goes now so the strict empty-dir removal below sees only
	// genuinely unexpected leftovers.
	if err := os.RemoveAll(envRoot); err != nil {
		return apperrors.Wrap("io_error", "remove profile env root", err)
	}
	for _, dir := range []string{launchersDir, generationDir, filepath.Dir(generationDir)} {
		if err := removeEmptyDirectory(dir, true); err != nil {
			return apperrors.Wrap("io_error", "remove empty profile directory", err)
		}
	}
	platform.SyncDirectory(paths.Profiles)
	return nil
}
