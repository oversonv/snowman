package snowman

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	"github.com/pelletier/go-toml/v2"
)

type (
	Channel  = domain.Channel
	Settings = domain.Settings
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

var profileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func profileFilename(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !profileNamePattern.MatchString(name) {
		return "", appError("invalid_config", "profile name must contain only letters, numbers, underscores, and hyphens")
	}
	return name + ".toml", nil
}

func profilePath(paths AppPaths, filename string) (string, error) {
	if filename == "profiles.lock" || filepath.Base(filename) != filename || !strings.HasSuffix(filename, ".toml") {
		return "", appError("invalid_config", "invalid profile filename")
	}
	name := strings.TrimSuffix(filename, ".toml")
	valid, err := profileFilename(name)
	if err != nil || valid != filename {
		return "", appError("invalid_config", "invalid profile filename")
	}
	path := filepath.Join(paths.Profiles, filename)
	if !pathWithin(paths.Profiles, path) {
		return "", appError("invalid_config", "profile path is outside the profiles directory")
	}
	return path, nil
}

func readOptionalProfileLock(paths AppPaths) (string, bool, error) {
	info, err := os.Lstat(paths.ProfilesLock)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, appError("io_error", err.Error())
	}
	if !info.Mode().IsRegular() {
		return "", true, appError("invalid_config", "profiles.lock must be a regular file")
	}
	raw, err := os.ReadFile(paths.ProfilesLock)
	if err != nil {
		return "", false, appError("io_error", err.Error())
	}
	filename := strings.TrimSpace(string(raw))
	if _, err := profilePath(paths, filename); err != nil {
		return "", true, appError("invalid_config", "profiles.lock contains an invalid profile filename")
	}
	return filename, true, nil
}

func readProfileLock(paths AppPaths) (string, error) {
	filename, exists, err := readOptionalProfileLock(paths)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", appError("invalid_config", "profiles.lock is missing")
	}
	info, err := os.Lstat(filepath.Join(paths.Profiles, filename))
	if err != nil || !info.Mode().IsRegular() {
		return "", appError("invalid_config", "profiles.lock references a missing profile: "+filename)
	}
	return filename, nil
}

func readCurrentProfile(paths AppPaths) (string, error) {
	info, err := os.Lstat(paths.CurrentProfile)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", appError("invalid_config", "current profile marker must be a regular file")
	}
	raw, err := os.ReadFile(paths.CurrentProfile)
	if err != nil {
		return "", err
	}
	filename := strings.TrimSpace(string(raw))
	if _, err := profilePath(paths, filename); err != nil {
		return "", appError("invalid_config", "current profile marker contains an invalid filename")
	}
	info, err = os.Lstat(filepath.Join(paths.Profiles, filename))
	if err != nil || !info.Mode().IsRegular() {
		return "", appError("invalid_config", "current profile does not exist: "+filename)
	}
	return filename, nil
}

func loadProfileSettings(paths AppPaths, filename string) (Settings, error) {
	path, err := profilePath(paths, filename)
	if err != nil {
		return Settings{}, err
	}
	channels, exists, err := readChannels(paths.Channels)
	if err != nil {
		return Settings{}, err
	}
	if !exists {
		return Settings{}, appError("invalid_config", "channels.json is missing")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Settings{}, appError("invalid_config", "profile must be a regular file: "+filename)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Settings{}, appError("invalid_config", "profile cannot be read: "+filename)
	}
	enabled, err := parseProfileTOML(string(raw))
	if err != nil {
		return Settings{}, appError("invalid_config", filename+": "+err.Error())
	}
	warnConflictingProfilePackages(filename, enabled)
	settings := Settings{Channels: channels, Enabled: enabled, ProfileName: filename, ProfilePath: path}
	settings.GenerationID, err = readCurrentGeneration(paths, filename)
	if err != nil {
		return Settings{}, err
	}
	originalEnabled := append([]string(nil), settings.Enabled...)
	if err := normalizeSettings(&settings); err != nil {
		return Settings{}, err
	}
	settings.EnabledNeedsNormalization = !sameStrings(originalEnabled, settings.Enabled)
	return settings, nil
}

