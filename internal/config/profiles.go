package config

import (
	"os"
	"sort"
	"strconv"
	"strings"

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
