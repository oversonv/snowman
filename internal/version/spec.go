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

// FormatPackageVersion renders a canonical <name>#<version> package spec.
func FormatPackageVersion(name, ver string) string {
	return name + specSeparator + ver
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

// parseStoredPackageVersion parses a stored <name>#<version> spec. When
// allowLegacy is set it also accepts the pre-1.0.1 <name>==<version> form;
// that tolerance exists solely for CanonicalizeStoredSpec's ingest-time
// migration and must not leak into the canonical stored grammar.
func parseStoredPackageVersion(spec string, allowLegacy bool) (string, string, error) {
	name, ver, found := strings.Cut(spec, specSeparator)
	if found && !strings.Contains(ver, specSeparator) {
		if name == "" || ver == "" {
			return "", "", apperrors.New("invalid_env_remove_format", spec)
		}
	} else if allowLegacy {
		name, ver, found = strings.Cut(spec, "==")
		if !found || name == "" || ver == "" || strings.Contains(ver, "==") {
			return "", "", apperrors.New("invalid_env_remove_format", spec)
		}
	} else {
		return "", "", apperrors.New("invalid_env_remove_format", spec)
	}
	if err := ValidatePackageName(name); err != nil {
		return "", "", err
	}
	if !strings.EqualFold(ver, "latest") {
		if err := ValidateVersion(ver); err != nil {
			return "", "", err
		}
	}
	return name, ver, nil
}

// ParseStoredPackageVersion parses the canonical stored <name>#<version>
// form only. The legacy <name>==<version> form is rejected here; ingest
// boundaries migrate it via CanonicalizeStoredSpec.
func ParseStoredPackageVersion(spec string) (string, string, error) {
	return parseStoredPackageVersion(spec, false)
}

// CanonicalizeStoredSpec migrates a stored enabled spec to the canonical
// <name>#<version> form, accepting the legacy <name>==<version> form
// written by pre-1.0.1 Snowman releases. It reports whether the spec was
// rewritten. Callers must confine it to ingest/migration points (profile
// or legacy-settings load normalization, sealed generation-manifest
// comparison); everything downstream consumes ParseStoredPackageVersion's
// strict grammar. Removal of the legacy branch is a one-place change here.
func CanonicalizeStoredSpec(spec string) (string, bool, error) {
	name, ver, err := parseStoredPackageVersion(spec, true)
	if err != nil {
		return "", false, err
	}
	canonical := FormatPackageVersion(name, ver)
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
