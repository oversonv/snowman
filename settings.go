package snowman

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func defaultSettings() Settings {
	channels := []Channel{}
	if runtimeGOOS == "android" {
		prefix := strings.TrimSpace(os.Getenv("PREFIX"))
		if prefix == "" {
			prefix = "/data/data/com.termux/files/usr"
		}
		channels = append(channels, Channel{Name: "termux", URL: "https://packages-cf.termux.dev/apt/termux-main", Distribution: "stable", Component: "main", Keyring: filepath.Join(prefix, "share", "termux-keyring")})
	}
	return Settings{Channels: channels, Enabled: []string{}}
}

func cloneSettings(settings Settings) Settings {
	return Settings{
		Channels:                  append([]Channel(nil), settings.Channels...),
		Enabled:                   append([]string(nil), settings.Enabled...),
		ProfileName:               settings.ProfileName,
		ProfilePath:               settings.ProfilePath,
		GenerationID:              settings.GenerationID,
		EnabledNeedsNormalization: settings.EnabledNeedsNormalization,
	}
}

func setEnabledPackage(settings *Settings, name, version string) error {
	if settings == nil {
		return appError("invalid_config", "settings are unavailable")
	}
	if err := validatePackageName(name); err != nil {
		return err
	}
	if err := validateVersion(version); err != nil {
		return err
	}
	key := normalizePackageName(name)
	updated := make([]string, 0, len(settings.Enabled)+1)
	for _, spec := range settings.Enabled {
		existingName, _, err := parseStoredPackageVersion(spec)
		if err != nil {
			return appError("invalid_config", "enabled entry must be name#version: "+spec)
		}
		if normalizePackageName(existingName) != key {
			updated = append(updated, spec)
		}
	}
	updated = append(updated, formatPackageVersion(name, version))
	settings.Enabled = updated
	return normalizeSettings(settings)
}

func removeEnabledPackage(settings *Settings, name, _ string) error {
	if settings == nil {
		return nil
	}
	key := normalizePackageName(name)
	updated := make([]string, 0, len(settings.Enabled))
	for _, spec := range settings.Enabled {
		existingName, _, err := parseStoredPackageVersion(spec)
		if err == nil && normalizePackageName(existingName) == key {
			continue
		}
		updated = append(updated, spec)
	}
	settings.Enabled = updated
	return normalizeSettings(settings)
}

func loadSettings(paths AppPaths) (Settings, error) {
	return loadSettingsWithOptions(paths, false)
}

func loadSettingsWithOptions(paths AppPaths, dryRun bool) (Settings, error) {
	if dryRun {
		return loadSettingsReadOnly(paths, "")
	}
	if err := ensureConfiguration(paths); err != nil {
		return Settings{}, err
	}
	filename, err := readCurrentProfile(paths)
	if err != nil {
		return Settings{}, err
	}
	return loadProfileSettings(paths, filename)
}

func loadDefaultSettings(paths AppPaths) (Settings, error) {
	return loadDefaultSettingsWithOptions(paths, false)
}

func loadDefaultSettingsWithOptions(paths AppPaths, dryRun bool) (Settings, error) {
	if dryRun {
		return loadSettingsReadOnly(paths, "@default")
	}
	if err := ensureConfiguration(paths); err != nil {
		return Settings{}, err
	}
	filename, err := readProfileLock(paths)
	if err != nil {
		return Settings{}, err
	}
	return loadProfileSettings(paths, filename)
}

func loadNamedSettings(paths AppPaths, name string) (Settings, error) {
	return loadNamedSettingsWithOptions(paths, name, false)
}

func loadNamedSettingsWithOptions(paths AppPaths, name string, dryRun bool) (Settings, error) {
	if dryRun {
		return loadSettingsReadOnly(paths, name)
	}
	if err := ensureConfiguration(paths); err != nil {
		return Settings{}, err
	}
	filename, err := profileFilename(name)
	if err != nil {
		return Settings{}, err
	}
	return loadProfileSettings(paths, filename)
}

