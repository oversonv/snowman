package config

import (
	"encoding/json"
	"os"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

func ReadChannels(path string) ([]domain.Channel, bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, apperrors.New("io_error", err.Error())
	}
	channels, err := parseChannelsJSON(raw)
	if err != nil {
		return nil, true, err
	}
	return channels, true, nil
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
	return ChannelInstallManyWithOptions(paths, repoURLs, keyring, "", "")
}

func ChannelInstallManyWithOptions(paths platform.AppPaths, repoURLs []string, keyring, explicitName, format string) error {
	return ChannelInstallManyWithOptionsForce(paths, repoURLs, keyring, explicitName, format, false)
}
func ChannelRemoveMany(paths platform.AppPaths, names []string) error {
	_, err := ChannelRemoveManyWithOptions(paths, names, false, false)
	return err
}
