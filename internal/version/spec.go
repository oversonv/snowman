package version

import (
	"regexp"
	"strings"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

const specSeparator = "#"

var (
	packageNamePattern          = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9+._-]*[A-Za-z0-9+])?$`)
	packageNameNormalizePattern = regexp.MustCompile(`[-_.]+`)
	channelNamePattern          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// isValidChannelName reports whether name is a valid repository channel identifier.
func isValidChannelName(name string) bool { return channelNamePattern.MatchString(name) }

// IsValidPackageName reports whether name conforms to Snowman/PEP 508 package naming.
func IsValidPackageName(name string) bool { return packageNamePattern.MatchString(name) }

// ValidatePackageName returns an invalid_package_name error if name is invalid.
func ValidatePackageName(name string) error {
	if !IsValidPackageName(name) {
		return apperrors.New("invalid_package_name", name)
	}
	return nil
}

// ValidateVersion returns an invalid_version error if v is not a valid PEP 440 or Debian version.
func ValidateVersion(v string) error {
	if !IsValid(v) {
		return apperrors.New("invalid_version", v)
	}
	return nil
}

// NormalizePackageName canonicalizes a package name to lowercase hyphenated form.
func NormalizePackageName(name string) string {
	// Fast path (PERF-10): already-canonical ASCII names are returned
	// unchanged without a regexp pass or allocation. Anything the slow
	// path could change — an uppercase letter, '_' or '.', a run of
	// '-' that would collapse, or a non-ASCII byte (whose lowercasing
	// is unicode-aware) — falls through to the regexp path.
	prevHyphen := false
	needsSlowPath := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z', c == '_', c == '.', c >= 0x80:
			needsSlowPath = true
		case c == '-':
			if prevHyphen {
				needsSlowPath = true
			}
			prevHyphen = true
			continue
		}
		if c != '-' {
			prevHyphen = false
		}
	}
	if !needsSlowPath {
		return name
	}
	return strings.ToLower(packageNameNormalizePattern.ReplaceAllString(name, "-"))
}

// NormalizeDebianPackageName lowercases a Debian package name while
// preserving '.', '-', '+', and '_' so distinct Debian packages such as
// libjs-leaflet-markercluster and libjs-leaflet.markercluster do not collide.
func NormalizeDebianPackageName(name string) string {
	return strings.ToLower(name)
}

// FormatPackageVersion renders a canonical <name>#<version> package spec.
func FormatPackageVersion(name, ver string) string {
	return name + specSeparator + ver
}

// FormatQualifiedPackageVersion renders the canonical qualified stored
// spec <channel>#<name>#<version>.
func FormatQualifiedPackageVersion(channel, name, ver string) string {
	return channel + specSeparator + name + specSeparator + ver
}

// FormatStoredSpec renders a stored spec from its parts: qualified when
// channel is non-empty, legacy <name>#<version> otherwise.
func FormatStoredSpec(channel, name, ver string) string {
	if channel != "" {
		return FormatQualifiedPackageVersion(channel, name, ver)
	}
	return FormatPackageVersion(name, ver)
}

// ParseRepoPackageSpec parses <repo>#<name>#<version>.
func ParseRepoPackageSpec(spec string) (string, string, string, error) {
	parts := strings.Split(spec, specSeparator)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", apperrors.New("invalid_env_install_format", spec)
	}
	repo, name, ver := parts[0], parts[1], parts[2]
	if !isValidChannelName(repo) {
		return "", "", "", apperrors.New("invalid_env_install_format", spec)
	}
	if !IsValidPackageName(name) || (!strings.EqualFold(ver, "latest") && !IsValid(ver)) {
		return "", "", "", apperrors.New("invalid_env_install_format", spec)
	}
	return repo, name, ver, nil
}

// parseEnvUpdateSpec parses <channel>#<package|all>#latest.
func parseEnvUpdateSpec(spec string) (string, string, error) {
	repo, name, ver, err := ParseRepoPackageSpec(spec)
	if err != nil {
		return "", "", apperrors.New("invalid_env_update_format", spec)
	}
	if !strings.EqualFold(ver, "latest") {
		return "", "", apperrors.New("invalid_env_update_format", spec)
	}
	return repo, name, nil
}

// parsePackageVersionWithLatest parses <name>#<version>, optionally allowing "latest".
func parsePackageVersionWithLatest(spec string, allowLatest bool) (string, string, error) {
	name, ver, found := strings.Cut(spec, specSeparator)
	if !found || name == "" || ver == "" || strings.Contains(ver, specSeparator) {
		return "", "", apperrors.New("invalid_env_remove_format", spec)
	}
	if !IsValidPackageName(name) || (!(allowLatest && strings.EqualFold(ver, "latest")) && !IsValid(ver)) {
		return "", "", apperrors.New("invalid_env_remove_format", spec)
	}
	return name, ver, nil
}

// parseStoredSpec parses a stored spec in either canonical form:
// qualified <channel>#<name>#<version> or legacy grace
// <name>#<version>. When allowLegacy is set it also accepts the
// pre-1.0.1 <name>==<version> form; that tolerance exists solely for
// CanonicalizeStoredSpec's ingest-time migration and must not leak into
// the canonical stored grammar. A "latest" version parses here (the P1
// gate refuses it for stored specs); channel must be a valid channel
// token when qualified.
func parseStoredSpec(spec string, allowLegacy bool) (channel, name, ver string, qualified bool, err error) {
	parts := strings.Split(spec, specSeparator)
	switch len(parts) {
	case 2:
		name, ver = parts[0], parts[1]
	case 3:
		channel, name, ver = parts[0], parts[1], parts[2]
		qualified = true
	default:
		if allowLegacy {
			legacyName, legacyVer, found := strings.Cut(spec, "==")
			if !found || legacyName == "" || legacyVer == "" || strings.Contains(legacyVer, "==") || strings.Contains(legacyVer, specSeparator) || strings.Contains(legacyName, specSeparator) {
				return "", "", "", false, apperrors.New("invalid_env_remove_format", spec)
			}
			name, ver = legacyName, legacyVer
			break
		}
		return "", "", "", false, apperrors.New("invalid_env_remove_format", spec)
	}
	if name == "" || ver == "" || qualified && channel == "" {
		return "", "", "", false, apperrors.New("invalid_env_remove_format", spec)
	}
	if qualified && !isValidChannelName(channel) {
		return "", "", "", false, apperrors.New("invalid_env_remove_format", spec)
	}
	if err := ValidatePackageName(name); err != nil {
		return "", "", "", false, err
	}
	if !strings.EqualFold(ver, "latest") {
		if err := ValidateVersion(ver); err != nil {
			return "", "", "", false, err
		}
	}
	return channel, name, ver, qualified, nil
}

func parseStoredPackageVersion(spec string, allowLegacy bool) (string, string, error) {
	_, name, ver, _, err := parseStoredSpec(spec, allowLegacy)
	return name, ver, err
}

// ParseStoredSpec parses a stored enabled spec accepting BOTH the
// canonical qualified form <channel>#<name>#<version> and the legacy
// grace form <name>#<version>. It returns qualified=true (and the
// channel) only for the 3-part form. The legacy <name>==<version> form
// is rejected here; ingest boundaries migrate it via
// CanonicalizeStoredSpec.
func ParseStoredSpec(spec string) (channel, name, ver string, qualified bool, err error) {
	return parseStoredSpec(spec, false)
}

// ParseStoredPackageVersion parses a stored spec (qualified
// <channel>#<name>#<version> or legacy <name>#<version>) and returns
// name and version, discarding any channel qualification. Callers that
// must honor the channel constraint use ParseStoredSpec. The legacy
// <name>==<version> form is rejected here; ingest boundaries migrate
// it via CanonicalizeStoredSpec.
func ParseStoredPackageVersion(spec string) (string, string, error) {
	return parseStoredPackageVersion(spec, false)
}

// CanonicalizeStoredSpec migrates a stored enabled spec to canonical
// form: the pre-1.0.1 <name>==<version> form becomes legacy
// <name>#<version> (unchanged semantics — qualification migration is a
// separate, profiles-update-only rewrite); qualified and legacy #-forms
// pass through unchanged. It reports whether the spec was rewritten.
// Callers must confine it to ingest/migration points (profile or
// legacy-settings load normalization, sealed generation-manifest
// comparison); downstream consumes ParseStoredSpec/ParseStoredPackageVersion.
func CanonicalizeStoredSpec(spec string) (string, bool, error) {
	channel, name, ver, _, err := parseStoredSpec(spec, true)
	if err != nil {
		return "", false, err
	}
	canonical := FormatStoredSpec(channel, name, ver)
	return canonical, canonical != spec, nil
}

// ParseInstallSpec parses the strict <repo>#<name>#<version> form.
// The version must be explicit; the literal "latest" is allowed.
func ParseInstallSpec(spec string) (string, string, string, error) {
	return ParseRepoPackageSpec(spec)
}

// ParseRemoveSpec parses the explicit <name>#<version|latest> form.
func ParseRemoveSpec(spec string) (string, string, error) {
	return parsePackageVersionWithLatest(spec, true)
}

// ParseFreezeSpec parses the explicit <name>#<version> form.
func ParseFreezeSpec(spec string) (string, string, error) {
	name, ver, found := strings.Cut(spec, specSeparator)
	if !found || name == "" || ver == "" || strings.Contains(ver, specSeparator) {
		return "", "", apperrors.New("invalid_package_spec", spec)
	}
	if !IsValidPackageName(name) || !IsValid(ver) {
		return "", "", apperrors.New("invalid_package_spec", spec)
	}
	return name, ver, nil
}

// ParseUpdateSpec parses <repo>#<package|all>#latest.
func ParseUpdateSpec(spec string) (string, string, error) {
	return parseEnvUpdateSpec(spec)
}