// loadEnvironmentSettings selects the profile targeted by env commands.
// An omitted name means the currently loaded profile; an explicit name does
// not change which profile is loaded.
func loadSettingsReadOnly(paths AppPaths, requested string) (Settings, error) {
	var legacy Settings
	legacyExists := false
	if raw, readErr := os.ReadFile(paths.Settings); readErr == nil {
		legacyExists = true
		if strings.TrimSpace(string(raw)) != "enabled = true" {
			legacy, readErr = parseSettingsTOML(string(raw))
			if readErr != nil {
				return Settings{}, appError("invalid_config", readErr.Error())
			}
		} else {
			legacy = defaultSettings()
		}
	} else if !os.IsNotExist(readErr) {
		return Settings{}, readErr
	}
	channels, exists, err := readChannels(paths.Channels)
	if err != nil {
		return Settings{}, err
	}
	if !exists {
		channels = defaultSettings().Channels
	}
	if legacyExists {
		channels = mergeChannels(channels, legacy.Channels)
	}
	channelSettings := Settings{Channels: channels, Enabled: []string{}}
	if err := normalizeSettings(&channelSettings); err != nil {
		return Settings{}, err
	}
	channels = channelSettings.Channels

	filename := strings.TrimSpace(requested)
	if filename == "" || filename == "@default" {
		if filename == "" {
			if raw, readErr := os.ReadFile(paths.CurrentProfile); readErr == nil {
				filename = strings.TrimSpace(string(raw))
			} else if !os.IsNotExist(readErr) {
				return Settings{}, readErr
			}
		}
		if filename == "" || filename == "@default" {
			filename = ""
			locked, lockExists, lockErr := readOptionalProfileLock(paths)
			if lockErr != nil {
				return Settings{}, lockErr
			}
			if lockExists {
				filename = locked
			} else if profiles, listErr := listProfileFilenames(paths); listErr == nil && len(profiles) > 0 {
				filename = newestProfile(paths, profiles)
			} else if listErr != nil && !os.IsNotExist(listErr) {
				return Settings{}, listErr
			}
		}
	}
	if filename == "" {
		filename = "default.toml"
	}
	if !strings.HasSuffix(filename, ".toml") {
		filename += ".toml"
	}
	path, err := profilePath(paths, filename)
	if err != nil {
		return Settings{}, err
	}
	raw, readErr := os.ReadFile(path)
	enabled := []string{}
	if readErr == nil {
		enabled, err = parseProfileTOML(string(raw))
		if err != nil {
			return Settings{}, appError("invalid_config", filename+": "+err.Error())
		}
	} else if !os.IsNotExist(readErr) {
		return Settings{}, readErr
	}
	if legacyExists {
		enabled = mergeProfileEnabled(enabled, legacy.Enabled)
	}
	settings := Settings{Channels: channels, Enabled: enabled, ProfileName: filename, ProfilePath: path}
	if raw, markerErr := os.ReadFile(filepath.Join(paths.Profiles, strings.TrimSuffix(filename, ".toml"), ".generation")); markerErr == nil {
		settings.GenerationID = strings.TrimSpace(string(raw))
	} else if !os.IsNotExist(markerErr) {
		return Settings{}, markerErr
	}
	if err := normalizeSettings(&settings); err != nil {
		return Settings{}, err
	}
	return settings, nil
}

func loadEnvironmentSettings(paths AppPaths, name string) (Settings, error) {
	return loadEnvironmentSettingsWithOptions(paths, name, false)
}

func loadEnvironmentSettingsWithOptions(paths AppPaths, name string, dryRun bool) (Settings, error) {
	if strings.TrimSpace(name) == "" {
		return loadSettingsWithOptions(paths, dryRun)
	}
	return loadNamedSettingsWithOptions(paths, name, dryRun)
}

