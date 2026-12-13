package snowman

import (
	"fmt"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/store"
	toml "github.com/oversonv/snowman/internal/toml"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var profileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func profileFilename(name string) (string, error) {
	return profilefiles.Filename(name)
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
	settings.EnabledNeedsNormalization = !store.SameStrings(originalEnabled, settings.Enabled)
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

func parseProfileTOML(input string) ([]string, error) {
	doc, err := toml.Parse(input)
	if err != nil {
		return nil, err
	}
	if err := tomlRejectUnknownKeys(doc, "profile"); err != nil {
		return nil, err
	}
	profile, ok := doc["profile"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("profile.enabled must be a TOML array")
	}
	if err := tomlRejectUnknownKeys(profile, "enabled"); err != nil {
		return nil, err
	}
	enabled, ok := tomlStringArray(profile["enabled"])
	if !ok {
		return nil, fmt.Errorf("profile.enabled must be a TOML array")
	}
	return enabled, nil
}

func encodeProfileTOML(enabled []string) string {
	if enabled == nil {
		enabled = []string{}
	}
	return "[profile]\nenabled = " + toml.QuoteArray(enabled) + "\n"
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

func tomlRejectUnknownKeys(values map[string]any, allowed ...string) error {
	known := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		known[key] = true
	}
	for key := range values {
		if !known[key] {
			return fmt.Errorf("unknown TOML field %q", key)
		}
	}
	return nil
}

func tomlString(values map[string]any, key string) (string, bool) {
	value, exists := values[key]
	if !exists {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func tomlStringArray(value any) ([]string, bool) {
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	result := make([]string, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		result[i] = text
	}
	return result, true
}

func sortStrings(values []string) { sort.Strings(values) }
