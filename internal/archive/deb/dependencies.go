package deb

import (
	"fmt"
	"github.com/oversonv/snowman/internal/platform"
	"github.com/oversonv/snowman/internal/version"
	"strings"
)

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
				name, constraint, qualApplies, err := parseDebDependencyAlternative(filtered, platform.DebianArchitecture())
				if err != nil {
					return nil, err
				}
				if !qualApplies {
					continue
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

// FilterDebianArchitectureRestriction evaluates Debian architecture restrictions
// and build-profile restrictions on a dependency alternative (Policy 7.1).
// Architecture groups `[...]` and build-profile groups `<...>` may appear in
// any order and are combined with AND semantics across groups; within an
// architecture group positive patterns are OR, negated patterns veto. Build
// profiles are evaluated against the empty active set (snowman activates no
// profiles): a positive term makes the alternative inapplicable, a negated
// term `<!p>` keeps it applicable, matching dpkg with no profiles enabled.
// The returned string has all restriction groups removed.
func FilterDebianArchitectureRestriction(raw, architecture, operatingSystem string) (string, bool, error) {
	core, archGroups, profileGroups, err := extractDependencyRestrictions(raw)
	if err != nil {
		return "", false, err
	}
	applies := true
	for _, conditions := range archGroups {
		positiveMatch := false
		hasPositive := false
		negativeMatch := false
		for _, condition := range conditions {
			negative := strings.HasPrefix(condition, "!")
			pattern := strings.TrimPrefix(condition, "!")
			matched := matchDebianArchitecturePattern(pattern, architecture, operatingSystem)
			if negative {
				negativeMatch = negativeMatch || matched
			} else {
				hasPositive = true
				positiveMatch = positiveMatch || matched
			}
		}
		if negativeMatch || (hasPositive && !positiveMatch) {
			applies = false
		}
	}
	for _, terms := range profileGroups {
		for _, term := range terms {
			if !strings.HasPrefix(term, "!") {
				applies = false
			}
		}
	}
	return strings.TrimSpace(core), applies, nil
}

// extractDependencyRestrictions removes [...] and <...> groups (outside any
// parenthesized version constraint, where `<`/`>` are operators) and returns
// their contents in order of appearance.
func extractDependencyRestrictions(raw string) (string, [][]string, [][]string, error) {
	var archGroups, profileGroups [][]string
	var core strings.Builder
	inParen := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if inParen {
			core.WriteByte(ch)
			if ch == ')' {
				inParen = false
			}
			continue
		}
		switch ch {
		case '(':
			inParen = true
			core.WriteByte(ch)
		case ']':
			return "", nil, nil, fmt.Errorf("invalid Debian architecture restriction %q", raw)
		case '[', '<':
			closer := byte(']')
			if ch == '<' {
				closer = '>'
			}
			end := strings.IndexByte(raw[i+1:], closer)
			if end < 0 {
				return "", nil, nil, fmt.Errorf("invalid Debian restriction %q", raw)
			}
			content := raw[i+1 : i+1+end]
			if strings.ContainsAny(content, "[]<>()") || strings.Contains(content, "((") {
				return "", nil, nil, fmt.Errorf("invalid Debian restriction %q", raw)
			}
			fields := strings.Fields(content)
			if len(fields) == 0 {
				return "", nil, nil, fmt.Errorf("empty Debian restriction %q", raw)
			}
			for _, field := range fields {
				if err := validateRestrictionTerm(field, ch == '<'); err != nil {
					return "", nil, nil, fmt.Errorf("invalid Debian restriction %q", raw)
				}
			}
			if ch == '[' {
				archGroups = append(archGroups, fields)
			} else {
				profileGroups = append(profileGroups, fields)
			}
			i += end + 1
			core.WriteByte(' ')
		default:
			core.WriteByte(ch)
		}
	}
	if inParen {
		return "", nil, nil, fmt.Errorf("invalid Debian dependency %q", raw)
	}
	return core.String(), archGroups, profileGroups, nil
}

func validateRestrictionTerm(term string, profile bool) error {
	name := strings.TrimPrefix(term, "!")
	if name == "" || strings.HasPrefix(name, "!") {
		return fmt.Errorf("invalid restriction term")
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || (!profile && (r == '*' || r == '.'))
		if !ok || (i == 0 && (r == '-' || r == '_')) {
			return fmt.Errorf("invalid restriction term")
		}
	}
	return nil
}

// canonicalArchCPU folds alias spellings of the same Debian CPU architecture.
func canonicalArchCPU(arch string) string {
	switch strings.ToLower(arch) {
	case "aarch64":
		return "arm64"
	case "x86_64":
		return "amd64"
	case "i686":
		return "i386"
	default:
		return strings.ToLower(arch)
	}
}

