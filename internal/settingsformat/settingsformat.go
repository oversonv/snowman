package settingsformat

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/repository/apt"
	toml "github.com/oversonv/snowman/internal/toml"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

var channelNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidChannelName reports whether name is a valid channel name.
func ValidChannelName(name string) bool { return channelNamePattern.MatchString(name) }

func NormalizeSettings(settings *domain.Settings) error {
	channels := make([]domain.Channel, 0, len(settings.Channels))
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
		channel = apt.DefaultChannel(channel)
		parsedURL, urlErr := url.Parse(channel.URL)
		if channel.Keyring == "" && platform.GOOS == "android" && strings.EqualFold(channel.Name, "snowpkg") && urlErr == nil && strings.HasSuffix(strings.ToLower(parsedURL.Hostname()), ".github.io") {
			prefix := strings.TrimSpace(os.Getenv("PREFIX"))
			if prefix == "" {
				prefix = "/data/data/com.vscodroid.bionic/files/usr"
			}
			channel.Keyring = filepath.Join(prefix, "share", "snowman", "snowpkg.gpg")
		}
		if !channelNamePattern.MatchString(channel.Name) || urlErr != nil || parsedURL.Host == "" || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
			return apperrors.New("invalid_config", "channels require a valid name and a clean HTTP(S) repository URL")
		}
		if !apt.ValidToken(channel.Distribution) || !apt.ValidToken(channel.Component) || !apt.ValidDebianArchitecture(channel.Architecture) {
			return apperrors.New("invalid_config", "channel distribution, component, or architecture is invalid")
		}
		if channel.Keyring != "" {
			if !filepath.IsAbs(channel.Keyring) {
				return apperrors.New("invalid_config", "channel keyring path must be absolute")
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
		name, version, err := pkgversion.ParseStoredPackageVersion(spec)
		if err != nil {
			return apperrors.New("invalid_config", "enabled entry must be name#version: "+spec)
		}
		key := pkgversion.NormalizePackageName(name)
		previous, exists := selected[key]
		if !exists {
			selected[key] = pkgversion.FormatPackageVersion(name, version)
			continue
		}
		oldName, oldVersion, parseErr := pkgversion.ParseStoredPackageVersion(previous)
		if parseErr != nil {
			return apperrors.New("invalid_config", "invalid existing enabled entry: "+previous)
		}
		if !pkgversion.Equal(version, oldVersion) {
			comparison, compareErr := pkgversion.Compare(version, oldVersion)
			if compareErr != nil {
				return apperrors.New("invalid_config", fmt.Sprintf("cannot compare enabled versions for %s: %s and %s", name, pkgversion.FormatPackageVersion(oldName, oldVersion), pkgversion.FormatPackageVersion(name, version)))
			}
			if comparison > 0 {
				selected[key] = pkgversion.FormatPackageVersion(oldName, version)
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

func EncodeSettingsTOML(settings domain.Settings) string {
	var out strings.Builder
	if len(settings.Channels) == 0 {
		out.WriteString("channels = []\n")
	} else {
		out.WriteString("channels = [\n")
		for _, channel := range settings.Channels {
			fmt.Fprintf(&out, "  { name = %s, url = %s, distribution = %s, component = %s, architecture = %s, keyring = %s },\n",
				toml.Quote(channel.Name), toml.Quote(channel.URL), toml.Quote(channel.Distribution),
				toml.Quote(channel.Component), toml.Quote(channel.Architecture), toml.Quote(channel.Keyring))
		}
		out.WriteString("]\n")
	}
	enabled := append([]string{}, settings.Enabled...)
	if enabled == nil {
		enabled = []string{}
	}
	out.WriteString("enabled = ")
	out.WriteString(toml.QuoteArray(enabled))
	out.WriteByte('\n')
	return out.String()
}

func ParseSettingsTOML(input string) (domain.Settings, error) {
	settings := domain.Settings{Channels: []domain.Channel{}, Enabled: []string{}}
	doc, err := toml.Parse(input)
	if err != nil {
		return settings, err
	}
	if err := tomlRejectUnknownKeys(doc, "channels", "enabled"); err != nil {
		return settings, err
	}
	if rawChannels, exists := doc["channels"]; exists {
		entries, ok := rawChannels.([]any)
		if !ok {
			return settings, fmt.Errorf("channels must be a TOML array of inline tables or [[channels]] tables")
		}
		for _, entry := range entries {
			fields, ok := entry.(map[string]any)
			if !ok {
				return settings, fmt.Errorf("each channel must be a TOML table")
			}
			if err := tomlRejectUnknownKeys(fields, "name", "url", "distribution", "component", "architecture", "keyring"); err != nil {
				return settings, err
			}
			name, nameOK := tomlString(fields, "name")
			repoURL, urlOK := tomlString(fields, "url")
			if !nameOK || !urlOK {
				return settings, fmt.Errorf("channel requires name and url as TOML strings")
			}
			channel := domain.Channel{Name: name, URL: repoURL}
			for key, target := range map[string]*string{
				"distribution": &channel.Distribution,
				"component":    &channel.Component,
				"architecture": &channel.Architecture,
				"keyring":      &channel.Keyring,
			} {
				if value, exists := fields[key]; exists {
					text, ok := value.(string)
					if !ok {
						return settings, fmt.Errorf("channel.%s must be a TOML string", key)
					}
					*target = text
				}
			}
			settings.Channels = append(settings.Channels, channel)
		}
	} else {
		settings.Channels = DefaultSettings().Channels
	}
	if rawEnabled, exists := doc["enabled"]; exists {
		enabled, ok := tomlStringArray(rawEnabled)
		if !ok {
			return settings, fmt.Errorf("enabled must be a TOML array of strings")
		}
		settings.Enabled = append([]string{}, enabled...)
	}
	return settings, nil
}

func ParseProfileTOML(input string) ([]string, error) {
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

func EncodeProfileTOML(enabled []string) string {
	if enabled == nil {
		enabled = []string{}
	}
	return "[profile]\nenabled = " + toml.QuoteArray(enabled) + "\n"
}

func DefaultSettings() domain.Settings {
	channels := []domain.Channel{}
	switch platform.GOOS {
	case "android":
		prefix := strings.TrimSpace(os.Getenv("PREFIX"))
		if prefix == "" {
			prefix = "/data/data/com.termux/files/usr"
		}
		channels = append(channels, domain.Channel{Name: "termux", URL: "https://packages-cf.termux.dev/apt/termux-main", Distribution: "stable", Component: "main", Architecture: platform.DebianArchitecture(), Keyring: filepath.Join(prefix, "share", "termux-keyring")})
	case "linux":
		arch := platform.DebianArchitecture()
		channels = append(channels, domain.Channel{Name: "debian", URL: "https://deb.debian.org/debian", Distribution: "stable", Component: "main", Architecture: arch, Keyring: "/usr/share/keyrings/debian-archive-keyring.gpg"})
	}
	return domain.Settings{Channels: channels, Enabled: []string{}}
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
