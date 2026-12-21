package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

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
		if name, _, ok := storedSpecName(spec); ok {
			seen[pkgversion.NormalizePackageName(name)] = true
		}
	}
	for _, spec := range legacy {
		name, _, ok := storedSpecName(spec)
		if !ok {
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

// readLegacySettings reads the legacy settings.toml, if present. A
// non-not-exist read error is returned unwrapped (callers wrap as they did
// historically: the read-only loader returns it raw, EnsureConfiguration
// wraps it as io_error); a parse error is already invalid_config.
func readLegacySettings(paths platform.AppPaths) (domain.Settings, bool, error) {
	raw, err := os.ReadFile(paths.Settings)
	if err != nil {
		if os.IsNotExist(err) {
			return domain.Settings{}, false, nil
		}
		return domain.Settings{}, false, err
	}
	if strings.TrimSpace(string(raw)) == "enabled = true" {
		return settingsformat.DefaultSettings(), true, nil
	}
	legacy, err := settingsformat.ParseSettingsTOML(string(raw))
	if err != nil {
		return domain.Settings{}, true, apperrors.New("invalid_config", err.Error())
	}
	return legacy, true, nil
}

// channelPairKey identifies a channel by trimmed name+URL for
// before/after merge comparison (NormalizeSettings may fill other
// fields, but never rewrites name/URL identity).
func channelPairKey(channel domain.Channel) string {
	return strings.TrimSpace(channel.Name) + "\x00" + strings.TrimSpace(channel.URL)
}

// channelForRefreshComparison returns a copy of channel with the same
// field defaults/effects NormalizeSettings applies (trimming, keyring
// env/~ expansion and cleaning, domain.DefaultChannel fills), so a
// persisted entry can be compared to a raw DefaultSettings entry without
// a spurious difference on every load. Name case is preserved: a
// differently-cased default name counts as different and is canonicalized
// when the entry is replaced.
func channelForRefreshComparison(channel domain.Channel) domain.Channel {
	channel.Name = strings.TrimSpace(channel.Name)
	channel.URL = strings.TrimSpace(channel.URL)
	channel.Distribution = strings.TrimSpace(channel.Distribution)
	channel.Component = strings.TrimSpace(channel.Component)
	channel.Architecture = strings.TrimSpace(channel.Architecture)
	channel.Format = strings.TrimSpace(channel.Format)
	channel.Keyring = os.ExpandEnv(strings.TrimSpace(channel.Keyring))
	if strings.HasPrefix(channel.Keyring, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			channel.Keyring = filepath.Join(home, channel.Keyring[2:])
		}
	}
	if channel.Keyring != "" && filepath.IsAbs(channel.Keyring) {
		channel.Keyring = filepath.Clean(channel.Keyring)
	}
	return domain.DefaultChannel(channel)
}

// defaultChannelPredecessors maps a default channel name to the legacy
// predecessor name it supersedes (rename-in-place migration: the default
// channel was renamed "snowpkg" → "spkg"). A predecessor entry counts as
// the same default channel — but ONLY when no exact-name entry exists:
// with both present the exact entry is refreshed and the legacy one is
// left untouched (duplicate same-repo channels are tolerable; the loader
// serves both).
var defaultChannelPredecessors = map[string]string{
	"spkg": "snowpkg",
}

// refreshDefaultChannels applies the default-channel refresh rule over
// settingsformat.DefaultSettings().Channels: defaults are authoritative
// by (case-insensitive, trimmed) name. For each default: absent → append;
// present → replace that entry in place (same slice position) when any
// field differs from the default; identical → no-op. A legacy
// predecessor entry (see defaultChannelPredecessors) is claimed only
// when the default's exact name is absent: it is renamed in place (its
// Name becomes the default's name, position preserved) and overwritten
// with the default fields. Entries whose name matches no default are
// never deleted or altered, and there is no
// tombstone: a removed default channel is re-appended on next load
// (accepted design, as with the former snowpkg-only append). Only the
// first folded-name match is replaced; any further duplicates are left
// for NormalizeSettings' existing dedupe (exact trimmed-name, first
// wins) rather than inventing new dropping here. The returned bool
// reports whether any append or overwrite-with-difference happened
// (defaultsChanged), which callers use as a channels.json write trigger
// on writable paths. A rename-in-place counts as changed.
func refreshDefaultChannels(channels []domain.Channel) ([]domain.Channel, bool) {
	changed := false
	for _, def := range settingsformat.DefaultSettings().Channels {
		exact, alias := -1, -1
		for i := range channels {
			name := strings.TrimSpace(channels[i].Name)
			if strings.EqualFold(name, def.Name) {
				if exact < 0 {
					exact = i
				}
				continue
			}
			if alias < 0 {
				if pred, ok := defaultChannelPredecessors[def.Name]; ok && strings.EqualFold(name, pred) {
					alias = i
				}
			}
		}
		switch {
		case exact >= 0:
			if channelForRefreshComparison(channels[exact]) != channelForRefreshComparison(def) {
				channels[exact] = def
				changed = true
			}
		case alias >= 0:
			// Rename-in-place: the legacy predecessor is this default
			// channel under its old name — claim it (position and any
			// other channels preserved) and overwrite with the default.
			// The Name itself always differs, so this counts as changed.
			channels[alias] = def
			changed = true
		default:
			channels = append(channels, def)
			changed = true
		}
	}
	return channels, changed
}

// channelsWithLegacyMerge resolves channels.json merged (in memory only)
// with any legacy settings.toml channels, exactly as both the read-only
// loader and EnsureConfiguration historically did inline: synthesized
// defaults when channels.json is absent, legacy-first merge in that case
// (which decides order and which non-default channels survive), then the
// default-refresh pass (refreshDefaultChannels), and a channels-only
// NormalizeSettings. It returns whether channels.json existed, whether
// the legacy file actually contributed a surviving channel (a merged
// name+URL pair that was not already present before the legacy merge —
// so an empty legacy channels list, a legacy channel dropped as a
// duplicate, or defaults identical to the synthesized defaults do not
// count; computed on the pre-refresh merged list so the refresh pass
// neither fabricates nor erases a legacy contribution), and whether the
// default-refresh pass changed anything (defaultsChanged). Writing it
// back remains the caller's decision.
func channelsWithLegacyMerge(paths platform.AppPaths, legacy domain.Settings, legacyExists bool) ([]domain.Channel, bool, bool, bool, error) {
	channels, exists, err := ReadChannels(paths.Channels)
	if err != nil {
		return nil, exists, false, false, err
	}
	if !exists {
		channels = settingsformat.DefaultSettings().Channels
	}
	preMergePairs := map[string]bool{}
	if legacyExists {
		for _, channel := range channels {
			preMergePairs[channelPairKey(channel)] = true
		}
	}
	if legacyExists && !exists {
		// Legacy-first merge: an explicitly configured legacy channel
		// decides position and survives the merge over the synthesized
		// defaults copy (warnDroppedMergedChannels reports that dropped
		// copy). The default-refresh pass below then runs afterwards and
		// is authoritative for names matching a default channel: a
		// same-name legacy entry keeps its position but its fields are
		// replaced by the current default. This is deliberate — the
		// relocation rule (a hardcoded default URL dies/moves, every
		// stale same-name entry must heal) applies uniformly regardless
		// of whether the entry came from channels.json or legacy
		// settings.toml. Non-default legacy channels are untouched.
		warnDroppedMergedChannels(legacy.Channels, channels)
		channels = mergeChannels(legacy.Channels, channels)
	} else if legacyExists {
		warnDroppedMergedChannels(channels, legacy.Channels)
		channels = mergeChannels(channels, legacy.Channels)
	}
	// Normalize the merged list first so `contributed` describes the
	// legacy merge result (see doc comment) and the refresh comparison
	// runs in normalized space. Refreshing can only replace an entry in
	// place or append an absent default, so the second Normalize below
	// cannot re-warn about duplicates the first pass already dropped.
	channelSettings := domain.Settings{Channels: channels, Enabled: []string{}}
	if err := settingsformat.NormalizeSettings(&channelSettings); err != nil {
		return nil, exists, false, false, err
	}
	contributed := false
	if legacyExists {
		for _, channel := range channelSettings.Channels {
			if !preMergePairs[channelPairKey(channel)] {
				contributed = true
				break
			}
		}
	}
	// Default-channel refresh (generalizes the former snowpkg-only
	// append-if-absent): defaults are authoritative by name — absent
	// defaults are appended, present same-name entries are replaced in
	// place when any field differs, non-default entries are untouched.
	// See refreshDefaultChannels for the full rule.
	refreshed, defaultsChanged := refreshDefaultChannels(channelSettings.Channels)
	channelSettings.Channels = refreshed
	if err := settingsformat.NormalizeSettings(&channelSettings); err != nil {
		return nil, exists, false, false, err
	}
	return channelSettings.Channels, exists, contributed, defaultsChanged, nil
}

// enabledSpecKey identifies a stored enabled entry by normalized package
// name + version, so legacy forms (e.g. name==version) compare equal to
// their normalized name#version form in the final settings.
func enabledSpecKey(spec string) (string, bool) {
	name, version, err := pkgversion.ParseStoredPackageVersion(spec)
	if err != nil {
		return "", false
	}
	return pkgversion.NormalizePackageName(name) + "\x00" + version, true
}

// legacyEnabledContributed reports whether any legacy enabled entry
// survived into the final enabled list without already being present (as
// the same name+version) before the legacy merge — i.e. the legacy file
// actually added an entry, rather than merely duplicating the profile's.
func legacyEnabledContributed(before, legacyEnabled, final []string) bool {
	beforeKeys := map[string]bool{}
	for _, spec := range before {
		if key, ok := enabledSpecKey(spec); ok {
			beforeKeys[key] = true
		}
	}
	finalKeys := map[string]bool{}
	for _, spec := range final {
		if key, ok := enabledSpecKey(spec); ok {
			finalKeys[key] = true
		}
	}
	for _, spec := range legacyEnabled {
		key, ok := enabledSpecKey(spec)
		if ok && finalKeys[key] && !beforeKeys[key] {
			return true
		}
	}
	return false
}

// legacyDeprecationWarned deduplicates the LEG-01 deprecation warning per
// process, keyed by cleaned legacy settings path. A single CLI invocation
// can re-enter the read-only loader several times (cli.go load plus
// app-layer reloads on dry-run install/update/remove), so gating on
// legacyExists alone would print the identical line 2-3x per invocation.
var legacyDeprecationWarned = struct {
	sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

// warnLegacySettingsDeprecatedOnce emits the LEG-01 deprecation warning
// the first time a given legacy settings file is seen contributing to a
// read-only load in this process; later loads of the same file are silent.
func warnLegacySettingsDeprecatedOnce(path string) {
	key := filepath.Clean(path)
	legacyDeprecationWarned.Lock()
	if legacyDeprecationWarned.seen[key] {
		legacyDeprecationWarned.Unlock()
		return
	}
	legacyDeprecationWarned.seen[key] = true
	legacyDeprecationWarned.Unlock()
	reportWarning(fmt.Sprintf("deprecated legacy settings file %s: its channels/enabled were merged in memory by this read-only load; legacy settings.toml support will be removed in the next major version — run a writable command to migrate it into profiles/channels.json and archive it", path))
}

// resetLegacySettingsDeprecationWarnings clears the warn-once dedupe set.
// Test seam only (in-package tests): production CLI processes are
// one-shot, so per-process-once equals once-per-invocation there.
func resetLegacySettingsDeprecationWarnings() {
	legacyDeprecationWarned.Lock()
	defer legacyDeprecationWarned.Unlock()
	legacyDeprecationWarned.seen = map[string]bool{}
}

// mergeLegacyEnabledWarned merges legacy enabled entries into enabled,
// warning about each legacy entry dropped as a duplicate.
func mergeLegacyEnabledWarned(enabled, legacy []string) []string {
	warnDroppedMergedEnabled(enabled, legacy)
	return mergeProfileEnabled(enabled, legacy)
}

// mergeLegacyIntoProfileFile folds legacy enabled entries into the named
// profile on disk (EnsureConfiguration migration). It intentionally uses
// the strict LoadProfileSettings, so conflicting-version warnings fire on
// the pre-merge profile entries as before; the read-only loader instead
// merges in memory first and warns on the merged set.
func mergeLegacyIntoProfileFile(paths platform.AppPaths, filename string, legacy domain.Settings) error {
	settings, err := LoadProfileSettings(paths, filename)
	if err != nil {
		return err
	}
	settings.Enabled = mergeLegacyEnabledWarned(settings.Enabled, legacy.Enabled)
	return WriteProfile(paths, filename, settings.Enabled)
}

func CloneSettings(settings domain.Settings) domain.Settings {
	return domain.Settings{
		Channels:                  append([]domain.Channel(nil), settings.Channels...),
		Enabled:                   append([]string(nil), settings.Enabled...),
		ProfileName:               settings.ProfileName,
		ProfilePath:               settings.ProfilePath,
		GenerationID:              settings.GenerationID,
		EnabledNeedsNormalization: settings.EnabledNeedsNormalization,
		ProfileDeclarationError:   settings.ProfileDeclarationError,
		ProfileMissing:            settings.ProfileMissing,
	}
}

func SetEnabledPackage(settings *domain.Settings, name, version string) error {
	return SetEnabledPackageQualified(settings, name, version, "")
}

// SetEnabledPackageQualified is SetEnabledPackage with an optional
// channel qualification: a non-empty channel stores the canonical
// qualified entry <channel>#<name>#<version>, replacing any existing
// entry for the same normalized name (qualified or legacy).
func SetEnabledPackageQualified(settings *domain.Settings, name, version, channel string) error {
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
	updated = append(updated, pkgversion.FormatStoredSpec(channel, name, version))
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
	filename, err := ReadCurrentProfileSelection(paths)
	if err != nil {
		return domain.Settings{}, err
	}
	return LoadProfileSettingsDeferred(paths, filename)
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
	filename, exists, err := ReadOptionalProfileLock(paths)
	if err != nil {
		return domain.Settings{}, err
	}
	if !exists {
		return domain.Settings{}, apperrors.New("invalid_config", "profiles.lock is missing")
	}
	return LoadProfileSettingsDeferred(paths, filename)
}

func LoadNamedSettings(paths platform.AppPaths, name string) (domain.Settings, error) {
	return LoadNamedSettingsWithOptions(paths, name, false)
}

func LoadNamedSettingsWithOptions(paths platform.AppPaths, name string, dryRun bool) (domain.Settings, error) {
	filename, err := ProfileFilename(name)
	if err != nil {
		return domain.Settings{}, err
	}
	if dryRun {
		return loadSettingsReadOnly(paths, name)
	}
	if err := EnsureConfiguration(paths); err != nil {
		return domain.Settings{}, err
	}
	path, err := ProfilePath(paths, filename)
	if err != nil {
		return domain.Settings{}, err
	}
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return LoadProfileSettings(paths, filename)
		}
		return domain.Settings{}, apperrors.Wrap("io_error", "inspect profile declaration", err)
	}
	return LoadProfileSettingsDeferred(paths, filename)
}