func matchDebianArchitecturePattern(pattern, architecture, operatingSystem string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	arch := strings.ToLower(strings.TrimSpace(architecture))
	osName := strings.ToLower(operatingSystem)
	if osName == "android" {
		osName = "linux"
	}
	archOS, archCPU := osName, arch
	if i := strings.Index(arch, "-"); i >= 0 {
		archOS, archCPU = arch[:i], arch[i+1:]
	}
	archCPU = canonicalArchCPU(archCPU)
	if p == "any" || p == "*" || p == arch {
		return true
	}
	if i := strings.Index(p, "-"); i >= 0 {
		pOS, pCPU := p[:i], p[i+1:]
		osMatch := pOS == "any" || pOS == "*" || pOS == archOS
		cpuMatch := pCPU == "any" || pCPU == "*" || canonicalArchCPU(pCPU) == archCPU
		return osMatch && cpuMatch
	}
	return canonicalArchCPU(p) == archCPU || p == archOS
}

// archQualifierApplies evaluates a Policy 7.1 multi-arch qualifier (`:any`,
// `:native`, `:all`, or a specific architecture) against the host arch.
func archQualifierApplies(qualifier, architecture string) (bool, error) {
	q := strings.ToLower(strings.TrimSpace(qualifier))
	if q == "" {
		return false, fmt.Errorf("empty Debian architecture qualifier")
	}
	for _, r := range q {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false, fmt.Errorf("invalid Debian architecture qualifier %q", qualifier)
		}
	}
	switch q {
	case "any", "native", "all":
		return true, nil
	}
	return canonicalArchCPU(q) == canonicalArchCPU(architecture), nil
}

func parseDebDependencyAlternative(raw, architecture string) (string, string, bool, error) {
	if raw == "" {
		return "", "", false, fmt.Errorf("empty Debian dependency alternative")
	}
	name := raw
	constraint := ""
	qualifier := ""
	hasQualifier := false
	if open := strings.Index(raw, "("); open >= 0 {
		name = strings.TrimSpace(raw[:open])
		rest := raw[open+1:]
		closeIdx := strings.IndexByte(rest, ')')
		if closeIdx < 0 {
			return "", "", false, fmt.Errorf("invalid Debian dependency %q", raw)
		}
		after := strings.TrimSpace(rest[closeIdx+1:])
		if strings.HasPrefix(after, ":") {
			hasQualifier = true
			qualifier = strings.TrimSpace(after[1:])
			if strings.ContainsAny(qualifier, " \t\n\r") {
				return "", "", false, fmt.Errorf("invalid Debian dependency %q", raw)
			}
		} else if after != "" {
			return "", "", false, fmt.Errorf("invalid Debian dependency constraint %q", raw)
		}
		parts := strings.Fields(strings.TrimSpace(rest[:closeIdx]))
		if len(parts) == 1 {
			// Whitespace between operator and version is optional for dpkg.
			for _, prefix := range []string{"<<", ">>", "<=", ">=", "<", ">", "="} {
				if strings.HasPrefix(parts[0], prefix) && len(parts[0]) > len(prefix) {
					parts = []string{prefix, strings.TrimPrefix(parts[0], prefix)}
					break
				}
			}
		}
		if len(parts) != 2 {
			return "", "", false, fmt.Errorf("invalid Debian dependency constraint %q", raw)
		}
		// "<" and ">" are the legacy dpkg spellings of "<=" and ">=".
		op := map[string]string{"=": "==", ">=": ">=", "<=": "<=", ">>": ">", "<<": "<", ">": ">=", "<": "<="}[parts[0]]
		if op == "" || !version.ParseDebian(parts[1]).Valid {
			return "", "", false, fmt.Errorf("unsupported Debian dependency constraint %q", raw)
		}
		constraint = op + parts[1]
	} else if strings.ContainsAny(raw, "()") {
		return "", "", false, fmt.Errorf("invalid Debian dependency %q", raw)
	}
	// A colon in the name part (the segment before any "(") is a multi-arch
	// qualifier. Epoch colons inside a parenthesized constraint such as
	// (>= 1:4.1.1) never reach here: name stops at "(", so they stay version.
	if colon := strings.Index(name, ":"); colon >= 0 {
		if hasQualifier {
			return "", "", false, fmt.Errorf("duplicate Debian architecture qualifier %q", raw)
		}
		hasQualifier = true
		qualifier = name[colon+1:]
		if strings.Contains(qualifier, ":") {
			return "", "", false, fmt.Errorf("invalid Debian architecture qualifier %q", raw)
		}
		name = name[:colon]
	}
	if hasQualifier {
		applies, err := archQualifierApplies(qualifier, architecture)
		if err != nil {
			return "", "", false, err
		}
		if !applies {
			return "", "", false, nil
		}
	}
	name = strings.TrimSpace(name)
	if !version.IsValidPackageName(name) {
		return "", "", false, fmt.Errorf("invalid Debian dependency package name %q", name)
	}
	return name, constraint, true, nil
}
