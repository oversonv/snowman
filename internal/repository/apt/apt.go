package apt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
	"github.com/oversonv/snowman/internal/platform"
)

const (
	maxAPTIndexCompressed   = int64(128 << 20)
	maxAPTIndexDecompressed = int64(128 << 20)
	maxAPTReleaseAge        = 7 * 24 * time.Hour
)

// Release holds parsed APT Release metadata.
type Release struct {
	Architectures []string
	Components    []string
	Date          time.Time
	ValidUntil    time.Time
	SHA256        map[string]IndexDigest
}

// IndexDigest holds a SHA256 digest and size from an APT Release file.
type IndexDigest struct {
	SHA256 string
	Size   int64
}

// DefaultChannel fills in default APT distribution, component, and architecture.
func DefaultChannel(channel domain.Channel) domain.Channel {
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

// LoadAPTIndex fetches, verifies, and parses an APT repository index.
func LoadAPTIndex(ctx context.Context, channel domain.Channel) (domain.RepositoryIndex, error) {
	if IsSnowpkgChannel(channel) {
		return LoadSnowpkgIndex(ctx, channel)
	}
	if probeSnowpkgChannel(ctx, channel) {
		return LoadSnowpkgIndex(ctx, channel)
	}
	return domain.RepositoryIndex{}, apperrors.New("unsupported_channel", "channel "+channel.Name+" is not a snowpkg channel; only snowpkg (.spkg) repositories are supported")
}

func probeSnowpkgChannel(ctx context.Context, channel domain.Channel) bool {
	base, err := url.Parse(strings.TrimRight(channel.URL, "/") + "/")
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return false
	}
	raw, err := FetchBytesLimited(ctx, base.ResolveReference(&url.URL{Path: "index.json"}).String(), 1<<20)
	if err != nil {
		return false
	}
	var probe struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	return probe.Format == 2
}

// VerifyAPTInReleaseSignature verifies an inline clearsigned InRelease file using gpgv.

// VerifyAPTReleaseSignature verifies the detached Release.gpg signature using gpgv.
func VerifyAPTReleaseSignature(parent context.Context, release, signature []byte, channel domain.Channel) error {
	if parent == nil {
		parent = context.Background()
	}
	if len(release) == 0 || len(signature) == 0 {
		return fmt.Errorf("Release metadata or detached signature is empty")
	}
	gpgv, err := exec.LookPath("gpgv")
	if err != nil {
		return fmt.Errorf("gpgv is required to verify APT repository metadata")
	}
	keyrings, err := aptTrustedKeyringsForChannel(channel)
	if err != nil {
		return err
	}
	if len(keyrings) == 0 {
		return fmt.Errorf("no keyring is configured for this repository; use channel install --keyring PATH or set SNOWMAN_KEYRING_<CHANNEL>")
	}
	tempDir, err := os.MkdirTemp("", "snowman-apt-verify-")
	if err != nil {
		return fmt.Errorf("cannot create signature verification workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	releasePath := filepath.Join(tempDir, "Release")
	signaturePath := filepath.Join(tempDir, "Release.gpg")
	if err := os.WriteFile(releasePath, release, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(signaturePath, signature, 0o600); err != nil {
		return err
	}
	args := []string{"--status-fd=1"}
	for _, keyring := range keyrings {
		args = append(args, "--keyring", keyring)
	}
	args = append(args, signaturePath, releasePath)
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, gpgv, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		message := strings.TrimSpace(string(output))
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("APT Release signature verification failed: %s", message)
	}
	return nil
}

// ChannelKeyringPath returns the configured or environment-overridden keyring path for channel.
func ChannelKeyringPath(channel domain.Channel) string {
	envSuffix := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 32
		}
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, channel.Name)
	path := strings.TrimSpace(os.Getenv("SNOWMAN_KEYRING_" + envSuffix))
	if path == "" {
		path = strings.TrimSpace(channel.Keyring)
	}
	path = os.ExpandEnv(path)
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	return path
}

func aptTrustedKeyringsForChannel(channel domain.Channel) ([]string, error) {
	path := ChannelKeyringPath(channel)
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("repository keyring path must be absolute: %s", path)
	}
	return collectAPTKeyrings([]string{path})
}

func collectAPTKeyrings(patterns []string) ([]string, error) {
	keyrings := []string{}
	seen := map[string]bool{}
	for _, candidate := range patterns {
		matches := []string{}
		info, statErr := os.Stat(candidate)
		if statErr == nil && info.IsDir() {
			var globErr error
			matches, globErr = filepath.Glob(filepath.Join(candidate, "*.gpg"))
			if globErr != nil {
				return nil, fmt.Errorf("invalid keyring directory %q: %w", candidate, globErr)
			}
		} else if statErr == nil && info.Mode().IsRegular() {
			matches = []string{candidate}
		} else if statErr != nil {
			return nil, fmt.Errorf("repository keyring %q is unavailable: %w", candidate, statErr)
		}
		for _, match := range matches {
			resolved, err := filepath.Abs(match)
			if err != nil || seen[resolved] {
				continue
			}
			fileInfo, err := os.Stat(match)
			if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Size() == 0 {
				continue
			}
			seen[resolved] = true
			keyrings = append(keyrings, match)
		}
	}
	return keyrings, nil
}

// ParseAPTRelease parses an APT Release file into structured metadata.

// ValidateReleaseFreshness checks Release Date and Valid-Until against now.

// ParseAPTPackages parses an APT Packages index into RepositoryVersion entries.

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

// ValidRelativePath reports whether value is a safe repository-relative path.
func ValidRelativePath(value string) bool {
	if value == "" || strings.Contains(value, "\\") || strings.HasPrefix(value, "/") {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func isApplicationError(err error, code string) bool {
	typed, ok := apperrors.As(err)
	return ok && typed.Code == code
}
