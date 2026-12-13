package config

import (
	"encoding/json"
	"net/url"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/settingsformat"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

func SaveSettings(path string, settings domain.Settings) error {
	if err := settingsformat.NormalizeSettings(&settings); err != nil {
		return err
	}
	return platform.AtomicWriteFile(path, []byte(settingsformat.EncodeSettingsTOML(settings)), 0o644)
}

func DeriveChannelName(repoURL string) string {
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

func mergeProfileEnabled(primary, legacy []string) []string {
	merged := append([]string(nil), primary...)
	seen := map[string]bool{}
	for _, spec := range primary {
		name, _, err := pkgversion.ParseStoredPackageVersion(spec)
		if err == nil {
			seen[pkgversion.NormalizePackageName(name)] = true
		}
	}
	for _, spec := range legacy {
		name, _, err := pkgversion.ParseStoredPackageVersion(spec)
		if err != nil || seen[pkgversion.NormalizePackageName(name)] {
			continue
		}
		merged = append(merged, spec)
		seen[pkgversion.NormalizePackageName(name)] = true
	}
	return merged
}

// parseChannelsJSON accepts both the wrapper object
// ({"channels": [...]}) and the legacy bare-array channels.json form.
func parseChannelsJSON(raw []byte) ([]domain.Channel, error) {
	var wrapper struct {
		Channels []domain.Channel `json:"channels"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		var channels []domain.Channel
		if arrayErr := json.Unmarshal(raw, &channels); arrayErr != nil {
			return nil, apperrors.New("invalid_config", "channels.json: "+err.Error())
		}
		wrapper.Channels = channels
	}
	return wrapper.Channels, nil
}
