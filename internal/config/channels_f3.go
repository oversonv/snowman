package config

import (
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
)

// Flags lane F3: channel --force and --dry-run support. The planners
// below share validation with the committing paths so a preview cannot
// drift from a real install/remove; previews never write channels.json
// and never touch the network (keyring/URL validation is local only —
// NormalizeSettings checks keyring absoluteness/format, not reachability).

// ChannelInstallManyWithOptionsForce is ChannelInstallManyWithOptions
// with --force: an existing same-name channel is overwritten in place
// instead of failing with channel_already_exists.
func ChannelInstallManyWithOptionsForce(paths platform.AppPaths, repoURLs []string, keyring, explicitName, format string, force bool) error {
	_, _, err := ChannelInstallManyWithForceDryRun(paths, repoURLs, keyring, explicitName, format, force, false)
	return err
}

func isDefaultChannelName(name string) bool {
	trimmed := strings.TrimSpace(name)
	for _, def := range settingsformat.DefaultSettings().Channels {
		if strings.EqualFold(trimmed, def.Name) {
			return true
		}
	}
	return false
}

func channelInstallPlan(paths platform.AppPaths, repoURLs []string, keyring, explicitName, format, suite string, force, dryRun bool) (updated, added, overwritten []domain.Channel, err error) {
	if len(repoURLs) == 0 {
		return nil, nil, nil, apperrors.New("missing_args", "at least one channel URL is required")
	}
	suite = strings.TrimSpace(suite)
	if suite != "" && !domain.ValidToken(suite) {
		return nil, nil, nil, apperrors.New("invalid_args", "invalid --suite value")
	}
	explicitName = strings.TrimSpace(explicitName)
	if explicitName != "" {
		if len(repoURLs) > 1 {
			return nil, nil, nil, apperrors.New("invalid_args", "--name can only be used with a single channel URL")
		}
		if !settingsformat.ValidChannelName(explicitName) {
			return nil, nil, nil, apperrors.New("invalid_args", "invalid channel name")
		}
	}
	settings, loadErr := LoadSettingsWithOptions(paths, dryRun)
	if loadErr != nil {
		return nil, nil, nil, loadErr
	}
	updated = append([]domain.Channel(nil), settings.Channels...)
	indexByName := make(map[string]int, len(updated))
	preExisting := make(map[string]bool, len(updated))
	for i, ch := range updated {
		indexByName[ch.Name] = i
		preExisting[ch.Name] = true
	}
	requested := map[string]bool{}
	for _, repoURL := range repoURLs {
		repoURL = strings.TrimSpace(repoURL)
		if repoURL == "" {
			return nil, nil, nil, apperrors.New("invalid_args", "channel URL cannot be empty")
		}
		name := explicitName
		if name == "" {
			name = DeriveChannelName(repoURL)
		}
		channel := domain.DefaultChannel(domain.Channel{Name: name, URL: repoURL, Distribution: suite, Keyring: strings.TrimSpace(keyring), Format: strings.TrimSpace(format)})
		if idx, exists := indexByName[name]; exists {
			if !preExisting[name] && updated[idx].URL == repoURL && requested[name] {
				continue // Repeated identical URLs in one request are harmless.
			}
			if !force {
				return nil, nil, nil, apperrors.New("channel_already_exists", name)
			}
			updated[idx] = channel
			overwritten = append(overwritten, channel)
			requested[name] = true
			continue
		}
		indexByName[name] = len(updated)
		updated = append(updated, channel)
		added = append(added, channel)
		requested[name] = true
	}
	probe := settings
	probe.Channels = updated
	if normErr := settingsformat.NormalizeSettings(&probe); normErr != nil {
		return nil, nil, nil, normErr
	}
	return probe.Channels, added, overwritten, nil
}

// PreviewChannelInstall validates a channel install (arguments, name,
// keyring/format via NormalizeSettings) and returns the channels that
// would be added or overwritten, without writing channels.json. No
// network fetch is attempted: URL/keyring reachability cannot be
// previewed offline and is not claimed by the preview output.
func PreviewChannelInstall(paths platform.AppPaths, repoURLs []string, keyring, explicitName, format string, force bool) (added, overwritten []domain.Channel, err error) {
	_, added, overwritten, err = channelInstallPlan(paths, repoURLs, keyring, explicitName, format, "", force, true)
	return added, overwritten, err
}

// ChannelInstallManyWithForceDryRun commits a channel install planned
// by channelInstallPlan (used by the CLI so --force/--dry-run share the
// exact validation path).
func ChannelInstallManyWithForceDryRun(paths platform.AppPaths, repoURLs []string, keyring, explicitName, format string, force, dryRun bool) (added, overwritten []domain.Channel, err error) {
	return ChannelInstallManyWithSuiteForceDryRun(paths, repoURLs, keyring, explicitName, format, "", force, dryRun)
}

// ChannelInstallManyWithSuiteForceDryRun commits a channel install with an
// optional APT distribution/suite override.
func ChannelInstallManyWithSuiteForceDryRun(paths platform.AppPaths, repoURLs []string, keyring, explicitName, format, suite string, force, dryRun bool) (added, overwritten []domain.Channel, err error) {
	updated, added, overwritten, err := channelInstallPlan(paths, repoURLs, keyring, explicitName, format, suite, force, dryRun)
	if err != nil || dryRun {
		return added, overwritten, err
	}
	return added, overwritten, WriteChannels(paths.Channels, updated)
}

// ChannelRemoveManyWithOptions is ChannelRemoveMany with --force
// (a nonexistent channel is skipped silently — idempotent removal)
// and returns the names actually removed. With dryRun it only plans.
func ChannelRemoveManyWithOptions(paths platform.AppPaths, names []string, force, dryRun bool) ([]string, error) {
	if len(names) == 0 {
		return nil, apperrors.New("missing_args", "at least one channel name is required")
	}
	settings, err := LoadSettingsWithOptions(paths, dryRun)
	if err != nil {
		return nil, err
	}
	available := make(map[string]bool, len(settings.Channels))
	for _, ch := range settings.Channels {
		available[ch.Name] = true
	}
	requested := make(map[string]bool, len(names))
	removed := []string{}
	for _, name := range names {
		if isDefaultChannelName(name) {
			return nil, apperrors.New("invalid_args", "cannot remove default channel "+name)
		}
		if !available[name] {
			if force {
				continue
			}
			return nil, apperrors.New("channel_not_found", name)
		}
		if !requested[name] {
			removed = append(removed, name)
		}
		requested[name] = true
	}
	if dryRun {
		return removed, nil
	}
	updated := make([]domain.Channel, 0, len(settings.Channels))
	for _, ch := range settings.Channels {
		if !requested[ch.Name] {
			updated = append(updated, ch)
		}
	}
	settings.Channels = updated
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		return nil, err
	}
	if err := WriteChannels(paths.Channels, settings.Channels); err != nil {
		return nil, err
	}
	return removed, nil
}
