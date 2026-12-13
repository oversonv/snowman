package snowman

import (
	"fmt"
	toml "github.com/oversonv/snowman/internal/toml"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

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

func parseSettingsTOML(input string) (Settings, error) {
	settings := Settings{Channels: []Channel{}, Enabled: []string{}}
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
			channel := Channel{Name: name, URL: repoURL}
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
		settings.Channels = defaultSettings().Channels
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
