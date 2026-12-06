package version

import (
	"regexp"
	"strings"

	apperrors "github.com/oversonv/snowman/internal/errors"
)

const SpecSeparator = "#"

var (
	packageNamePattern          = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9+._-]*[A-Za-z0-9+])?$`)
	packageNameNormalizePattern = regexp.MustCompile(`[-_.]+`)
	channelNamePattern          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// IsValidChannelName reports whether name is a valid repository channel identifier.
func IsValidChannelName(name string) bool { return channelNamePattern.MatchString(name) }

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
	return strings.ToLower(packageNameNormalizePattern.ReplaceAllString(name, "-"))
}

// FormatPackageVersion renders a canonical <name>#<version> package spec.
func FormatPackageVersion(name, ver string) string {
	return name + SpecSeparator + ver
}

// FormatRepoPackageSpec renders a canonical <channel>#<name>#<version> package spec.
func FormatRepoPackageSpec(repo, name, ver string) string {
	return repo + SpecSeparator + FormatPackageVersion(name, ver)
}

func isVersionToken(value string) bool {
	return strings.EqualFold(value, "latest") || IsValid(value)
}

// ParseRepoPackageSpec parses <repo>#<name>#<version>.
func ParseRepoPackageSpec(spec string) (string, string, string, error) {
	parts := strings.Split(spec, SpecSeparator)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", apperrors.New("invalid_env_install_format", spec)
	}
	repo, name, ver := parts[0], parts[1], parts[2]
	if !IsValidChannelName(repo) {
		return "", "", "", apperrors.New("invalid_env_install_format", spec)
	}
	if err := ValidatePackageName(name); err != nil {
		return "", "", "", err
	}
	if !strings.EqualFold(ver, "latest") {
		if err := ValidateVersion(ver); err != nil {
			return "", "", "", err
		}
	}
	return repo, name, ver, nil
}

// ParseEnvUpdateSpec parses <channel>#<package|all>#latest.
func ParseEnvUpdateSpec(spec string) (string, string, error) {
	repo, name, ver, err := ParseRepoPackageSpec(spec)
	if err != nil {
		return "", "", apperrors.New("invalid_env_update_format", spec)
	}
	if !strings.EqualFold(ver, "latest") {
		return "", "", apperrors.New("invalid_env_update_format", spec)
	}
	return repo, name, nil
}

// ParsePackageVersion parses <name>#<version>.
func ParsePackageVersion(spec string) (string, string, error) {
	return ParsePackageVersionWithLatest(spec, false)
}

// ParsePackageVersionWithLatest parses <name>#<version>, optionally allowing "latest".
func ParsePackageVersionWithLatest(spec string, allowLatest bool) (string, string, error) {
	name, ver, found := strings.Cut(spec, SpecSeparator)
	if !found || name == "" || ver == "" || strings.Contains(ver, SpecSeparator) {
		return "", "", apperrors.New("invalid_env_remove_format", spec)
	}
	if err := ValidatePackageName(name); err != nil {
		return "", "", err
	}
	if !(allowLatest && strings.EqualFold(ver, "latest")) {
		if err := ValidateVersion(ver); err != nil {
			return "", "", err
		}
	}
	return name, ver, nil
}

// ParseStoredPackageVersion parses the canonical <name>#<version> form and the
// legacy <name>==<version> entries written by older Snowman releases.
func ParseStoredPackageVersion(spec string) (string, string, error) {
	name, ver, found := strings.Cut(spec, SpecSeparator)
	if found && !strings.Contains(ver, SpecSeparator) {
		if name == "" || ver == "" {
			return "", "", apperrors.New("invalid_env_remove_format", spec)
		}
	} else {
		name, ver, found = strings.Cut(spec, "==")
		if !found || name == "" || ver == "" || strings.Contains(ver, "==") {
			return "", "", apperrors.New("invalid_env_remove_format", spec)
		}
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

// ParseInstallSpec parses [repo#]name[#version], defaulting repo to "" and version to "latest".
//
// A two-part spec is interpreted as name#version when the second part is a
// version or "latest"; otherwise it is treated as repo#name.
func ParseInstallSpec(spec string) (string, string, string, error) {
	parts := strings.Split(spec, SpecSeparator)
	switch len(parts) {
	case 1:
		name := parts[0]
		if name == "" {
			return "", "", "", apperrors.New("invalid_env_install_format", spec)
		}
		if err := ValidatePackageName(name); err != nil {
			return "", "", "", err
		}
		return "", name, "latest", nil
	case 2:
		left, right := parts[0], parts[1]
		if left == "" || right == "" {
			return "", "", "", apperrors.New("invalid_env_install_format", spec)
		}
		if isVersionToken(right) {
			if err := ValidatePackageName(left); err != nil {
				return "", "", "", err
			}
			if !strings.EqualFold(right, "latest") {
				if err := ValidateVersion(right); err != nil {
					return "", "", "", err
				}
			}
			return "", left, right, nil
		}
		if !IsValidChannelName(left) {
			return "", "", "", apperrors.New("invalid_env_install_format", spec)
		}
		if err := ValidatePackageName(right); err != nil {
			return "", "", "", err
		}
		return left, right, "latest", nil
	case 3:
		repo, name, ver := parts[0], parts[1], parts[2]
		if repo == "" || name == "" || ver == "" || !IsValidChannelName(repo) {
			return "", "", "", apperrors.New("invalid_env_install_format", spec)
		}
		if err := ValidatePackageName(name); err != nil {
			return "", "", "", err
		}
		if !strings.EqualFold(ver, "latest") {
			if err := ValidateVersion(ver); err != nil {
				return "", "", "", err
			}
		}
		return repo, name, ver, nil
	default:
		return "", "", "", apperrors.New("invalid_env_install_format", spec)
	}
}

// ParseRemoveSpec parses name[#version|latest], defaulting version to "latest".
func ParseRemoveSpec(spec string) (string, string, error) {
	if strings.Contains(spec, SpecSeparator) {
		return ParsePackageVersionWithLatest(spec, true)
	}
	if spec == "" {
		return "", "", apperrors.New("invalid_env_remove_format", spec)
	}
	if err := ValidatePackageName(spec); err != nil {
		return "", "", err
	}
	return spec, "latest", nil
}

// ParseFreezeSpec parses name[#version]; empty version means the currently installed version.
func ParseFreezeSpec(spec string) (string, string, error) {
	if strings.Contains(spec, SpecSeparator) {
		return ParsePackageVersion(spec)
	}
	if spec == "" {
		return "", "", apperrors.New("invalid_env_remove_format", spec)
	}
	if err := ValidatePackageName(spec); err != nil {
		return "", "", err
	}
	return spec, "", nil
}

// ParseUpdateSpec parses "", "all", "[channel#]<package|all>[#latest]".
func ParseUpdateSpec(spec string) (string, string, error) {
	if spec == "" || strings.EqualFold(spec, "all") {
		return "", "all", nil
	}
	repo, name, ver, err := ParseInstallSpec(spec)
	if err != nil {
		return "", "", apperrors.New("invalid_env_update_format", spec)
	}
	if repo != "" && !IsValidChannelName(repo) {
		return "", "", apperrors.New("invalid_env_update_format", spec)
	}
	if !strings.EqualFold(ver, "latest") {
		return "", "", apperrors.New("invalid_env_update_format", spec)
	}
	return repo, name, nil
}
