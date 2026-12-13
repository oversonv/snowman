package snowman

import (
	"encoding/json"
	"os"
	"strings"
)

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

func channelInstallMany(paths AppPaths, repoURLs []string) error {
	return channelInstallManyWithKeyring(paths, repoURLs, "")
}

func channelInstallManyWithKeyring(paths AppPaths, repoURLs []string, keyring string) error {
	return channelInstallManyWithOptions(paths, repoURLs, keyring, "")
}

func channelInstallManyWithOptions(paths AppPaths, repoURLs []string, keyring, explicitName string) error {
	if len(repoURLs) == 0 {
		return appError("missing_args", "at least one channel URL is required")
	}
	explicitName = strings.TrimSpace(explicitName)
	if explicitName != "" {
		if len(repoURLs) > 1 {
			return appError("invalid_args", "--name can only be used with a single channel URL")
		}
		if !channelNamePattern.MatchString(explicitName) {
			return appError("invalid_args", "invalid channel name")
		}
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
			return appError("invalid_args", "channel URL cannot be empty")
		}
		name := explicitName
		if name == "" {
			name = deriveChannelName(repoURL)
		}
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