func ensureConfiguration(paths AppPaths) error {
	if err := os.MkdirAll(paths.Set, 0o755); err != nil {
		return appError("io_error", err.Error())
	}
	if info, err := os.Lstat(paths.Profiles); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return appError("invalid_config", "profiles path must be a real directory")
		}
	} else if os.IsNotExist(err) {
		if err := os.MkdirAll(paths.Profiles, 0o755); err != nil {
			return appError("io_error", err.Error())
		}
	} else {
		return appError("io_error", err.Error())
	}

	var legacy Settings
	legacyExists := false
	if raw, err := os.ReadFile(paths.Settings); err == nil {
		legacyExists = true
		if strings.TrimSpace(string(raw)) != "enabled = true" {
			legacy, err = parseSettingsTOML(string(raw))
			if err != nil {
				return appError("invalid_config", err.Error())
			}
		} else {
			legacy = defaultSettings()
		}
	} else if !os.IsNotExist(err) {
		return appError("io_error", err.Error())
	}

	channels, channelsExist, err := readChannels(paths.Channels)
	if err != nil {
		return err
	}
	if !channelsExist {
		channels = defaultSettings().Channels
	}
	if legacyExists {
		channels = mergeChannels(channels, legacy.Channels)
	}
	channelSettings := Settings{Channels: channels, Enabled: []string{}}
	if err := normalizeSettings(&channelSettings); err != nil {
		return err
	}
	if !channelsExist || legacyExists {
		if err := writeChannels(paths.Channels, channelSettings.Channels); err != nil {
			return appError("io_error", err.Error())
		}
	}

	filename, lockExists, err := readOptionalProfileLock(paths)
	if err != nil {
		return err
	}
	if !lockExists {
		profiles, listErr := listProfileFilenames(paths)
		if listErr != nil {
			return listErr
		}
		if len(profiles) == 0 {
			filename = "default.toml"
			if err := writeProfile(paths, filename, legacy.Enabled); err != nil {
				return err
			}
		} else {
			filename = newestProfile(paths, profiles)
			if legacyExists {
				settings, loadErr := loadProfileSettings(paths, filename)
				if loadErr != nil {
					return loadErr
				}
				settings.Enabled = mergeProfileEnabled(settings.Enabled, legacy.Enabled)
				if err := writeProfile(paths, filename, settings.Enabled); err != nil {
					return err
				}
			}
		}
		if err := writeProfileLock(paths, filename); err != nil {
			return err
		}
	} else if legacyExists {
		settings, loadErr := loadProfileSettings(paths, filename)
		if loadErr != nil {
			return loadErr
		}
		settings.Enabled = mergeProfileEnabled(settings.Enabled, legacy.Enabled)
		if err := writeProfile(paths, filename, settings.Enabled); err != nil {
			return err
		}
	}
	if _, err := profilePath(paths, filename); err != nil {
		return err
	}
	profileInfo, err := os.Lstat(filepath.Join(paths.Profiles, filename))
	if err != nil || !profileInfo.Mode().IsRegular() {
		return appError("invalid_config", "profiles.lock references a missing or invalid profile: "+filename)
	}
	if _, err := readCurrentProfile(paths); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := os.Stat(paths.CurrentProfile); os.IsNotExist(err) {
		if err := atomicWriteFile(paths.CurrentProfile, []byte(filename+"\n"), 0o600); err != nil {
			return appError("io_error", err.Error())
		}
	}
	if legacyExists {
		archive := paths.Settings + ".migrated"
		for suffix := 1; ; suffix++ {
			if _, err := os.Lstat(archive); os.IsNotExist(err) {
				break
			} else if err != nil {
				return appError("io_error", err.Error())
			}
			archive = fmt.Sprintf("%s.migrated.%d", paths.Settings, suffix)
		}
		if err := os.Rename(paths.Settings, archive); err != nil {
			return appError("io_error", err.Error())
		}
		syncDirectory(paths.Set)
	}
	return nil
}
