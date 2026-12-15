package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

// warnDroppedMergedChannels warns about additional channels that
// mergeChannels will drop because an earlier channel has the same name.
func warnDroppedMergedChannels(primary, additional []domain.Channel) {
	seen := map[string]bool{}
	for _, channel := range primary {
		seen[strings.TrimSpace(channel.Name)] = true
	}
	for _, channel := range additional {
		name := strings.TrimSpace(channel.Name)
		if seen[name] {
			reportWarning(fmt.Sprintf("duplicate channel %q (%s) ignored; keeping first channel %q", name, strings.TrimSpace(channel.URL), name))
		} else {
			seen[name] = true
		}
	}
}

// warnDroppedMergedEnabled warns about legacy enabled entries that
// mergeProfileEnabled will drop because the profile (or an earlier legacy
// entry) already enables the same package.
func warnDroppedMergedEnabled(primary, legacy []string) {
	seen := map[string]bool{}
	for _, spec := range primary {
		if name, _, err := pkgversion.ParseStoredPackageVersion(spec); err == nil {
			seen[pkgversion.NormalizePackageName(name)] = true
		}
	}
	for _, spec := range legacy {
		name, _, err := pkgversion.ParseStoredPackageVersion(spec)
		if err != nil {
			continue
		}
		key := pkgversion.NormalizePackageName(name)
		if seen[key] {
			reportWarning(fmt.Sprintf("legacy enabled entry %s ignored; %s is already enabled", spec, name))
		} else {
			seen[key] = true
		}
	}
}

func CloneSettings(settings domain.Settings) domain.Settings {
	return domain.Settings{
		Channels:                  append([]domain.Channel(nil), settings.Channels...),
		Enabled:                   append([]string(nil), settings.Enabled...),
		ProfileName:               settings.ProfileName,
		ProfilePath:               settings.ProfilePath,
		GenerationID:              settings.GenerationID,
		EnabledNeedsNormalization: settings.EnabledNeedsNormalization,
	}
}

func SetEnabledPackage(settings *domain.Settings, name, version string) error {
	if settings == nil {
		return apperrors.New("invalid_config", "settings are unavailable")
	}
	if err := pkgversion.ValidatePackageName(name); err != nil {
		return err
	}
	if err := pkgversion.ValidateVersion(version); err != nil {
		return err
	}
	key := pkgversion.NormalizePackageName(name)
	updated := make([]string, 0, len(settings.Enabled)+1)
	for _, spec := range settings.Enabled {
		existingName, _, err := pkgversion.ParseStoredPackageVersion(spec)
		if err != nil {
			return apperrors.New("invalid_config", "enabled entry must be name#version: "+spec)
		}
		if pkgversion.NormalizePackageName(existingName) != key {
			updated = append(updated, spec)
		}
	}
	updated = append(updated, pkgversion.FormatPackageVersion(name, version))
	settings.Enabled = updated
	return settingsformat.NormalizeSettings(settings)
}

func RemoveEnabledPackage(settings *domain.Settings, name, _ string) error {
	if settings == nil {
		return nil
	}
	key := pkgversion.NormalizePackageName(name)
	updated := make([]string, 0, len(settings.Enabled))
	for _, spec := range settings.Enabled {
		existingName, _, err := pkgversion.ParseStoredPackageVersion(spec)
		if err == nil && pkgversion.NormalizePackageName(existingName) == key {
			continue
		}
		updated = append(updated, spec)
	}
	settings.Enabled = updated
	return settingsformat.NormalizeSettings(settings)
}

func LoadSettings(paths platform.AppPaths) (domain.Settings, error) {
	return LoadSettingsWithOptions(paths, false)
}

func LoadSettingsWithOptions(paths platform.AppPaths, dryRun bool) (domain.Settings, error) {
	if dryRun {
		return loadSettingsReadOnly(paths, "")
	}
	if err := EnsureConfiguration(paths); err != nil {
		return domain.Settings{}, err
	}
	filename, err := ReadCurrentProfile(paths)
	if err != nil {
		return domain.Settings{}, err
	}
	return LoadProfileSettings(paths, filename)
}

func LoadDefaultSettings(paths platform.AppPaths) (domain.Settings, error) {
	return LoadDefaultSettingsWithOptions(paths, false)
}

func LoadDefaultSettingsWithOptions(paths platform.AppPaths, dryRun bool) (domain.Settings, error) {
	if dryRun {
		return loadSettingsReadOnly(paths, "@default")
	}
	if err := EnsureConfiguration(paths); err != nil {
		return domain.Settings{}, err
	}
	filename, err := ReadProfileLock(paths)
	if err != nil {
		return domain.Settings{}, err
	}
	return LoadProfileSettings(paths, filename)
}

func LoadNamedSettings(paths platform.AppPaths, name string) (domain.Settings, error) {
	return LoadNamedSettingsWithOptions(paths, name, false)
}

