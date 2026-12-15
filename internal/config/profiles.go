package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	"github.com/oversonv/snowman/internal/transaction"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

// CommitPlan carries the already-resolved package closure to the caller's
// transaction committer (which lives in the root package for now).
type CommitPlan struct {
	Resolved           map[string]domain.InstalledPackage
	Frozen             map[string]string
	ActivateGeneration string
}

// CommitFunc applies a prepared profile plan transactionally.
type CommitFunc func(paths platform.AppPaths, db domain.Database, plan CommitPlan, oldSettings, newSettings, oldActive, newActive domain.Settings, switchLoaded bool) error

// PlanChangesFunc reports the package changes implied by a resolved closure.
type PlanChangesFunc func(paths platform.AppPaths, current, resolved map[string]domain.InstalledPackage) []domain.PackageTransactionItem

func InstallProfile(paths platform.AppPaths, name string) error {
	if err := EnsureConfiguration(paths); err != nil {
		return err
	}
	filename, err := ProfileFilename(name)
	if err != nil {
		return err
	}
	path, err := ProfilePath(paths, filename)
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
	profileChange, err := transaction.CaptureFileChange(path, []byte(settingsformat.EncodeProfileTOML(nil)), 0o644, false)
	if err != nil {
		return err
	}
	manifestChange, err := GenerationManifestChange(paths, generation)
	if err != nil {
		return err
	}
	pointerChange, err := GenerationPointerChange(paths, filename, generation.ID)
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
	if err := transaction.Apply(paths, journal, newDB, JournalHooks()); err != nil {
		return apperrors.Wrap("transaction_failed", "create profile", err)
	}
	return nil
}

// UseProfile changes which saved profile is active without resolving newer
// repository versions. The selected profile's pinned closure stays unchanged.
func UseProfile(paths platform.AppPaths, name string, commit CommitFunc) error {
	if commit == nil {
		return apperrors.New("invalid_config", "profile commit hook is unavailable")
	}
	if err := EnsureConfiguration(paths); err != nil {
		return err
	}
	target, err := LoadNamedSettings(paths, name)
	if err != nil {
		return err
	}
	active, err := LoadSettings(paths)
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
	plan := CommitPlan{Resolved: store.PackagesForProfile(db, target.ProfileName)}
	return commit(paths, db, plan, target, target, active, target, true)
}

