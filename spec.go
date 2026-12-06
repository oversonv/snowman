package snowman

import (
	"regexp"
	"strings"
)

var (
	packageNamePattern          = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9+._-]*[A-Za-z0-9+])?$`)
	packageNameNormalizePattern = regexp.MustCompile(`[-_.]+`)
)

func isValidPackageName(name string) bool { return packageNamePattern.MatchString(name) }
func validatePackageName(name string) error {
	if !isValidPackageName(name) {
		return appError("invalid_package_name", name)
	}
	return nil
}
func validateVersion(version string) error {
	if !isValidVersion(version) {
		return appError("invalid_version", version)
	}
	return nil
}
func normalizePackageName(name string) string {
	return strings.ToLower(packageNameNormalizePattern.ReplaceAllString(name, "-"))
}
func parseRepoPackageSpec(spec string) (string, string, string, error) {
	repo, rest, found := strings.Cut(spec, ":")
	if !found || repo == "" || rest == "" {
		return "", "", "", appError("invalid_env_install_format", spec)
	}
	name, version, has := strings.Cut(rest, "==")
	if name == "" || !has || version == "" {
		return "", "", "", appError("invalid_env_install_format", spec)
	}
	if err := validatePackageName(name); err != nil {
		return "", "", "", err
	}
	if !strings.EqualFold(version, "latest") {
		if err := validateVersion(version); err != nil {
			return "", "", "", err
		}
	}
	return repo, name, version, nil
}

func parseEnvUpdateSpec(spec string) (string, string, error) {
	repo, name, version, err := parseRepoPackageSpec(spec)
	if err != nil {
		return "", "", appError("invalid_env_update_format", spec)
	}
	if !channelNamePattern.MatchString(repo) || !strings.EqualFold(version, "latest") {
		return "", "", appError("invalid_env_update_format", spec)
	}
	return repo, name, nil
}

func parsePackageVersion(spec string) (string, string, error) {
	return parsePackageVersionWithLatest(spec, false)
}

func parsePackageVersionWithLatest(spec string, allowLatest bool) (string, string, error) {
	name, version, found := strings.Cut(spec, "==")
	if !found || name == "" || version == "" {
		return "", "", appError("invalid_env_remove_format", spec)
	}
	if err := validatePackageName(name); err != nil {
		return "", "", err
	}
	if !(allowLatest && strings.EqualFold(version, "latest")) {
		if err := validateVersion(version); err != nil {
			return "", "", err
		}
	}
	return name, version, nil
}

// parseInstallSpec parses [repo:]name[==version], defaulting repo to "" and version to "latest".
func parseInstallSpec(spec string) (string, string, string, error) {
	if strings.Contains(spec, ":") {
		repo, rest, _ := strings.Cut(spec, ":")
		if repo == "" || rest == "" || !channelNamePattern.MatchString(repo) {
			return "", "", "", appError("invalid_env_install_format", spec)
		}
		name, version, hasVersion := strings.Cut(rest, "==")
		if hasVersion && version == "" {
			return "", "", "", appError("invalid_env_install_format", spec)
		}
		if name == "" {
			return "", "", "", appError("invalid_env_install_format", spec)
		}
		if !hasVersion {
			version = "latest"
		}
		if err := validatePackageName(name); err != nil {
			return "", "", "", err
		}
		if !strings.EqualFold(version, "latest") {
			if err := validateVersion(version); err != nil {
				return "", "", "", err
			}
		}
		return repo, name, version, nil
	}
	name, version, hasVersion := strings.Cut(spec, "==")
	if name == "" || (hasVersion && version == "") {
		return "", "", "", appError("invalid_env_install_format", spec)
	}
	if !hasVersion {
		version = "latest"
	}
	if err := validatePackageName(name); err != nil {
		return "", "", "", err
	}
	if !strings.EqualFold(version, "latest") {
		if err := validateVersion(version); err != nil {
			return "", "", "", err
		}
	}
	return "", name, version, nil
}

// parseRemoveSpec parses name[==version|latest], defaulting version to "latest".
func parseRemoveSpec(spec string) (string, string, error) {
	if strings.Contains(spec, "==") {
		return parsePackageVersionWithLatest(spec, true)
	}
	if spec == "" {
		return "", "", appError("invalid_env_remove_format", spec)
	}
	if err := validatePackageName(spec); err != nil {
		return "", "", err
	}
	return spec, "latest", nil
}

// parseFreezeSpec parses name[==version]; empty version means the currently installed version.
func parseFreezeSpec(spec string) (string, string, error) {
	if strings.Contains(spec, "==") {
		return parsePackageVersion(spec)
	}
	if spec == "" {
		return "", "", appError("invalid_env_remove_format", spec)
	}
	if err := validatePackageName(spec); err != nil {
		return "", "", err
	}
	return spec, "", nil
}

// parseUpdateSpec parses "", "all", "[channel:]<package|all>[==latest]".
func parseUpdateSpec(spec string) (string, string, error) {
	if spec == "" || strings.EqualFold(spec, "all") {
		return "", "all", nil
	}
	repo, name, version, err := parseInstallSpec(spec)
	if err != nil {
		return "", "", appError("invalid_env_update_format", spec)
	}
	if repo != "" && !channelNamePattern.MatchString(repo) {
		return "", "", appError("invalid_env_update_format", spec)
	}
	if !strings.EqualFold(version, "latest") {
		return "", "", appError("invalid_env_update_format", spec)
	}
	return repo, name, nil
}
