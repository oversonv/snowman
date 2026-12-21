package settingsformat

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/oversonv/snowman/internal/console"
	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
	toml "github.com/oversonv/snowman/internal/toml"
	pkgversion "github.com/oversonv/snowman/internal/version"
)

var channelNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidChannelName reports whether name is a valid channel name.
func ValidChannelName(name string) bool { return channelNamePattern.MatchString(name) }

// SEC-07: plain-HTTP channels. Package integrity over http still rests on
// the signed Release + SHA-256 chain, so http is accepted (LAN/local
// mirrors are legitimate Debian-ecosystem usage and there is no
// allow-insecure opt-out flag to escape a refusal through); but a
// non-loopback http channel exposes repository metadata and download
// patterns in cleartext, so it is surfaced once per URL per process —
// NormalizeSettings is the single ingest point for every loader and for
// channel install, so install-time and load-time both warn. Loopback
// (127.0.0.0/8, ::1, localhost/*.localhost) stays silent: local mirrors
// and httptest fixtures are the norm there.
var plainHTTPChannelWarned = struct {
	sync.Mutex
	seen map[string]bool
}{seen: map[string]bool{}}

func isLoopbackChannelHost(hostname string) bool {
	host := strings.ToLower(strings.TrimSpace(hostname))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func warnPlainHTTPChannelOnce(channel domain.Channel) {
	plainHTTPChannelWarned.Lock()
	if plainHTTPChannelWarned.seen[channel.URL] {
		plainHTTPChannelWarned.Unlock()
		return
	}
	plainHTTPChannelWarned.seen[channel.URL] = true
	plainHTTPChannelWarned.Unlock()
	console.RenderWarningTree(os.Stderr,
		fmt.Sprintf("channel %q uses plain HTTP (%s); repository metadata and package downloads are not encrypted — use HTTPS where possible; package integrity is still verified via the signed Release and package hashes", channel.Name, channel.URL),
		"", "", console.ColorsEnabled(os.Stderr))
}

// resetPlainHTTPChannelWarnings clears the warn-once dedupe set.
// Test seam only (in-package tests): production processes are one-shot,
// so per-process-once equals once-per-invocation there.
func resetPlainHTTPChannelWarnings() {
	plainHTTPChannelWarned.Lock()
	defer plainHTTPChannelWarned.Unlock()
	plainHTTPChannelWarned.seen = map[string]bool{}
}

func NormalizeSettings(settings *domain.Settings) error {
	channels := make([]domain.Channel, 0, len(settings.Channels))
	seenChannels := map[string]domain.Channel{}
	for _, channel := range settings.Channels {
		channel.Name = strings.TrimSpace(channel.Name)
		channel.URL = strings.TrimSpace(channel.URL)
		channel.Format = strings.TrimSpace(channel.Format)
		switch channel.Format {
		case "", "apt", "spkg":
		default:
			return apperrors.New("invalid_config", "channel format must be \"apt\" or \"spkg\"")
		}
		channel.Keyring = os.ExpandEnv(strings.TrimSpace(channel.Keyring))
		if strings.HasPrefix(channel.Keyring, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				channel.Keyring = filepath.Join(home, channel.Keyring[2:])
			}
		}
		channel = domain.DefaultChannel(channel)
		parsedURL, urlErr := url.Parse(channel.URL)
		if !channelNamePattern.MatchString(channel.Name) || urlErr != nil || parsedURL.Host == "" || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
			return apperrors.New("invalid_config", "channels require a valid name and a clean HTTP(S) repository URL")
		}
		if !domain.ValidToken(channel.Distribution) || !domain.ValidToken(channel.Component) || !domain.ValidDebianArchitecture(channel.Architecture) {
			return apperrors.New("invalid_config", "channel distribution, component, or architecture is invalid")
		}
		if channel.Keyring != "" {
			if !filepath.IsAbs(channel.Keyring) {
				return apperrors.New("invalid_config", "channel keyring path must be absolute")
			}
			channel.Keyring = filepath.Clean(channel.Keyring)
		}
		if kept, exists := seenChannels[channel.Name]; exists {
			console.RenderWarningTree(os.Stderr,
				fmt.Sprintf("duplicate channel %q (%s) ignored; keeping first channel %q (%s)", channel.Name, channel.URL, kept.Name, kept.URL),
				"", "", console.ColorsEnabled(os.Stderr))
			continue
		}
		if parsedURL.Scheme == "http" && !isLoopbackChannelHost(parsedURL.Hostname()) {
			warnPlainHTTPChannelOnce(channel)
		}
		seenChannels[channel.Name] = channel
		channels = append(channels, channel)
	}
	settings.Channels = channels
	selected := map[string]string{}
	for _, spec := range settings.Enabled {
		// LEG-03: NormalizeSettings is the single ingest-migration point
		// every loader and commit funnels through. A legacy
		// <name>==<version> entry (pre-1.0.1) is migrated to canonical
		// <name>#<version> here with a warning, so the sighting is
		// surfaced on every load until a writable commit persists the
		// canonical form; ParseStoredPackageVersion itself is strict.
		canonical, migrated, err := pkgversion.CanonicalizeStoredSpec(spec)
		if err != nil {
			return apperrors.New("invalid_config", "enabled entry must be name#version: "+spec)
		}
		if migrated {
			console.RenderWarningTree(os.Stderr,
				fmt.Sprintf("legacy enabled entry %q migrated to %q; update the profile file to the name#version form", spec, canonical),
				"", "", console.ColorsEnabled(os.Stderr))
		}
		spec = canonical
		// Qualified entries keep their channel; dedupe is by normalized
		// NAME across qualified+legacy mix. Read-path choice (mutating
		// ops refuse dups at the gate): the maximum version wins, a
		// qualified entry beats a legacy one at equal version, and the
		// first entry wins otherwise.
		channel, name, version, qualified, err := pkgversion.ParseStoredSpec(spec)
		if err != nil {
			return apperrors.New("invalid_config", "enabled entry must be name#version: "+spec)
		}
		key := pkgversion.NormalizePackageName(name)
		previous, exists := selected[key]
		if !exists {
			selected[key] = pkgversion.FormatStoredSpec(channel, name, version)
			continue
		}
		_, oldName, oldVersion, oldQualified, parseErr := pkgversion.ParseStoredSpec(previous)
		if parseErr != nil {
			return apperrors.New("invalid_config", "invalid existing enabled entry: "+previous)
		}
		if !pkgversion.Equal(version, oldVersion) {
			comparison, compareErr := pkgversion.Compare(version, oldVersion)
			if compareErr != nil {
				return apperrors.New("invalid_config", fmt.Sprintf("cannot compare enabled versions for %s: %s and %s", name, previous, pkgversion.FormatStoredSpec(channel, name, version)))
			}
			if comparison > 0 {
				selected[key] = pkgversion.FormatStoredSpec(channel, oldName, version)
			}
		} else if qualified && !oldQualified {
			selected[key] = pkgversion.FormatStoredSpec(channel, oldName, version)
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

// ValidateEnabledSpecs strictly validates a RAW profile enabled list
// (as written in the profile file, before NormalizeSettings collapses
// it). It is the gate for the mutating operations that touch profile
// enabled state (profiles update, env install, env remove): those ops
// re-read the raw list and refuse on any failure here, before any
// resolution, download or commit. Read-only physical-store commands
// deliberately do not call it — they keep loading through
// NormalizeSettings, whose duplicate max-pick remains as the shared
// loader behavior for them.
//
// Rules (legacy name==version entries are canonicalized first, per
// the existing ingest migration, then strict-checked in canonical
// form; error details name the VERBATIM raw entries):
//   - entry without '#' separator, empty name or empty version
//     (or otherwise unparseable) → invalid_config
//     "enabled entry must be name#version: <entry>"
//   - version "latest" (any case) → invalid_config; stored profile
//     specs must be concrete versions ("latest" is only allowed in
//     cloud-facing install/remove requests)
//   - duplicate normalized package name (any versions, including
//     identical) → invalid_config naming both entries verbatim
func ValidateEnabledSpecs(specs []string) error {
	return ValidateEnabledSpecsWithChannels(specs, nil)
}

// ValidateEnabledSpecsWithChannels is ValidateEnabledSpecs plus a
// channel-existence check for qualified entries: when channelNames is
// non-nil, a qualified entry whose channel is absent from it is
// refused. A nil channelNames skips existence (grammar-only check).
func ValidateEnabledSpecsWithChannels(specs []string, channelNames map[string]bool) error {
	seen := map[string]string{}
	for _, entry := range specs {
		canonical, _, err := pkgversion.CanonicalizeStoredSpec(entry)
		if err != nil {
			return apperrors.New("invalid_config", "enabled entry must be name#version: "+entry)
		}
		channel, name, version, qualified, err := pkgversion.ParseStoredSpec(canonical)
		if err != nil {
			return apperrors.New("invalid_config", "enabled entry must be name#version: "+entry)
		}
		if strings.EqualFold(version, "latest") {
			return apperrors.New("invalid_config", fmt.Sprintf("stored profile entry %s must be a concrete name#version; \"latest\" is only allowed in install/remove requests, never in a profile file — replace it with a concrete version", entry))
		}
		if qualified && channelNames != nil && !channelNames[channel] {
			return apperrors.New("invalid_config", fmt.Sprintf("channel %q not found for entry %s; add the channel to the profile channels or fix/remove the entry in the profile file", channel, entry))
		}
		key := pkgversion.NormalizePackageName(name)
		if first, exists := seen[key]; exists {
			return apperrors.New("invalid_config", fmt.Sprintf("duplicate package in profile: %s and %s; remove one of them", first, entry))
		}
		seen[key] = entry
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
			formatPart := ""
			if channel.Format != "" {
				formatPart = ", format = " + toml.Quote(channel.Format)
			}
			fmt.Fprintf(&out, "  { name = %s, url = %s, distribution = %s, component = %s, architecture = %s, keyring = %s%s },\n",
				toml.Quote(channel.Name), toml.Quote(channel.URL), toml.Quote(channel.Distribution),
				toml.Quote(channel.Component), toml.Quote(channel.Architecture), toml.Quote(channel.Keyring), formatPart)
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
	tomlWarnUnknownKeys(doc, "settings document", "channels", "enabled")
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
			tomlWarnUnknownKeys(fields, "channel entry", "name", "url", "distribution", "component", "architecture", "keyring", "format")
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
				"format":       &channel.Format,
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
	tomlWarnUnknownKeys(doc, "profile document", "profile")
	profile, ok := doc["profile"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("profile.enabled must be a TOML array")
	}
	tomlWarnUnknownKeys(profile, "[profile] table", "enabled")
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
		channels = append(channels, domain.Channel{Name: "spkg", URL: "https://oversonv.github.io/snowpkg", Format: "spkg", Keyring: filepath.Join(prefix, "share", "snowman", "snowpkg.gpg")})
	case "linux":
		arch := platform.DebianArchitecture()
		channels = append(channels, domain.Channel{Name: "debian", URL: "https://deb.debian.org/debian", Distribution: "stable", Component: "main", Architecture: arch, Keyring: "/usr/share/keyrings/debian-archive-keyring.gpg"})
		home, _ := os.UserHomeDir()
		if home == "" {
			home = os.Getenv("HOME")
		}
		channels = append(channels, domain.Channel{Name: "spkg", URL: "https://oversonv.github.io/snowpkg", Format: "spkg", Keyring: filepath.Join(home, ".local", "share", "snowman", "snowpkg.gpg")})
	}
	return domain.Settings{Channels: channels, Enabled: []string{}}
}

// tomlWarnUnknownKeys reports unknown TOML keys and lets parsing continue
// without them (INT-13). Settings and profile files are hand-edited and
// copied between installs, so a file written by a newer snowman (new key)
// must not brick an older binary on every command, including read-only
// ones; a typo'd key is still surfaced by name. This deliberately differs
// from store.json (INT-08), which is machine-owned, schema-versioned
// database state where rejecting unknown fields prevents silent data loss
// on downgrade; here the warning is the guard, and the key is dropped when
// this binary rewrites the file. Known keys with wrong types stay fatal in
// the callers below. Warnings go to stderr from this package (as the
// duplicate-channel warning in NormalizeSettings already does) because
// config's reportWarning cannot be used without an import cycle, and the
// parse entry points have no warning callback.
func tomlWarnUnknownKeys(values map[string]any, context string, allowed ...string) {
	known := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		known[key] = true
	}
	unknown := make([]string, 0)
	for key := range values {
		if !known[key] {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	for _, key := range unknown {
		console.RenderWarningTree(os.Stderr,
			fmt.Sprintf("unknown TOML field %q in %s ignored; it may be from a newer snowman or a typo", key, context),
			"", "", console.ColorsEnabled(os.Stderr))
	}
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
