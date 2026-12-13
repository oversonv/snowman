package deb

import (
	"fmt"
	"strings"

	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/version"
)

func GoArchitectureForDebian(arch string) string {
	if arch == "all" {
		return "all"
	}
	switch arch {
	case "aarch64", "arm64":
		return "arm64"
	case "arm", "armhf", "armel":
		return "arm"
	case "i686", "i386":
		return "386"
	case "x86_64", "amd64":
		return "amd64"
	default:
		return arch
	}
}

// ParseDependencies parses Debian Pre-Depends / Depends / Conflicts fields.
func ParseDependencies(fields ...string) ([]string, error) {
	result := []string{}
	for _, raw := range fields {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		for _, group := range strings.Split(raw, ",") {
			alternatives := []string{}
			for _, rawAlternative := range strings.Split(group, "|") {
				alternative := strings.TrimSpace(rawAlternative)
				filtered, applies, err := FilterDebianArchitectureRestriction(alternative, platform.DebianArchitecture(), platform.GOOS)
				if err != nil {
					return nil, err
				}
				if !applies {
					continue
				}
				name, constraint, err := parseDebDependencyAlternative(filtered)
				if err != nil {
					return nil, err
				}
				alternatives = append(alternatives, name+constraint)
			}
			if len(alternatives) > 0 {
				result = append(result, strings.Join(alternatives, " | "))
			}
		}
	}
	return result, nil
}

// FilterDebianArchitectureRestriction evaluates Debian architecture restrictions on a dependency alternative.
func FilterDebianArchitectureRestriction(raw, architecture, operatingSystem string) (string, bool, error) {
	open := strings.IndexByte(raw, '[')
	if open < 0 {
		if strings.Contains(raw, " <") {
			return "", false, fmt.Errorf("Debian build-profile restrictions are not supported in binary Depends: %q", raw)
		}
		return strings.TrimSpace(raw), true, nil
	}
	close := strings.IndexByte(raw[open+1:], ']')
	if close < 0 || strings.Contains(raw[open+1+close+1:], "[") || strings.Contains(raw[:open], "]") {
		return "", false, fmt.Errorf("invalid Debian architecture restriction %q", raw)
	}
	close += open + 1
	if strings.TrimSpace(raw[close+1:]) != "" {
		return "", false, fmt.Errorf("unexpected data after Debian architecture restriction %q", raw)
	}
	conditions := strings.Fields(raw[open+1 : close])
	if len(conditions) == 0 {
		return "", false, fmt.Errorf("empty Debian architecture restriction")
	}
	positiveMatch := false
	hasPositive := false
	negativeMatch := false
	for _, condition := range conditions {
		negative := strings.HasPrefix(condition, "!")
		pattern := strings.TrimPrefix(condition, "!")
		if pattern == "" {
			return "", false, fmt.Errorf("invalid Debian architecture restriction %q", condition)
		}
		matched := matchDebianArchitecturePattern(pattern, architecture, operatingSystem)
		if negative {
			negativeMatch = negativeMatch || matched
		} else {
			hasPositive = true
			positiveMatch = positiveMatch || matched
		}
	}
	applies := !negativeMatch && (!hasPositive || positiveMatch)
	return strings.TrimSpace(raw[:open]), applies, nil
}

func matchDebianArchitecturePattern(pattern, architecture, operatingSystem string) bool {
	if pattern == "any" {
		return true
	}
	if pattern == "linux-any" {
		return operatingSystem == "linux"
	}
	if strings.HasPrefix(pattern, "any-") {
		return strings.Contains(architecture, strings.TrimPrefix(pattern, "any-"))
	}
	if strings.HasSuffix(pattern, "-any") {
		return strings.HasPrefix(architecture, strings.TrimSuffix(pattern, "-any"))
	}
	return strings.EqualFold(pattern, architecture)
}

func parseDebDependencyAlternative(raw string) (string, string, error) {
	if raw == "" {
		return "", "", fmt.Errorf("empty Debian dependency alternative")
	}
	if strings.Contains(raw, " <") {
		return "", "", fmt.Errorf("Debian build-profile restrictions are not supported in binary Depends: %q", raw)
	}
	name := raw
	constraint := ""
	if open := strings.Index(raw, " ("); open >= 0 {
		name = strings.TrimSpace(raw[:open])
		rest := strings.TrimSpace(raw[open+2:])
		close := strings.IndexByte(rest, ')')
		if close < 0 || strings.TrimSpace(rest[close+1:]) != "" {
			return "", "", fmt.Errorf("invalid Debian dependency constraint %q", raw)
		}
		parts := strings.Fields(strings.TrimSpace(rest[:close]))
		if len(parts) != 2 {
			return "", "", fmt.Errorf("invalid Debian dependency constraint %q", raw)
		}
		op := map[string]string{"=": "==", ">=": ">=", "<=": "<=", ">>": ">", "<<": "<"}[parts[0]]
		if op == "" || !version.ParseDebian(parts[1]).Valid {
			return "", "", fmt.Errorf("unsupported Debian dependency constraint %q", raw)
		}
		constraint = op + parts[1]
	} else if strings.ContainsAny(raw, "()") {
		return "", "", fmt.Errorf("invalid Debian dependency %q", raw)
	}
	name = strings.TrimSpace(strings.Split(name, ":")[0])
	if !version.IsValidPackageName(name) {
		return "", "", fmt.Errorf("invalid Debian dependency package name %q", name)
	}
	return name, constraint, nil
}
