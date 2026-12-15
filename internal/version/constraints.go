package version

import (
	"fmt"
	"strings"
)

// SpecifierRequestsPrerelease reports whether any clause in constraints explicitly
// names a PEP 440 prerelease or dev version.
func SpecifierRequestsPrerelease(constraints string) bool {
	for _, part := range strings.Split(constraints, ",") {
		part = strings.TrimSpace(part)
		for _, op := range []string{">=", "<=", "===", "==", "!=", "~=", ">>", "<<", ">", "<"} {
			if strings.HasPrefix(part, op) {
				wanted := strings.TrimSpace(strings.TrimPrefix(part, op))
				if parsed := parsePEP440(wanted); parsed.Valid && (parsed.PreRank < 3 || parsed.Dev != nil) {
					return true
				}
				break
			}
		}
	}
	return false
}

// Satisfies reports whether version satisfies comma-separated version constraints.
func Satisfies(version, constraints string) (bool, error) {
	if strings.TrimSpace(constraints) == "" {
		return true, nil
	}
	for _, part := range strings.Split(constraints, ",") {
		part = strings.TrimSpace(part)
		op := ""
		for _, candidate := range []string{">=", "<=", "===", "==", "!=", "~=", ">>", "<<", ">", "<"} {
			if strings.HasPrefix(part, candidate) {
				op = candidate
				break
			}
		}
		if op == "" {
			return false, fmt.Errorf("unsupported version constraint %q", part)
		}
		wanted := strings.TrimSpace(strings.TrimPrefix(part, op))
		if wanted == "" {
			return false, fmt.Errorf("missing version in constraint %q", part)
		}
		if op == "===" {
			if !strings.EqualFold(version, wanted) {
				return false, nil
			}
			continue
		}

		if strings.HasSuffix(wanted, ".*") {
			if op != "==" && op != "!=" {
				return false, fmt.Errorf("wildcard versions are only valid with == and !=")
			}
			prefix := parsePEP440(strings.TrimSuffix(wanted, ".*"))
			if !prefix.Valid || prefix.PreRank != 3 || prefix.Post != nil || prefix.Dev != nil || len(prefix.Local) != 0 {
				return false, fmt.Errorf("invalid PEP 440 wildcard version %q", wanted)
			}
			matched, err := matchesReleasePrefix(version, prefix, len(prefix.Release))
			if err != nil {
				return false, err
			}
			if op == "!=" {
				matched = !matched
			}
			if !matched {
				return false, nil
			}
			continue
		}

		candidateVersion := parsePEP440(version)
		wantedVersion := parsePEP440(wanted)
		// An explicit PEP 440 post marker on either side (see Compare) keeps
		// the pair on the PEP 440 path even if the other side uses the bare
		// hyphen form; otherwise ":~-" still routes to Debian via Compare.
		explicitPost := hasExplicitPEP440Post(version, candidateVersion) || hasExplicitPEP440Post(wanted, wantedVersion)
		if !candidateVersion.Valid || !wantedVersion.Valid || (strings.ContainsAny(version+wanted, ":~-") && !explicitPost) || op == ">>" || op == "<<" {
			return compareConstraint(version, wanted, op)
		}
		if op != "==" && op != "!=" && len(wantedVersion.Local) != 0 {
			return false, fmt.Errorf("local versions are not valid with %s", op)
		}
		if len(wantedVersion.Local) == 0 {
			candidateVersion.Local = nil
		}
		cmp := compareParsedPEP440(candidateVersion, wantedVersion)
		pass := false
		switch op {
		case "==", "=":
			pass = cmp == 0
		case "!=":
			pass = cmp != 0
		case ">=":
			pass = cmp >= 0
		case "<=":
			pass = cmp <= 0
		case ">", ">>":
			pass = cmp > 0
			if pass && candidateVersion.Post != nil && wantedVersion.Post == nil && sameRelease(candidateVersion, wantedVersion) && candidateVersion.PreRank == wantedVersion.PreRank && compareNumericStrings(candidateVersion.PreNum, wantedVersion.PreNum) == 0 {
				pass = false
			}
		case "<", "<<":
			pass = cmp < 0
			if pass && (candidateVersion.PreRank < 3 || candidateVersion.Dev != nil) && wantedVersion.PreRank == 3 && wantedVersion.Dev == nil && sameRelease(candidateVersion, wantedVersion) {
				pass = false
			}
		case "~=":
			if len(wantedVersion.Release) < 2 {
				return false, fmt.Errorf("~= requires at least two release components")
			}
			if cmp >= 0 {
				var err error
				pass, err = matchesReleasePrefix(version, wantedVersion, len(wantedVersion.Release)-1)
				if err != nil {
					return false, err
				}
			}
		}
		if !pass {
			return false, nil
		}
	}
	return true, nil
}