func SetDefaultProfile(paths platform.AppPaths, name string) error {
	if err := EnsureConfiguration(paths); err != nil {
		return err
	}
	target, err := LoadNamedSettings(paths, name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(target.ProfilePath); err != nil {
		return apperrors.New("profile_not_found", name)
	}
	filename := target.ProfileName
	if err := platform.AtomicWriteFile(paths.ProfilesLock, []byte(filename+"\n"), 0o600); err != nil {
		return apperrors.Wrap("io_error", "set default profile", err)
	}
	return nil
}

func ListProfilesWithOptions(paths platform.AppPaths, readOnly bool) ([]string, string, string, error) {
	if !readOnly {
		if err := EnsureConfiguration(paths); err != nil {
			return nil, "", "", err
		}
	}
	filenames, err := ListProfileFilenames(paths)
	if os.IsNotExist(err) && readOnly {
		filenames, err = []string{}, nil
	}
	if err != nil {
		return nil, "", "", apperrors.New("io_error", err.Error())
	}
	if readOnly {
		defaultProfile, exists, err := ReadOptionalProfileLock(paths)
		if err != nil {
			return nil, "", "", err
		}
		if !exists {
			defaultProfile = ""
		}
		currentProfile := ""
		if _, err := os.Lstat(paths.CurrentProfile); err == nil {
			currentProfile, err = ReadCurrentProfile(paths)
			if err != nil {
				return nil, "", "", err
			}
		} else if !os.IsNotExist(err) {
			return nil, "", "", apperrors.New("io_error", err.Error())
		}
		return filenames, defaultProfile, currentProfile, nil
	}
	defaultProfile, err := ReadProfileLock(paths)
	if err != nil {
		return nil, "", "", err
	}
	currentProfile, err := ReadCurrentProfile(paths)
	if err != nil {
		return nil, "", "", err
	}
	return filenames, defaultProfile, currentProfile, nil
}

func ListProfileGenerations(paths platform.AppPaths, name string) ([]domain.ProfileGeneration, string, error) {
	filename, err := ProfileFilename(name)
	if err != nil {
		return nil, "", err
	}
	profileFile, err := ProfilePath(paths, filename)
	if err != nil {
		return nil, "", err
	}
	profileInfo, err := os.Lstat(profileFile)
	if os.IsNotExist(err) {
		return nil, "", apperrors.New("profile_not_found", name)
	}
	if err != nil {
		return nil, "", apperrors.Wrap("io_error", "inspect profile", err)
	}
	if !profileInfo.Mode().IsRegular() {
		return nil, "", apperrors.New("invalid_config", "profile must be a regular file")
	}
	dir, err := profilefiles.Directory(paths.Profiles, filename)
	if err != nil {
		return nil, "", err
	}
	current, err := profilefiles.ReadCurrent(paths.Profiles, filename)
	if err != nil {
		return nil, "", err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return []domain.ProfileGeneration{}, current, nil
	}
	if err != nil {
		return nil, "", apperrors.Wrap("io_error", "list profile generations", err)
	}
	generations := make([]domain.ProfileGeneration, 0, len(entries))
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			return nil, "", apperrors.New("invalid_database", "generation directory contains an unsupported entry")
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil, "", apperrors.New("invalid_database", "generation directory contains a non-regular manifest")
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		manifestPath, err := profilefiles.ManifestPath(paths.Profiles, filename, id)
		if err != nil {
			return nil, "", err
		}
		generation, err := profilefiles.ReadManifest(manifestPath, filename, id)
		if err != nil {
			return nil, "", err
		}
		generations = append(generations, generation)
	}
	if current != "" {
		found := false
		for _, generation := range generations {
			if generation.ID == current {
				found = true
				break
			}
		}
		if !found {
			return nil, "", apperrors.New("invalid_database", "current generation pointer references a missing manifest")
		}
	}
	sort.Slice(generations, func(i, j int) bool {
		if generations[i].CreatedAt.Equal(generations[j].CreatedAt) {
			return generations[i].ID < generations[j].ID
		}
		return generations[i].CreatedAt.Before(generations[j].CreatedAt)
	})
	return generations, current, nil
}

// GenerationSelectorEmptyMode selects what an empty generation selector
// means. The two callers genuinely differ: `profiles show` with no selector
// shows the current generation, while `profiles rollback` with no selector
// rolls back to the previous generation.
type GenerationSelectorEmptyMode int

const (
	// GenerationSelectorCurrent resolves an empty selector to the current
	// generation (used by `profiles show`).
	GenerationSelectorCurrent GenerationSelectorEmptyMode = iota
	// GenerationSelectorPrevious resolves an empty selector to the
	// generation immediately before the current one (used by rollback).
	GenerationSelectorPrevious
)

// ResolveGenerationSelector resolves a selector against the chronological
// generation list. An empty selector follows emptyMode; a canonical positive
// number is a 1-based chronological index (non-canonical forms such as "0",
// "01" or "+1" fall through to exact-ID matching); anything else must be an
// exact generation ID.
func ResolveGenerationSelector(generations []domain.ProfileGeneration, current, selector string, emptyMode GenerationSelectorEmptyMode) (domain.ProfileGeneration, error) {
	if selector == "" {
		switch emptyMode {
		case GenerationSelectorCurrent:
			if current != "" {
				for _, generation := range generations {
					if generation.ID == current {
						return generation, nil
					}
				}
			}
		case GenerationSelectorPrevious:
			for i, generation := range generations {
				if generation.ID == current {
					if i == 0 {
						return domain.ProfileGeneration{}, apperrors.New("invalid_config", "no older generation available for rollback")
					}
					return generations[i-1], nil
				}
			}
		default:
			return domain.ProfileGeneration{}, apperrors.New("invalid_config", "unknown generation selector mode")
		}
		return domain.ProfileGeneration{}, apperrors.New("invalid_database", "current profile generation is missing")
	}
	if number, err := strconv.Atoi(selector); err == nil && number > 0 && strconv.Itoa(number) == selector {
		if number > len(generations) {
			return domain.ProfileGeneration{}, apperrors.New("profile_not_found", "generation "+selector)
		}
		return generations[number-1], nil
	}
	for _, generation := range generations {
		if generation.ID == selector {
			return generation, nil
		}
	}
	return domain.ProfileGeneration{}, apperrors.New("profile_not_found", "generation "+selector)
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
	if err := EnsureConfiguration(paths); err != nil {
		return 0, err
	}
	generations, current, err := ListProfileGenerations(paths, name)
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
	filename, err := ProfileFilename(name)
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
	if err := transaction.Apply(paths, journal, db, JournalHooks()); err != nil {
		return 0, apperrors.Wrap("transaction_failed", "prune profile history", err)
	}
	if err := removeEmptyDirectories(launcherGenDirs, launchersDir); err != nil {
		return manifestCount, err
	}
	return manifestCount, nil
}

