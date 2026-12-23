package config

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
)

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
			currentProfile, err = ReadCurrentProfileSelection(paths)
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
	currentProfile, err := ReadCurrentProfileSelection(paths)
	if err != nil {
		return nil, "", "", err
	}
	return filenames, defaultProfile, currentProfile, nil
}

// ListOrphanGenerationProfileNames returns bare profile names whose
// generations directory exists (profiles/<name>/generations) but
// whose declaration file (<name>.toml) is gone — orphaned
// generations. Their artifacts stay GC roots (profilefiles'
// referenced-artifact scan covers every generations dir), but the
// profiles are not selectable: `profiles use` refuses naming the
// missing declaration, and rollback remains impossible without the
// declaration file (ListProfileGenerations requires it), because a
// rollback commits a DeclarationReplacement against the profile's
// channels/settings context. Restoring <name>.toml makes the
// profile normal again with its generations intact. A missing
// profiles directory yields an empty list (read-only listing of an
// uninitialized home).
func ListOrphanGenerationProfileNames(paths platform.AppPaths) ([]string, error) {
	entries, err := os.ReadDir(paths.Profiles)
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, apperrors.Wrap("io_error", "list profiles directory", err)
	}
	orphans := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if _, nameErr := profilefiles.Filename(name); nameErr != nil {
			continue
		}
		orphan, orphanErr := IsOrphanGenerationProfile(paths, name)
		if orphanErr != nil {
			return nil, orphanErr
		}
		if orphan {
			orphans = append(orphans, name)
		}
	}
	sort.Strings(orphans)
	return orphans, nil
}

// IsOrphanGenerationProfile reports whether name has a generations
// directory but no declaration file. An invalid profile name is an
// error (same validation as ProfileFilename), not a false.
func IsOrphanGenerationProfile(paths platform.AppPaths, name string) (bool, error) {
	filename, err := profilefiles.Filename(name)
	if err != nil {
		return false, err
	}
	profileFile, err := profilefiles.ProfilePath(paths.Profiles, filename)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(profileFile); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, apperrors.Wrap("io_error", "inspect profile declaration", err)
	}
	info, err := os.Lstat(filepath.Join(paths.Profiles, name, "generations"))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, apperrors.Wrap("io_error", "inspect profile generations directory", err)
	}
	return info.IsDir(), nil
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
	return profilefiles.List(paths.Profiles, name)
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

// ResolveGenerationSelector resolves a selector against the sequence-
// ordered generation list (B9; List returns generations sorted by
// effective Seq). An empty selector follows emptyMode; a canonical positive
// number is an effective sequence number (non-canonical forms such as "0",
// "01" or "+1" fall through to exact-ID matching); anything else must be an
// exact generation ID. Hand-built Seq==0 slices fall back to 1-based
// position, matching the pre-B9 index semantics.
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
		for i, generation := range generations {
			if profilefiles.EffectiveSeq(generation, int64(i+1)) == int64(number) {
				return generation, nil
			}
		}
		return domain.ProfileGeneration{}, apperrors.New("generation_not_found", selector)
	}
	for _, generation := range generations {
		if generation.ID == selector {
			return generation, nil
		}
	}
	return domain.ProfileGeneration{}, apperrors.New("generation_not_found", selector)
}