// LoadEnvironmentSettings selects the profile targeted by env commands.
// An omitted name means the currently loaded profile; an explicit name does
// not change which profile is loaded.
func loadSettingsReadOnly(paths platform.AppPaths, requested string) (domain.Settings, error) {
	legacy, legacyExists, err := readLegacySettings(paths)
	if err != nil {
		return domain.Settings{}, err
	}
	channels, _, legacyChannelsContributed, _, err := channelsWithLegacyMerge(paths, legacy, legacyExists)
	if err != nil {
		return domain.Settings{}, err
	}

	filename := strings.TrimSpace(requested)
	selectedByMarkerOrLock := false
	if filename == "" || filename == "@default" {
		if filename == "" {
			if raw, readErr := os.ReadFile(paths.CurrentProfile); readErr == nil {
				filename = strings.TrimSpace(string(raw))
				selectedByMarkerOrLock = filename != ""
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
				selectedByMarkerOrLock = true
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
	enabled, err := readProfileEnabled(path, filename, true)
	declarationErr := err
	if err != nil && !isProfileParseError(err, filename) {
		return domain.Settings{}, err
	}
	_, statErr := os.Lstat(path)
	selectedMissing := selectedByMarkerOrLock && os.IsNotExist(statErr)
	enabledBeforeLegacyMerge := enabled
	if legacyExists && declarationErr == nil && !selectedMissing {
		enabled = mergeLegacyEnabledWarned(enabled, legacy.Enabled)
	}
	settings := domain.Settings{Channels: channels, Enabled: enabled, ProfileName: filename, ProfilePath: path, ProfileMissing: selectedMissing}
	// Intentional divergence from LoadProfileSettings: the read-only
	// loader reads the generation pointer raw (no ID/manifest validation
	// via profilefiles.ReadCurrent) and never errors on a missing one.
	if raw, markerErr := os.ReadFile(filepath.Join(paths.Profiles, strings.TrimSuffix(filename, ".toml"), ".generation")); markerErr == nil {
		settings.GenerationID = strings.TrimSpace(string(raw))
	} else if !os.IsNotExist(markerErr) {
		return domain.Settings{}, markerErr
	}
	if declarationErr != nil || settings.ProfileMissing {
		if declarationErr != nil {
			settings.ProfileDeclarationError = declarationErr.Error()
		}
		if err := useSealedGeneration(paths, &settings); err != nil {
			return domain.Settings{}, err
		}
		return settings, nil
	}
	warnConflictingProfilePackages(filename, settings.Enabled)
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		if !isEnabledDeclarationError(err) {
			return domain.Settings{}, err
		}
		settings.ProfileDeclarationError = path + ": " + err.Error()
		if err := useSealedGeneration(paths, &settings); err != nil {
			return domain.Settings{}, err
		}
		return settings, nil
	}
	if legacyExists && (legacyChannelsContributed || legacyEnabledContributed(enabledBeforeLegacyMerge, legacy.Enabled, settings.Enabled)) {
		// LEG-01 sunset: the read-only loader merges legacy settings.toml
		// in memory but never migrates it, so without this warning the
		// merge would stay reachable indefinitely and silently. Warn only
		// when this load actually contributed legacy channels/enabled (an
		// empty or fully-duplicated legacy file merges nothing), at most
		// once per process per file (dry-run flows reload settings in the
		// app layer); removal is scheduled for the next major version. The
		// writable path needs no warning: it migrates and archives the
		// file (see EnsureConfiguration).
		warnLegacySettingsDeprecatedOnce(paths.Settings)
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

	legacy, legacyExists, err := readLegacySettings(paths)
	if err != nil {
		if _, ok := apperrors.As(err); ok {
			return err // parse error, already invalid_config
		}
		return apperrors.New("io_error", err.Error())
	}

	channels, channelsExist, _, defaultsChanged, err := channelsWithLegacyMerge(paths, legacy, legacyExists)
	if err != nil {
		return err
	}
	if !channelsExist || legacyExists || defaultsChanged {
		if err := WriteChannels(paths.Channels, channels); err != nil {
			return apperrors.New("io_error", err.Error())
		}
	}

	legacyDeclarationDeferred := false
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
				if err := mergeLegacyIntoProfileFile(paths, filename, legacy); err != nil {
					if isDeferredProfileDeclarationError(err, filename) {
						legacyDeclarationDeferred = true
					} else {
						return err
					}
				}
			}
		}
		if err := writeProfileLock(paths, filename); err != nil {
			return err
		}
	} else if legacyExists {
		if err := mergeLegacyIntoProfileFile(paths, filename, legacy); err != nil {
			if isDeferredProfileDeclarationError(err, filename) {
				legacyDeclarationDeferred = true
			} else {
				return err
			}
		}
	}
	if _, err := ProfilePath(paths, filename); err != nil {
		return err
	}
	profileInfo, err := os.Lstat(filepath.Join(paths.Profiles, filename))
	if err == nil && (!profileInfo.Mode().IsRegular() || profileInfo.Mode()&os.ModeSymlink != 0) {
		return apperrors.New("invalid_config", "profiles.lock references a missing or invalid profile: "+filename)
	}
	if err != nil && !os.IsNotExist(err) {
		return apperrors.Wrap("io_error", "inspect selected profile declaration", err)
	}
	if _, err := ReadCurrentProfileSelection(paths); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := os.Stat(paths.CurrentProfile); os.IsNotExist(err) {
		if err := platform.AtomicWriteFile(paths.CurrentProfile, []byte(filename+"\n"), 0o600); err != nil {
			return apperrors.New("io_error", err.Error())
		}
	}
	if legacyExists && !legacyDeclarationDeferred {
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