func LoadNamedSettingsWithOptions(paths platform.AppPaths, name string, dryRun bool) (domain.Settings, error) {
	if dryRun {
		return loadSettingsReadOnly(paths, name)
	}
	if err := EnsureConfiguration(paths); err != nil {
		return domain.Settings{}, err
	}
	filename, err := ProfileFilename(name)
	if err != nil {
		return domain.Settings{}, err
	}
	return LoadProfileSettings(paths, filename)
}

// LoadEnvironmentSettings selects the profile targeted by env commands.
// An omitted name means the currently loaded profile; an explicit name does
// not change which profile is loaded.
func loadSettingsReadOnly(paths platform.AppPaths, requested string) (domain.Settings, error) {
	var legacy domain.Settings
	legacyExists := false
	if raw, readErr := os.ReadFile(paths.Settings); readErr == nil {
		legacyExists = true
		if strings.TrimSpace(string(raw)) != "enabled = true" {
			legacy, readErr = settingsformat.ParseSettingsTOML(string(raw))
			if readErr != nil {
				return domain.Settings{}, apperrors.New("invalid_config", readErr.Error())
			}
		} else {
			legacy = settingsformat.DefaultSettings()
		}
	} else if !os.IsNotExist(readErr) {
		return domain.Settings{}, readErr
	}
	channels, exists, err := ReadChannels(paths.Channels)
	if err != nil {
		return domain.Settings{}, err
	}
	if !exists {
		channels = settingsformat.DefaultSettings().Channels
	}
	if legacyExists && !exists {
		// Synthesized defaults must not shadow an explicitly
		// configured legacy channel of the same name (e.g. termux).
		warnDroppedMergedChannels(legacy.Channels, channels)
		channels = mergeChannels(legacy.Channels, channels)
	} else if legacyExists {
		warnDroppedMergedChannels(channels, legacy.Channels)
		channels = mergeChannels(channels, legacy.Channels)
	}
	channelSettings := domain.Settings{Channels: channels, Enabled: []string{}}
	if err := settingsformat.NormalizeSettings(&channelSettings); err != nil {
		return domain.Settings{}, err
	}
	channels = channelSettings.Channels

	filename := strings.TrimSpace(requested)
	if filename == "" || filename == "@default" {
		if filename == "" {
			if raw, readErr := os.ReadFile(paths.CurrentProfile); readErr == nil {
				filename = strings.TrimSpace(string(raw))
			} else if !os.IsNotExist(readErr) {
				return domain.Settings{}, readErr
			}
		}
		if filename == "" || filename == "@default" {
			filename = ""
			locked, lockExists, lockErr := ReadOptionalProfileLock(paths)
			if lockErr != nil {
				return domain.Settings{}, lockErr
			}
			if lockExists {
				filename = locked
			} else if profiles, listErr := ListProfileFilenames(paths); listErr != nil {
				if !os.IsNotExist(listErr) {
					return domain.Settings{}, listErr
				}
				// Fresh install with no profiles directory yet: filename stays
				// empty and default.toml is synthesized below (as before).
			} else if len(profiles) > 0 {
				// Deterministic fallback: default.toml only (applied below
				// when filename stays empty), never the newest profile. If
				// other profiles exist but default.toml does not, surface a
				// clear profile_not_found instead of silently picking one.
				hasDefault := false
				for _, profile := range profiles {
					if profile == "default.toml" {
						hasDefault = true
						break
					}
				}
				if !hasDefault {
					return domain.Settings{}, apperrors.New("profile_not_found", "default")
				}
			}
		}
	}
	if filename == "" {
		filename = "default.toml"
	}
	if !strings.HasSuffix(filename, ".toml") {
		filename += ".toml"
	}
	path, err := ProfilePath(paths, filename)
	if err != nil {
		return domain.Settings{}, err
	}
	raw, readErr := os.ReadFile(path)
	enabled := []string{}
	if readErr == nil {
		enabled, err = settingsformat.ParseProfileTOML(string(raw))
		if err != nil {
			return domain.Settings{}, apperrors.New("invalid_config", filename+": "+err.Error())
		}
	} else if !os.IsNotExist(readErr) {
		return domain.Settings{}, readErr
	}
	if legacyExists {
		warnDroppedMergedEnabled(enabled, legacy.Enabled)
		enabled = mergeProfileEnabled(enabled, legacy.Enabled)
	}
	settings := domain.Settings{Channels: channels, Enabled: enabled, ProfileName: filename, ProfilePath: path}
	if raw, markerErr := os.ReadFile(filepath.Join(paths.Profiles, strings.TrimSuffix(filename, ".toml"), ".generation")); markerErr == nil {
		settings.GenerationID = strings.TrimSpace(string(raw))
	} else if !os.IsNotExist(markerErr) {
		return domain.Settings{}, markerErr
	}
	warnConflictingProfilePackages(filename, settings.Enabled)
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		return domain.Settings{}, err
	}
	return settings, nil
}

func LoadEnvironmentSettings(paths platform.AppPaths, name string) (domain.Settings, error) {
	return LoadEnvironmentSettingsWithOptions(paths, name, false)
}

