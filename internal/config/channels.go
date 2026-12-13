package config

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
	"github.com/oversonv/snowman/internal/settingsformat"
)

func ReadChannels(path string) ([]domain.Channel, bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, apperrors.New("io_error", err.Error())
	}
	var wrapper struct {
		Channels []domain.Channel `json:"channels"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		var channels []domain.Channel
		if arrayErr := json.Unmarshal(raw, &channels); arrayErr != nil {
			return nil, true, apperrors.New("invalid_config", "channels.json: "+err.Error())
		}
		wrapper.Channels = channels
	}
	return wrapper.Channels, true, nil
}

func WriteChannels(path string, channels []domain.Channel) error {
	data, err := json.MarshalIndent(struct {
		Channels []domain.Channel `json:"channels"`
	}{Channels: channels}, "", "  ")
	if err != nil {
		return err
	}
	return platform.AtomicWriteFile(path, append(data, '\n'), 0o644)
}

func mergeChannels(primary, additional []domain.Channel) []domain.Channel {
	merged := append([]domain.Channel(nil), primary...)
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

func ChannelInstallMany(paths platform.AppPaths, repoURLs []string) error {
	return channelInstallManyWithKeyring(paths, repoURLs, "")
}

func channelInstallManyWithKeyring(paths platform.AppPaths, repoURLs []string, keyring string) error {
	return ChannelInstallManyWithOptions(paths, repoURLs, keyring, "")
}

func ChannelInstallManyWithOptions(paths platform.AppPaths, repoURLs []string, keyring, explicitName string) error {
	if len(repoURLs) == 0 {
		return apperrors.New("missing_args", "at least one channel URL is required")
	}
	explicitName = strings.TrimSpace(explicitName)
	if explicitName != "" {
		if len(repoURLs) > 1 {
			return apperrors.New("invalid_args", "--name can only be used with a single channel URL")
		}
		if !settingsformat.ValidChannelName(explicitName) {
			return apperrors.New("invalid_args", "invalid channel name")
		}
	}
	settings, err := LoadSettings(paths)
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
	toAdd := make([]domain.Channel, 0, len(repoURLs))
	for _, repoURL := range repoURLs {
		repoURL = strings.TrimSpace(repoURL)
		if repoURL == "" {
			return apperrors.New("invalid_args", "channel URL cannot be empty")
		}
		name := explicitName
		if name == "" {
			name = DeriveChannelName(repoURL)
		}
		if existingURL, exists := known[name]; exists {
			if !existing[name] && existingURL == repoURL && requested[name] {
				continue // Repeated identical URLs in one request are harmless.
			}
			return apperrors.New("channel_already_exists", name)
		}
		known[name] = repoURL
		requested[name] = true
		toAdd = append(toAdd, apt.DefaultChannel(domain.Channel{Name: name, URL: repoURL, Keyring: strings.TrimSpace(keyring)}))
	}
	settings.Channels = append(settings.Channels, toAdd...)
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		return err
	}
	return WriteChannels(paths.Channels, settings.Channels)
}
func ChannelRemoveMany(paths platform.AppPaths, names []string) error {
	if len(names) == 0 {
		return apperrors.New("missing_args", "at least one channel name is required")
	}
	settings, err := LoadSettings(paths)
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
			return apperrors.New("channel_not_found", name)
		}
		requested[name] = true
	}
	updated := make([]domain.Channel, 0, len(settings.Channels))
	for _, ch := range settings.Channels {
		if !requested[ch.Name] {
			updated = append(updated, ch)
		}
	}
	settings.Channels = updated
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		return err
	}
	return WriteChannels(paths.Channels, settings.Channels)
}
