package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/oversonv/snowman/internal/console"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/profilefiles"
	"github.com/oversonv/snowman/internal/settingsformat"
	"github.com/oversonv/snowman/internal/store"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

// warningSinkStack holds the sinks installed via SetWarningSink; the
// top (last) entry receives config-layer warnings instead of the default
// stderr writer below. The CLI installs its own reportWarning
// (internal/cli/output.go) for the duration of an invocation so that
// config-layer warnings have a single renderer in the CLI path. Scope
// note (QUAL-11 police V3): this is a config-layer claim only -- other
// layers keep their own direct-stderr warnings by layering/import
// constraints (repository cache-save warning in repository/spkg, settingsformat
// warnings, repository configuration warning) and are not routed through this sink.
// Embedding callers and tests may install their own sink to capture
// warnings without swapping the process-global os.Stderr (QUAL-11
// pocket 1). The default writer is unchanged byte-for-byte for callers
// that install nothing.
type warningSinkEntry struct {
	id   uint64
	sink func(string)
}

var (
	warningSinkMu    sync.Mutex
	warningSinkStack []warningSinkEntry
	warningSinkSeq   uint64
)

// SetWarningSink installs sink as the recipient of config-layer warnings
// and returns a restore function. A nil sink shadows earlier sinks and
// selects the default stderr writer until restored.
//
// Restore semantics (QUAL-11 police V1): installs form a stack and each
// restore removes its own entry wherever it sits, so restores are safe
// out of order and concurrently -- e.g. installs A then B, restoreA()
// first leaves B current, and restoreB() then returns to the default
// (A already removed). Restore is also idempotent: calling it more than
// once is a no-op. The previously unconditional `warningSink = previous`
// assignment could leak a stale sink after non-LIFO or concurrent
// restores; removal-by-identity cannot.
func SetWarningSink(sink func(string)) (restore func()) {
	warningSinkMu.Lock()
	warningSinkSeq++
	id := warningSinkSeq
	warningSinkStack = append(warningSinkStack, warningSinkEntry{id: id, sink: sink})
	warningSinkMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			warningSinkMu.Lock()
			defer warningSinkMu.Unlock()
			for i, entry := range warningSinkStack {
				if entry.id == id {
					warningSinkStack = append(warningSinkStack[:i], warningSinkStack[i+1:]...)
					return
				}
			}
		})
	}
}

// loadWarningSeen dedupes load-time warnings within one invocation:
// a single CLI run loads the profile more than once (bootstrap +
// gate re-reads), and identical warnings must not repeat.
var loadWarningSeen = map[string]bool{}

// ResetLoadWarnings clears load-time warning dedupe. Called once per
// process by Bootstrap; tests calling loaders directly get a fresh
// slate by calling it themselves.
func ResetLoadWarnings() {
	loadWarningSeen = map[string]bool{}
}

func reportLoadWarningOnce(key, message string) {
	if loadWarningSeen[key] {
		return
	}
	loadWarningSeen[key] = true
	reportWarning(message)
}

func reportWarning(message string) {
	warningSinkMu.Lock()
	var sink func(string)
	if n := len(warningSinkStack); n > 0 {
		sink = warningSinkStack[n-1].sink
	}
	warningSinkMu.Unlock()
	if sink != nil {
		sink(message)
		return
	}
	console.RenderWarningTree(os.Stderr, message, "", "", console.ColorsEnabled(os.Stderr))
}

// ReportWarning writes a user-facing warning to stderr. Exported for
// app, which owns profile lifecycle orchestration since ARCH-01/11 and
// needs the same legacy-entry migration warning config emits.
func ReportWarning(message string) { reportWarning(message) }

func ProfileFilename(name string) (string, error) {
	return profilefiles.Filename(name)
}

func ProfilePath(paths platform.AppPaths, filename string) (string, error) {
	return profilefiles.ProfilePath(paths.Profiles, filename)
}

func ReadOptionalProfileLock(paths platform.AppPaths) (string, bool, error) {
	info, err := os.Lstat(paths.ProfilesLock)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, apperrors.New("io_error", err.Error())
	}
	if !info.Mode().IsRegular() {
		return "", true, apperrors.New("invalid_config", "profiles.lock must be a regular file")
	}
	raw, err := os.ReadFile(paths.ProfilesLock)
	if err != nil {
		return "", false, apperrors.New("io_error", err.Error())
	}
	filename := strings.TrimSpace(string(raw))
	if _, err := ProfilePath(paths, filename); err != nil {
		return "", true, apperrors.New("invalid_config", "profiles.lock contains an invalid profile filename")
	}
	return filename, true, nil
}

func ReadProfileLock(paths platform.AppPaths) (string, error) {
	filename, exists, err := ReadOptionalProfileLock(paths)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", apperrors.New("invalid_config", "profiles.lock is missing")
	}
	info, err := os.Lstat(filepath.Join(paths.Profiles, filename))
	if err != nil || !info.Mode().IsRegular() {
		return "", apperrors.New("invalid_config", "profiles.lock references a missing profile: "+filename)
	}
	return filename, nil
}