func LoadEnvironmentSettingsWithOptions(paths platform.AppPaths, name string, dryRun bool) (domain.Settings, error) {
	if strings.TrimSpace(name) == "" {
		return LoadSettingsWithOptions(paths, dryRun)
	}
	return LoadNamedSettingsWithOptions(paths, name, dryRun)
}

func EnsureConfiguration(paths platform.AppPaths) error {
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		return apperrors.New("io_error", err.Error())
	}
	if info, err := os.Lstat(paths.Profiles); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return apperrors.New("invalid_config", "profiles path must be a real directory")
		}
	} else if os.IsNotExist(err) {
		if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
			return apperrors.New("io_error", err.Error())
		}
	} else {
		return apperrors.New("io_error", err.Error())
	}

	var legacy domain.Settings
	legacyExists := false
	if raw, err := os.ReadFile(paths.Settings); err == nil {
		legacyExists = true
		if strings.TrimSpace(string(raw)) != "enabled = true" {
			legacy, err = settingsformat.ParseSettingsTOML(string(raw))
			if err != nil {
				return apperrors.New("invalid_config", err.Error())
			}
		} else {
			legacy = settingsformat.DefaultSettings()
		}
	} else if !os.IsNotExist(err) {
		return apperrors.New("io_error", err.Error())
	}

	channels, channelsExist, err := ReadChannels(paths.Channels)
	if err != nil {
		return err
	}
	if !channelsExist {
		channels = settingsformat.DefaultSettings().Channels
	}
	if legacyExists && !channelsExist {
		// Synthesized defaults must not shadow an explicitly
		// configured legacy channel of the same name (e.g. termux).
		warnDroppedMergedChannels(legacy.Channels, channels)
		channels = mergeChannels(legacy.Channels, channels)
	} else if legacyExists {
		warnDroppedMergedChannels(channels, legacy.Channels)
		channels = mergeChannels(channels, legacy.Channels)
	}
	channelSettings := domain.Settings{Channels: channels, Enabled: []string{}}
	if err := settingsformat.NormalizeSettings(&channelSettings); err != nil {
		return err
	}
	if !channelsExist || legacyExists {
		if err := WriteChannels(paths.Channels, channelSettings.Channels); err != nil {
			return apperrors.New("io_error", err.Error())
		}
	}

	filename, lockExists, err := ReadOptionalProfileLock(paths)
	if err != nil {
		return err
	}
	if !lockExists {
		profiles, listErr := ListProfileFilenames(paths)
		if listErr != nil {
			return listErr
		}
		if len(profiles) == 0 {
			filename = "default.toml"
			warnConflictingProfilePackages(filename, legacy.Enabled)
			if err := WriteProfile(paths, filename, legacy.Enabled); err != nil {
				return err
			}
		} else {
			filename = newestProfile(paths, profiles)
			if legacyExists {
				settings, loadErr := LoadProfileSettings(paths, filename)
				if loadErr != nil {
					return loadErr
				}
				warnDroppedMergedEnabled(settings.Enabled, legacy.Enabled)
				settings.Enabled = mergeProfileEnabled(settings.Enabled, legacy.Enabled)
				if err := WriteProfile(paths, filename, settings.Enabled); err != nil {
					return err
				}
			}
		}
		if err := writeProfileLock(paths, filename); err != nil {
			return err
		}
	} else if legacyExists {
		settings, loadErr := LoadProfileSettings(paths, filename)
		if loadErr != nil {
			return loadErr
		}
		warnDroppedMergedEnabled(settings.Enabled, legacy.Enabled)
		settings.Enabled = mergeProfileEnabled(settings.Enabled, legacy.Enabled)
		if err := WriteProfile(paths, filename, settings.Enabled); err != nil {
			return err
		}
	}
	if _, err := ProfilePath(paths, filename); err != nil {
		return err
	}
	profileInfo, err := os.Lstat(filepath.Join(paths.Profiles, filename))
	if err != nil || !profileInfo.Mode().IsRegular() {
		return apperrors.New("invalid_config", "profiles.lock references a missing or invalid profile: "+filename)
	}
	if _, err := ReadCurrentProfile(paths); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := os.Stat(paths.CurrentProfile); os.IsNotExist(err) {
		if err := platform.AtomicWriteFile(paths.CurrentProfile, []byte(filename+"\n"), 0o600); err != nil {
			return apperrors.New("io_error", err.Error())
		}
	}
	if legacyExists {
		archive := paths.Settings + ".migrated"
		for suffix := 1; ; suffix++ {
			if _, err := os.Lstat(archive); os.IsNotExist(err) {
				break
			} else if err != nil {
				return apperrors.New("io_error", err.Error())
			}
			archive = fmt.Sprintf("%s.migrated.%d", paths.Settings, suffix)
		}
		if err := os.Rename(paths.Settings, archive); err != nil {
			return apperrors.New("io_error", err.Error())
		}
		platform.SyncDirectory(paths.Set)
	}
	return nil
}