func warnConflictingProfilePackages(profile string, enabled []string) {
	packageNames := map[string]string{}
	versionsByPackage := map[string][]string{}
	duplicatesByPackage := map[string][]string{}
	for _, spec := range enabled {
		name, version, err := parseStoredPackageVersion(spec)
		if err != nil {
			continue
		}
		key := normalizePackageName(name)
		if _, exists := packageNames[key]; !exists {
			packageNames[key] = name
		}
		seenVersion := false
		for _, previous := range versionsByPackage[key] {
			if versionsEqual(previous, version) {
				seenVersion = true
				duplicateWarned := false
				for _, duplicate := range duplicatesByPackage[key] {
					if versionsEqual(duplicate, previous) {
						duplicateWarned = true
						break
					}
				}
				if !duplicateWarned {
					duplicatesByPackage[key] = append(duplicatesByPackage[key], previous)
				}
				break
			}
		}
		if !seenVersion {
			versionsByPackage[key] = append(versionsByPackage[key], version)
		}
	}

	keys := make([]string, 0, len(versionsByPackage))
	for key := range versionsByPackage {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		versions := versionsByPackage[key]
		if len(versions) > 1 {
			sort.Slice(versions, func(i, j int) bool {
				comparison, err := compareVersions(versions[i], versions[j])
				return err == nil && comparison < 0
			})
			older := make([]string, 0, len(versions)-1)
			for _, version := range versions[:len(versions)-1] {
				older = append(older, formatPackageVersion(packageNames[key], version))
			}
			newer := formatPackageVersion(packageNames[key], versions[len(versions)-1])
			reportWarning(fmt.Sprintf("profile %s contains conflicting versions for %s: %s; newer version %s takes priority", profile, packageNames[key], strings.Join(older, ", "), newer))
		}
		for _, version := range duplicatesByPackage[key] {
			reportWarning(fmt.Sprintf("profile %s repeats %s; duplicate entry will be ignored", profile, formatPackageVersion(packageNames[key], version)))
		}
	}
}

type profileTOMLDocument struct {
	Profile *struct {
		Enabled *[]string `toml:"enabled"`
	} `toml:"profile"`
}

func parseProfileTOML(input string) ([]string, error) {
	var doc profileTOMLDocument
	dec := toml.NewDecoder(strings.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if doc.Profile == nil || doc.Profile.Enabled == nil {
		return nil, fmt.Errorf("profile.enabled must be a TOML array")
	}
	return append([]string{}, (*doc.Profile.Enabled)...), nil
}

func encodeProfileTOML(enabled []string) string {
	if enabled == nil {
		enabled = []string{}
	}
	doc := profileTOMLDocument{
		Profile: &struct {
			Enabled *[]string `toml:"enabled"`
		}{
			Enabled: &enabled,
		},
	}
	raw, err := toml.Marshal(doc)
	if err != nil {
		return "[profile]\nenabled = []\n"
	}
	return string(raw)
}

func writeProfile(paths AppPaths, filename string, enabled []string) error {
	path, err := profilePath(paths, filename)
	if err != nil {
		return err
	}
	settings := Settings{Channels: []Channel{}, Enabled: enabled}
	if err := normalizeSettings(&settings); err != nil {
		return err
	}
	return atomicWriteFile(path, []byte(encodeProfileTOML(settings.Enabled)), 0o644)
}

func writeProfileLock(paths AppPaths, filename string) error {
	if _, err := profilePath(paths, filename); err != nil {
		return err
	}
	return atomicWriteFile(paths.ProfilesLock, []byte(filename+"\n"), 0o600)
}

func listProfileFilenames(paths AppPaths) ([]string, error) {
	entries, err := os.ReadDir(paths.Profiles)
	if err != nil {
		return nil, err
	}
	filenames := []string{}
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".toml") {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			if _, err := profilePath(paths, entry.Name()); err == nil {
				filenames = append(filenames, entry.Name())
			}
		}
	}
	sort.Strings(filenames)
	return filenames, nil
}

func newestProfile(paths AppPaths, filenames []string) string {
	newest := filenames[0]
	newestInfo, _ := os.Stat(filepath.Join(paths.Profiles, newest))
	for _, filename := range filenames[1:] {
		info, err := os.Stat(filepath.Join(paths.Profiles, filename))
		if err != nil {
			continue
		}
		if newestInfo == nil || info.ModTime().After(newestInfo.ModTime()) || info.ModTime().Equal(newestInfo.ModTime()) && filename < newest {
			newest, newestInfo = filename, info
		}
	}
	return newest
}