func RollbackProfileWithPlan(paths platform.AppPaths, name, id string, onPlan func([]domain.PackageTransactionItem), commit CommitFunc, planChanges PlanChangesFunc) error {
	if commit == nil {
		return apperrors.New("invalid_config", "profile commit hook is unavailable")
	}
	if err := EnsureConfiguration(paths); err != nil {
		return err
	}
	filename, err := ProfileFilename(name)
	if err != nil {
		return err
	}
	gens, currentID, listErr := ListProfileGenerations(paths, name)
	if listErr != nil {
		return listErr
	}
	resolved, err := ResolveGenerationSelector(gens, currentID, id, GenerationSelectorPrevious)
	if err != nil {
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
	settings, err := LoadNamedSettings(paths, name)
	if err != nil {
		return err
	}
	active, err := LoadSettings(paths)
	if err != nil {
		return err
	}
	plan := CommitPlan{Resolved: make(map[string]domain.InstalledPackage, len(generation.Closure)), Frozen: generation.Frozen, ActivateGeneration: generation.ID}
	for name, artifactID := range generation.Closure {
		pkg, exists := db.Artifacts[artifactID]
		if !exists {
			return apperrors.New("invalid_database", "generation references a missing Store artifact: "+artifactID)
		}
		plan.Resolved[pkgversion.NormalizePackageName(name)] = pkg
	}
	newSettings := CloneSettings(settings)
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
			reportWarning(fmt.Sprintf("legacy enabled entry %q migrated to %q; update the profile file to the name#version form", spec, canonical))
		}
		enabled = append(enabled, canonical)
	}
	newSettings.Enabled = enabled
	newActive := active
	if active.ProfileName == filename {
		newActive = CloneSettings(newSettings)
	}
	if onPlan != nil {
		if planChanges == nil {
			return apperrors.New("invalid_config", "profile plan changes hook is unavailable")
		}
		current := store.PackagesForProfile(db, filename)
		changes := planChanges(paths, current, plan.Resolved)
		for key, pkg := range current {
			if _, retained := plan.Resolved[key]; !retained {
				changes = append(changes, domain.PackageTransactionItem{Package: pkg, Action: "Remove"})
			}
		}
		onPlan(changes)
	}
	return commit(paths, db, plan, settings, newSettings, active, newActive, false)
}

func RemoveProfile(paths platform.AppPaths, name string) error {
	if err := EnsureConfiguration(paths); err != nil {
		return err
	}
	filename, err := ProfileFilename(name)
	if err != nil {
		return err
	}
	path, err := ProfilePath(paths, filename)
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
	profiles, err := ListProfileFilenames(paths)
	if err != nil {
		return apperrors.New("io_error", err.Error())
	}
	remaining := make([]string, 0, len(profiles)-1)
	for _, candidate := range profiles {
		if candidate != filename {
			remaining = append(remaining, candidate)
		}
	}
	defaultProfile, err := ReadProfileLock(paths)
	if err != nil {
		return err
	}
	currentProfile, err := ReadCurrentProfile(paths)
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
	active, err := LoadProfileSettings(paths, currentProfile)
	if err != nil {
		return err
	}
	var next domain.Settings
	if newCurrent != "" {
		next, err = LoadProfileSettings(paths, newCurrent)
		if err != nil {
			return err
		}
	} else {
		channels, _, channelErr := ReadChannels(paths.Channels)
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
	links, err := BuildLinkChanges(paths, db, newDB, active, next)
	if err != nil {
		return err
	}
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
	if err := transaction.Apply(paths, journal, newDB, JournalHooks()); err != nil {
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
	for _, dir := range []string{launchersDir, generationDir, filepath.Dir(generationDir)} {
		if err := removeEmptyDirectory(dir, true); err != nil {
			return apperrors.Wrap("io_error", "remove empty profile directory", err)
		}
	}
	platform.SyncDirectory(paths.Profiles)
	return nil
}
