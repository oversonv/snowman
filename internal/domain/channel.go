package domain

import (
	"net/url"
	"strings"

	"github.com/oversonv/snowman/internal/platform"
)

// MaxPackagePayloadSize is the maximum expanded (512 MiB) package payload
// size enforced consistently by the apt downloader and the store extractor
// (and deb conversion accounting in app). It lives here, in the leaf domain
// package, so low-level packages (store) need not import the high-level
// apt client for this shared limit (ARCH-03).
const MaxPackagePayloadSize = int64(512 << 20)

// DefaultChannel fills in default APT distribution, component, and architecture.
func DefaultChannel(channel Channel) Channel {
	parsed, _ := url.Parse(channel.URL)
	path := strings.TrimRight(parsed.Path, "/")
	if channel.Distribution == "" || channel.Component == "" {
		switch {
		case strings.HasSuffix(path, "/termux-main"):
			if channel.Distribution == "" {
				channel.Distribution = "stable"
			}
			if channel.Component == "" {
				channel.Component = "main"
			}
		case strings.HasSuffix(path, "/termux-root"):
			if channel.Distribution == "" {
				channel.Distribution = "root"
			}
			if channel.Component == "" {
				channel.Component = "stable"
			}
		case strings.HasSuffix(path, "/termux-x11"):
			if channel.Distribution == "" {
				channel.Distribution = "x11"
			}
			if channel.Component == "" {
				channel.Component = "main"
			}
		}
	}
	if channel.Distribution == "" {
		channel.Distribution = "stable"
	}
	if channel.Component == "" {
		channel.Component = "main"
	}
	if channel.Architecture == "" {
		channel.Architecture = platform.DebianArchitecture()
	}
	return channel
}

// ValidToken validates an APT distribution or component token.
func ValidToken(value string) bool {
	if value == "" {
		return false
	}
	for _, ch := range value {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || strings.ContainsRune("+.-_", ch)) {
			return false
		}
	}
	return true
}

// ValidDebianArchitecture validates a Debian architecture identifier.
func ValidDebianArchitecture(value string) bool {
	if value == "all" {
		return true
	}
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