func readChannels(path string) ([]Channel, bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, appError("io_error", err.Error())
	}
	var wrapper struct {
		Channels []Channel `json:"channels"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		var channels []Channel
		if arrayErr := json.Unmarshal(raw, &channels); arrayErr != nil {
			return nil, true, appError("invalid_config", "channels.json: "+err.Error())
		}
		wrapper.Channels = channels
	}
	return wrapper.Channels, true, nil
}

func writeChannels(path string, channels []Channel) error {
	data, err := json.MarshalIndent(struct {
		Channels []Channel `json:"channels"`
	}{Channels: channels}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0o644)
}

func mergeChannels(primary, additional []Channel) []Channel {
	merged := append([]Channel(nil), primary...)
	seen := map[string]bool{}
	for _, channel := range primary {
		seen[channel.Name] = true
	}
	for _, channel := range additional {
		if !seen[channel.Name] {
			merged = append(merged, channel)
			seen[channel.Name] = true
		}
	}
	return merged
}

var channelNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func normalizeSettings(settings *Settings) error {
	channels := make([]Channel, 0, len(settings.Channels))
	seenChannels := map[string]bool{}
	for _, channel := range settings.Channels {
		channel.Name = strings.TrimSpace(channel.Name)
		channel.URL = strings.TrimSpace(channel.URL)
		channel.Keyring = os.ExpandEnv(strings.TrimSpace(channel.Keyring))
		if strings.HasPrefix(channel.Keyring, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				channel.Keyring = filepath.Join(home, channel.Keyring[2:])
			}
		}
		channel = defaultAPTChannel(channel)
		parsedURL, urlErr := url.Parse(channel.URL)
		if channel.Keyring == "" && runtimeGOOS == "android" && strings.EqualFold(channel.Name, "termux") && urlErr == nil && strings.HasSuffix(strings.ToLower(parsedURL.Hostname()), ".termux.dev") {
			prefix := strings.TrimSpace(os.Getenv("PREFIX"))
			if prefix == "" {
				prefix = "/data/data/com.termux/files/usr"
			}
			channel.Keyring = filepath.Join(prefix, "share", "termux-keyring")
		}
		if !channelNamePattern.MatchString(channel.Name) || urlErr != nil || parsedURL.Host == "" || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
			return appError("invalid_config", "channels require a valid name and a clean HTTP(S) repository URL")
		}
		if !validAPTToken(channel.Distribution) || !validAPTToken(channel.Component) || !validDebianArchitecture(channel.Architecture) {
			return appError("invalid_config", "channel distribution, component, or architecture is invalid")
		}
		if channel.Keyring != "" {
			if !filepath.IsAbs(channel.Keyring) {
				return appError("invalid_config", "channel keyring path must be absolute")
			}
			channel.Keyring = filepath.Clean(channel.Keyring)
		}
		if seenChannels[channel.Name] {
			continue
		}
		seenChannels[channel.Name] = true
		channels = append(channels, channel)
	}
	settings.Channels = channels
	selected := map[string]string{}
	for _, spec := range settings.Enabled {
		name, version, err := parseStoredPackageVersion(spec)
		if err != nil {
			return appError("invalid_config", "enabled entry must be name#version: "+spec)
		}
		key := normalizePackageName(name)
		previous, exists := selected[key]
		if !exists {
			selected[key] = formatPackageVersion(name, version)
			continue
		}
		oldName, oldVersion, parseErr := parseStoredPackageVersion(previous)
		if parseErr != nil {
			return appError("invalid_config", "invalid existing enabled entry: "+previous)
		}
		if !versionsEqual(version, oldVersion) {
			comparison, compareErr := compareVersions(version, oldVersion)
			if compareErr != nil {
				return appError("invalid_config", fmt.Sprintf("cannot compare enabled versions for %s: %s and %s", name, formatPackageVersion(oldName, oldVersion), formatPackageVersion(name, version)))
			}
			if comparison > 0 {
				selected[key] = formatPackageVersion(oldName, version)
			}
		}
	}
	keys := make([]string, 0, len(selected))
	for key := range selected {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	settings.Enabled = make([]string, 0, len(keys))
	for _, key := range keys {
		settings.Enabled = append(settings.Enabled, selected[key])
	}
	return nil
}

func saveSettings(path string, settings Settings) error {
	if err := normalizeSettings(&settings); err != nil {
		return err
	}
	return atomicWriteFile(path, []byte(encodeSettingsTOML(settings)), 0o644)
}

func encodeSettingsTOML(settings Settings) string {
	channels := make([]channelTOMLDocument, 0, len(settings.Channels))
	for _, ch := range settings.Channels {
		name, url := ch.Name, ch.URL
		channels = append(channels, channelTOMLDocument{
			Name:         &name,
			URL:          &url,
			Distribution: ch.Distribution,
			Component:    ch.Component,
			Architecture: ch.Architecture,
			Keyring:      ch.Keyring,
		})
	}
	enabled := append([]string{}, settings.Enabled...)
	if enabled == nil {
		enabled = []string{}
	}
	doc := settingsTOMLDocument{
		Channels: &channels,
		Enabled:  &enabled,
	}
	raw, err := toml.Marshal(doc)
	if err != nil {
		return "channels = []\nenabled = []\n"
	}
	return string(raw)
}

type channelTOMLDocument struct {
	Name         *string `toml:"name"`
	URL          *string `toml:"url"`
	Distribution string  `toml:"distribution"`
	Component    string  `toml:"component"`
	Architecture string  `toml:"architecture"`
	Keyring      string  `toml:"keyring"`
}

type settingsTOMLDocument struct {
	Channels *[]channelTOMLDocument `toml:"channels"`
	Enabled  *[]string              `toml:"enabled"`
}

func normalizeChannelArrayTables(input string) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(input))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	output := make([]string, 0)
	channelTables := make([]map[string]string, 0)
	var current map[string]string
	hasInlineChannels := false
	flush := func() error {
		if current == nil {
			return nil
		}
		if _, ok := current["name"]; !ok {
			return fmt.Errorf("channel table requires name")
		}
		if _, ok := current["url"]; !ok {
			return fmt.Errorf("channel table requires url")
		}
		channelTables = append(channelTables, current)
		current = nil
		return nil
	}
	for scanner.Scan() {
		original := scanner.Text()
		line := strings.TrimSpace(stripTOMLComment(original))
		if line == "" {
			if current == nil {
				output = append(output, original)
			}
			continue
		}
		if line == "[[channels]]" {
			if hasInlineChannels {
				return "", fmt.Errorf("channels cannot mix an array value with [[channels]] tables")
			}
			if err := flush(); err != nil {
				return "", err
			}
			current = map[string]string{}
			continue
		}
		if current != nil {
			key, rawValue, ok := strings.Cut(line, "=")
			if !ok {
				return "", fmt.Errorf("expected key = value in [[channels]] table")
			}
			fieldName := strings.TrimSpace(key)
			if fieldName == "channels" || fieldName == "enabled" {
				if err := flush(); err != nil {
					return "", err
				}
				output = append(output, original)
				if fieldName == "channels" {
					hasInlineChannels = true
				}
				continue
			}
			switch fieldName {
			case "name", "url", "distribution", "component", "architecture":
			default:
				return "", fmt.Errorf("unknown channel field %q", fieldName)
			}
			if _, exists := current[fieldName]; exists {
				return "", fmt.Errorf("duplicate channel field %q", fieldName)
			}
			value, err := parseTOMLString(rawValue)
			if err != nil {
				return "", fmt.Errorf("channel field %s: %w", fieldName, err)
			}
			current[fieldName] = value
			continue
		}
		if strings.HasPrefix(line, "channels ") || strings.HasPrefix(line, "channels=") {
			if len(channelTables) > 0 {
				return "", fmt.Errorf("channels cannot mix an array value with [[channels]] tables")
			}
			hasInlineChannels = true
		}
		output = append(output, original)
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if err := flush(); err != nil {
		return "", err
	}
	if len(channelTables) == 0 {
		return input, nil
	}
	var channels strings.Builder
	channels.WriteString("channels = [\n")
	for _, fields := range channelTables {
		channels.WriteString("  { ")
		keys := []string{"name", "url", "distribution", "component", "architecture"}
		first := true
		for _, key := range keys {
			value, ok := fields[key]
			if !ok {
				continue
			}
			if !first {
				channels.WriteString(", ")
			}
			first = false
			channels.WriteString(key + " = " + strconv.Quote(value))
		}
		channels.WriteString(" },\n")
	}
	channels.WriteString("]\n")
	output = append(output, channels.String())
	return strings.Join(output, "\n"), nil
}

func stripTOMLComment(line string) string {
	quoted, escaped := false, false
	for i, r := range line {
		if escaped {
			escaped = false
			continue
		}
		if quoted && r == '\\' {
			escaped = true
			continue
		}
		if r == '"' {
			quoted = !quoted
			continue
		}
		if r == '#' && !quoted {
			return line[:i]
		}
	}
	return line
}

func parseTOMLString(value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return "", fmt.Errorf("expected basic quoted string")
	}
	return strconv.Unquote(value)
}

func parseSettingsTOML(input string) (Settings, error) {
	normalized, err := normalizeChannelArrayTables(input)
	if err != nil {
		return Settings{}, err
	}
	input = normalized
	settings := Settings{Channels: []Channel{}, Enabled: []string{}}
	var doc settingsTOMLDocument
	dec := toml.NewDecoder(strings.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return settings, err
	}
	if doc.Channels == nil {
		settings.Channels = defaultSettings().Channels
	} else {
		for _, ch := range *doc.Channels {
			if ch.Name == nil || ch.URL == nil {
				return settings, fmt.Errorf("channel requires name and url")
			}
			settings.Channels = append(settings.Channels, Channel{
				Name:         *ch.Name,
				URL:          *ch.URL,
				Distribution: ch.Distribution,
				Component:    ch.Component,
				Architecture: ch.Architecture,
				Keyring:      ch.Keyring,
			})
		}
	}
	if doc.Enabled != nil {
		settings.Enabled = append([]string{}, (*doc.Enabled)...)
	}
	return settings, nil
}

func deriveChannelName(repoURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(repoURL))
	if err == nil && (strings.EqualFold(parsed.Hostname(), "pypi.org") || strings.HasSuffix(strings.ToLower(parsed.Hostname()), ".pypi.org")) {
		return "pypi"
	}
	if err == nil {
		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		if len(parts) > 0 && parts[len(parts)-1] != "" {
			last := strings.TrimSuffix(parts[len(parts)-1], ".git")
			if index := strings.IndexAny(last, ".:"); index >= 0 {
				last = last[:index]
			}
			if last != "" {
				return last
			}
		}
		host := parsed.Hostname()
		if host != "" {
			label := strings.Split(host, ".")[0]
			if label != "" {
				return label
			}
		}
	}
	return "channel"
}

func channelInstallMany(paths AppPaths, repoURLs []string) error {
	return channelInstallManyWithKeyring(paths, repoURLs, "")
}

func channelInstallManyWithKeyring(paths AppPaths, repoURLs []string, keyring string) error {
	if len(repoURLs) == 0 {
		return appError("missing_args", "at least one channel URL is required")
	}
	settings, err := loadSettings(paths)
	if err != nil {
		return err
	}
	known := make(map[string]string, len(settings.Channels)+len(repoURLs))
	existing := make(map[string]bool, len(settings.Channels))
	for _, ch := range settings.Channels {
		known[ch.Name] = ch.URL
		existing[ch.Name] = true
	}
	requested := map[string]bool{}
	toAdd := make([]Channel, 0, len(repoURLs))
	for _, repoURL := range repoURLs {
		repoURL = strings.TrimSpace(repoURL)
		if repoURL == "" {
			return appError("invalid_config", "channel URL cannot be empty")
		}
		name := deriveChannelName(repoURL)
		if existingURL, exists := known[name]; exists {
			if !existing[name] && existingURL == repoURL && requested[name] {
				continue // Repeated identical URLs in one request are harmless.
			}
			return appError("channel_already_exists", name)
		}
		known[name] = repoURL
		requested[name] = true
		toAdd = append(toAdd, defaultAPTChannel(Channel{Name: name, URL: repoURL, Keyring: strings.TrimSpace(keyring)}))
	}
	settings.Channels = append(settings.Channels, toAdd...)
	if err := normalizeSettings(&settings); err != nil {
		return err
	}
	return writeChannels(paths.Channels, settings.Channels)
}
func channelRemoveMany(paths AppPaths, names []string) error {
	if len(names) == 0 {
		return appError("missing_args", "at least one channel name is required")
	}
	settings, err := loadSettings(paths)
	if err != nil {
		return err
	}
	requested := make(map[string]bool, len(names))
	available := make(map[string]bool, len(settings.Channels))
	for _, ch := range settings.Channels {
		available[ch.Name] = true
	}
	for _, name := range names {
		if !available[name] {
			return appError("channel_not_found", name)
		}
		requested[name] = true
	}
	updated := make([]Channel, 0, len(settings.Channels))
	for _, ch := range settings.Channels {
		if !requested[ch.Name] {
			updated = append(updated, ch)
		}
	}
	settings.Channels = updated
	if err := normalizeSettings(&settings); err != nil {
		return err
	}
	return writeChannels(paths.Channels, settings.Channels)
}

func mergeProfileEnabled(primary, legacy []string) []string {
	merged := append([]string(nil), primary...)
	seen := map[string]bool{}
	for _, spec := range primary {
		name, _, err := parseStoredPackageVersion(spec)
		if err == nil {
			seen[normalizePackageName(name)] = true
		}
	}
	for _, spec := range legacy {
		name, _, err := parseStoredPackageVersion(spec)
		if err != nil || seen[normalizePackageName(name)] {
			continue
		}
		merged = append(merged, spec)
		seen[normalizePackageName(name)] = true
	}
	return merged
}