func ReadCurrentProfile(paths platform.AppPaths) (string, error) {
	filename, err := ReadCurrentProfileSelection(paths)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(filepath.Join(paths.Profiles, filename))
	if err != nil || !info.Mode().IsRegular() {
		return "", apperrors.New("invalid_config", "current profile does not exist: "+filename)
	}
	return filename, nil
}

// ReadCurrentProfileSelection validates the marker's filename without
// requiring the selected declaration file to exist. The sealed generation
// remains the source of installed state while a missing declaration is
// repaired or replaced.
func ReadCurrentProfileSelection(paths platform.AppPaths) (string, error) {
	info, err := os.Lstat(paths.CurrentProfile)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", err
		}
		filename, exists, lockErr := ReadOptionalProfileLock(paths)
		if lockErr != nil {
			return "", lockErr
		}
		if exists {
			if _, err := ProfilePath(paths, filename); err != nil {
				return "", apperrors.New("invalid_config", "profiles.lock contains an invalid profile filename")
			}
			return filename, nil
		}
		return "default.toml", nil
	}
	if !info.Mode().IsRegular() {
		return "", apperrors.New("invalid_config", "current profile marker must be a regular file")
	}
	raw, err := os.ReadFile(paths.CurrentProfile)
	if err != nil {
		return "", err
	}
	filename := strings.TrimSpace(string(raw))
	if _, err := ProfilePath(paths, filename); err != nil {
		return "", apperrors.New("invalid_config", "current profile marker contains an invalid filename")
	}
	return filename, nil
}

// readProfileEnabled parses a profile file's enabled list. The strict
// form (allowMissing=false, LoadProfileSettings) requires a regular,
// readable file; the read-only form treats a missing profile as an empty
// enabled list (synthesized default) and returns other read errors raw.
// Parse errors are invalid_config "<filename>: ..." in both forms, and
// unknown keys warn (INT-13) inside ParseProfileTOML in both forms.
func readProfileEnabled(path, filename string, allowMissing bool) ([]string, error) {
	if allowMissing {
		raw, err := os.ReadFile(path)
		if err == nil {
			enabled, err := settingsformat.ParseProfileTOML(string(raw))
			if err != nil {
				return nil, apperrors.New("invalid_config", filename+": "+err.Error())
			}
			return enabled, nil
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
		return []string{}, nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, apperrors.New("invalid_config", "profile must be a regular file: "+filename)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, apperrors.New("invalid_config", "profile cannot be read: "+filename)
	}
	enabled, err := settingsformat.ParseProfileTOML(string(raw))
	if err != nil {
		return nil, apperrors.New("invalid_config", filename+": "+err.Error())
	}
	return enabled, nil
}

func LoadProfileSettings(paths platform.AppPaths, filename string) (domain.Settings, error) {
	return loadProfileSettings(paths, filename, false)
}

// LoadProfileSettingsDeferred loads channels strictly but uses the sealed
// current generation when the declaration is missing or cannot be parsed.
// Only profiles update applies the declaration and must reject its error.
func LoadProfileSettingsDeferred(paths platform.AppPaths, filename string) (domain.Settings, error) {
	return loadProfileSettings(paths, filename, true)
}

func loadProfileSettings(paths platform.AppPaths, filename string, deferDeclarationErrors bool) (domain.Settings, error) {
	path, err := ProfilePath(paths, filename)
	if err != nil {
		return domain.Settings{}, err
	}
	channels, exists, err := ReadChannels(paths.Channels)
	if err != nil {
		return domain.Settings{}, err
	}
	if !exists {
		return domain.Settings{}, apperrors.New("invalid_config", "channels.json is missing")
	}
	info, statErr := os.Lstat(path)
	missing := os.IsNotExist(statErr)
	if statErr != nil && !missing {
		return domain.Settings{}, apperrors.Wrap("io_error", "inspect profile declaration", statErr)
	}
	if missing && !deferDeclarationErrors {
		return domain.Settings{}, apperrors.New("invalid_config", "profile must be a regular file: "+filename)
	}
	if !missing && !info.Mode().IsRegular() {
		return domain.Settings{}, apperrors.New("invalid_config", "profile must be a regular file: "+filename)
	}
	var enabled []string
	var declarationErr error
	if missing {
		enabled = []string{}
	} else {
		enabled, declarationErr = readProfileEnabled(path, filename, false)
		if declarationErr != nil && (!deferDeclarationErrors || !isProfileParseError(declarationErr, filename)) {
			return domain.Settings{}, declarationErr
		}
	}
	settings := domain.Settings{Channels: channels, Enabled: enabled, ProfileName: filename, ProfilePath: path, ProfileMissing: missing}
	if deferDeclarationErrors {
		settings.GenerationID, err = profilefiles.ReadCurrentID(paths.Profiles, filename)
	} else {
		settings.GenerationID, err = profilefiles.ReadCurrent(paths.Profiles, filename)
	}
	if err != nil {
		return domain.Settings{}, err
	}
	if declarationErr != nil || missing {
		settings.ProfileDeclarationError = ""
		if declarationErr != nil {
			settings.ProfileDeclarationError = declarationErr.Error()
		}
		if err := useSealedGeneration(paths, &settings); err != nil {
			return domain.Settings{}, err
		}
		return settings, nil
	}
	warnConflictingProfilePackages(filename, enabled)
	originalEnabled := append([]string(nil), settings.Enabled...)
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		if deferDeclarationErrors && isEnabledDeclarationError(err) {
			settings.ProfileDeclarationError = path + ": " + err.Error()
			if err := useSealedGeneration(paths, &settings); err != nil {
				return domain.Settings{}, err
			}
			return settings, nil
		}
		return domain.Settings{}, err
	}
	settings.EnabledNeedsNormalization = !store.SameStrings(originalEnabled, settings.Enabled)
	return settings, nil
}

