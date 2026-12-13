package snowman

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/oversonv/snowman/internal/settingsformat"
)

var channelNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func normalizeSettings(settings *Settings) error {
	return settingsformat.NormalizeSettings(settings)
}

func saveSettings(path string, settings Settings) error {
	if err := normalizeSettings(&settings); err != nil {
		return err
	}
	return atomicWriteFile(path, []byte(encodeSettingsTOML(settings)), 0o644)
}

func encodeSettingsTOML(settings Settings) string {
	return settingsformat.EncodeSettingsTOML(settings)
}

func parseSettingsTOML(input string) (Settings, error) {
	return settingsformat.ParseSettingsTOML(input)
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