func isEnabledDeclarationError(err error) bool {
	appErr, ok := apperrors.As(err)
	return ok && appErr.Code == "invalid_config" && strings.Contains(appErr.Detail, "enabled entry")
}

func isProfileParseError(err error, filename string) bool {
	appErr, ok := apperrors.As(err)
	return ok && appErr.Code == "invalid_config" && strings.HasPrefix(appErr.Detail, filename+": ")
}

func isDeferredProfileDeclarationError(err error, filename string) bool {
	return isProfileParseError(err, filename) || isEnabledDeclarationError(err)
}

func useSealedGeneration(paths platform.AppPaths, settings *domain.Settings) error {
	settings.Enabled = []string{}
	if settings.GenerationID == "" {
		return nil
	}
	manifestPath, err := profilefiles.ManifestPath(paths.Profiles, settings.ProfileName, settings.GenerationID)
	if err != nil {
		return err
	}
	generation, err := profilefiles.ReadManifest(manifestPath, settings.ProfileName, settings.GenerationID)
	if err != nil {
		return err
	}
	settings.Enabled = append([]string(nil), generation.Enabled...)
	return settingsformat.NormalizeSettings(settings)
}

func warnConflictingProfilePackages(profile string, enabled []string) {
	packageNames := map[string]string{}
	versionsByPackage := map[string][]string{}
	duplicatesByPackage := map[string][]string{}
	for _, spec := range enabled {
		// Ingest boundary (LEG-03): parse tolerantly so a legacy
		// name==version entry still participates in conflict warnings
		// before NormalizeSettings migrates it.
		canonical, _, err := pkgversion.CanonicalizeStoredSpec(spec)
		if err != nil {
			continue
		}
		name, version, err := pkgversion.ParseStoredPackageVersion(canonical)
		if err != nil {
			continue
		}
		key := pkgversion.NormalizePackageName(name)
		if _, exists := packageNames[key]; !exists {
			packageNames[key] = name
		}
		seenVersion := false
		for _, previous := range versionsByPackage[key] {
			if pkgversion.Equal(previous, version) {
				seenVersion = true
				duplicateWarned := false
				for _, duplicate := range duplicatesByPackage[key] {
					if pkgversion.Equal(duplicate, previous) {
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
				comparison, err := pkgversion.Compare(versions[i], versions[j])
				return err == nil && comparison < 0
			})
			older := make([]string, 0, len(versions)-1)
			for _, version := range versions[:len(versions)-1] {
				older = append(older, pkgversion.FormatPackageVersion(packageNames[key], version))
			}
			newer := pkgversion.FormatPackageVersion(packageNames[key], versions[len(versions)-1])
			reportLoadWarningOnce("conflict:"+profile+":"+packageNames[key], fmt.Sprintf("profile %s contains conflicting versions for %s: %s; newer version %s takes priority", profile, packageNames[key], strings.Join(older, ", "), newer))
		}
		for _, version := range duplicatesByPackage[key] {
			reportLoadWarningOnce("repeat:"+profile+":"+pkgversion.FormatPackageVersion(packageNames[key], version), fmt.Sprintf("profile %s repeats %s; duplicate entry will be ignored", profile, pkgversion.FormatPackageVersion(packageNames[key], version)))
		}
	}
}

func WriteProfile(paths platform.AppPaths, filename string, enabled []string) error {
	path, err := ProfilePath(paths, filename)
	if err != nil {
		return err
	}
	settings := domain.Settings{Channels: []domain.Channel{}, Enabled: enabled}
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		return err
	}
	return platform.AtomicWriteFile(path, []byte(settingsformat.EncodeProfileTOML(settings.Enabled)), 0o644)
}

func writeProfileLock(paths platform.AppPaths, filename string) error {
	if _, err := ProfilePath(paths, filename); err != nil {
		return err
	}
	return platform.AtomicWriteFile(paths.ProfilesLock, []byte(filename+"\n"), 0o600)
}

func ListProfileFilenames(paths platform.AppPaths) ([]string, error) {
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
			if _, err := ProfilePath(paths, entry.Name()); err == nil {
				filenames = append(filenames, entry.Name())
			}
		}
	}
	sort.Strings(filenames)
	return filenames, nil
}

func newestProfile(paths platform.AppPaths, filenames []string) string {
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
