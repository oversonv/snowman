package version

import (
	"fmt"
	"strings"
)

type DebianVersion struct {
	Epoch    string
	Upstream string
	Revision string
	Valid    bool
}

// ParseDebian parses a Debian version string into epoch, upstream, and revision.
//
// Valid means "the Debian version ordering rules accept this string" (INT-11), matching Debian's
// parse_version hard-error boundary rather than full Debian Policy:
// the Debian version parser rejects (rc 2) only on an empty/non-numeric/oversized epoch,
// nothing after the epoch colon, an empty upstream, an empty revision,
// and embedded whitespace. Everything else — a non-digit first upstream
// character, "..", a trailing ".", characters outside the Policy sets
// such as "_" — is a warning at most and still orders normally, so
// it is accepted here and ordered bytewise using Debian version ordering. Bytes <= 0x20 and
// 0x7f are rejected (embedded-space class / control bytes cannot appear
// in a parsed control field); bytes >= 0x80 order as unsigned bytes,
// matching Debian version ordering. An empty string is invalid even though the Debian version grammar
// CLI treats it as version 0: here it denotes a missing field.
func ParseDebian(value string) DebianVersion {
	if value == "" {
		return DebianVersion{}
	}
	for i := 0; i < len(value); i++ {
		if value[i] <= 0x20 || value[i] == 0x7f {
			return DebianVersion{}
		}
	}
	v := DebianVersion{Epoch: "0", Revision: "0"}
	if colon := strings.IndexByte(value, ':'); colon >= 0 {
		if colon == 0 || colon+1 == len(value) {
			return DebianVersion{}
		}
		for _, ch := range value[:colon] {
			if ch < '0' || ch > '9' {
				return DebianVersion{}
			}
		}
		if !epochWithinDebianVersionLimit(value[:colon]) {
			return DebianVersion{}
		}
		v.Epoch = value[:colon]
		value = value[colon+1:]
	}
	if dash := strings.LastIndexByte(value, '-'); dash >= 0 {
		v.Revision = value[dash+1:]
		value = value[:dash]
		if v.Revision == "" {
			return DebianVersion{}
		}
	}
	if value == "" {
		return DebianVersion{}
	}
	v.Upstream = value
	v.Valid = true
	return v
}

// parseDebianStrict is the pre-INT-11 strict Debian validity check,
// retained ONLY for IsValid (user-spec validation). ParseDebian above is
// deliberately lenient (Debian-version-orderable) for repository/index and SPKG metadata
// data; user-supplied versions in install/freeze specs must stay strict
// so garbage like "latest" or "1..0" is rejected at parse time with a
// usage error instead of flowing into store lookups. Do not use this
// for repository-index and SPKG package metadata paths.
func parseDebianStrict(value string) DebianVersion {
	if value == "" || value != strings.TrimSpace(value) {
		return DebianVersion{}
	}
	for i := 0; i < len(value); i++ {
		if value[i] > 0x7f || value[i] <= 0x20 {
			return DebianVersion{}
		}
	}
	v := DebianVersion{Epoch: "0", Revision: "0"}
	if colon := strings.IndexByte(value, ':'); colon >= 0 {
		if colon == 0 {
			return DebianVersion{}
		}
		for _, ch := range value[:colon] {
			if ch < '0' || ch > '9' {
				return DebianVersion{}
			}
		}
		v.Epoch = value[:colon]
		value = value[colon+1:]
	}
	if dash := strings.LastIndexByte(value, '-'); dash >= 0 {
		v.Revision = value[dash+1:]
		value = value[:dash]
		if v.Revision == "" {
			return DebianVersion{}
		}
		for _, ch := range v.Revision {
			if !isDebianRevisionChar(ch) {
				return DebianVersion{}
			}
		}
	}
	if value == "" || value[0] < '0' || value[0] > '9' || strings.HasSuffix(value, ".") || strings.Contains(value, "..") {
		return DebianVersion{}
	}
	for _, ch := range value {
		if !isDebianUpstreamChar(ch) {
			return DebianVersion{}
		}
	}
	v.Upstream = value
	v.Valid = true
	return v
}

func isDebianUpstreamChar(ch rune) bool {
	return ch >= '0' && ch <= '9' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || strings.ContainsRune(".+:~-", ch)
}

func isDebianRevisionChar(ch rune) bool {
	return ch >= '0' && ch <= '9' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'Z' || strings.ContainsRune(".+~", ch)
}

// epochWithinDebianVersionLimit reports whether a digit-string epoch fits Debian's
// signed-int epoch ("epoch in version is too big" above 2147483647).
func epochWithinDebianVersionLimit(epoch string) bool {
	trimmed := strings.TrimLeft(epoch, "0")
	if len(trimmed) > 10 {
		return false
	}
	return len(trimmed) < 10 || trimmed <= "2147483647"
}

func debianCharOrder(ch byte) int {
	switch {
	case ch == '~':
		return -1
	case ch == 0:
		return 0
	case ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z':
		return int(ch)
	default:
		return int(ch) + 256
	}
}

func debianRevisionCompare(a, b string) int {
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for (i < len(a) && (a[i] < '0' || a[i] > '9')) || (j < len(b) && (b[j] < '0' || b[j] > '9')) {
			var ac, bc byte
			if i < len(a) && (a[i] < '0' || a[i] > '9') {
				ac = a[i]
			}
			if j < len(b) && (b[j] < '0' || b[j] > '9') {
				bc = b[j]
			}
			ao, bo := debianCharOrder(ac), debianCharOrder(bc)
			if ao < bo {
				return -1
			}
			if ao > bo {
				return 1
			}
			if ac != 0 {
				i++
			}
			if bc != 0 {
				j++
			}
		}
		for i < len(a) && a[i] == '0' {
			i++
		}
		for j < len(b) && b[j] == '0' {
			j++
		}
		startI, startJ := i, j
		for i < len(a) && a[i] >= '0' && a[i] <= '9' {
			i++
		}
		for j < len(b) && b[j] >= '0' && b[j] <= '9' {
			j++
		}
		lenI, lenJ := i-startI, j-startJ
		if lenI < lenJ {
			return -1
		}
		if lenI > lenJ {
			return 1
		}
		if lenI > 0 {
			if c := strings.Compare(a[startI:i], b[startJ:j]); c < 0 {
				return -1
			} else if c > 0 {
				return 1
			}
		}
	}
	return 0
}

// CompareDebian compares two Debian-compatible package version strings.
// SPKG metadata may retain upstream versions in this syntax; no host package
// manager is used to parse or compare them.
func CompareDebian(a, b string) (int, error) {
	va, vb := ParseDebian(a), ParseDebian(b)
	if !va.Valid || !vb.Valid {
		return 0, fmt.Errorf("invalid Debian version comparison: %q, %q", a, b)
	}
	if c := compareNumericStrings(va.Epoch, vb.Epoch); c != 0 {
		return c, nil
	}
	if c := debianRevisionCompare(va.Upstream, vb.Upstream); c != 0 {
		return c, nil
	}
	return debianRevisionCompare(va.Revision, vb.Revision), nil
}

// Compare compares two version strings using PEP 440 or Debian ordering.
//
// Ambiguity decision: a bare hyphen form such as "1.0-1" is both a valid
// PEP 440 post release (1.0.post1) and a valid Debian version (upstream 1.0,
// revision 1), and Compare has no channel/scheme context to disambiguate.
// When both sides parse as PEP 440 and at least one side spells the post
// release explicitly (post/rev/r, e.g. "1.0.post1"), the pair is treated as
// PEP 440, so "1.0-1" == "1.0.post1". Pairs with no explicit post marker
// keep the previous dispatch (Debian when either side contains ":~-"),
// preserving Debian semantics for pure Debian strings such as "1.0-1" vs
// "1.0-2" and "1.0" vs "1.0-0".
func Compare(a, b string) (int, error) {
	pa, pb := parsePEP440(a), parsePEP440(b)
	if pa.Valid && pb.Valid && (hasExplicitPEP440Post(a, pa) || hasExplicitPEP440Post(b, pb)) {
		return ComparePEP440(a, b)
	}
	if strings.ContainsAny(a+b, ":~-") {
		if cmp, err := CompareDebian(a, b); err == nil {
			return cmp, nil
		}
	}
	if pa.Valid && pb.Valid {
		return ComparePEP440(a, b)
	}
	return CompareDebian(a, b)
}

// compareConstraint checks whether candidate satisfies (op wanted).
func compareConstraint(candidate, wanted, op string) (bool, error) {
	cmp, err := Compare(candidate, wanted)
	if err != nil {
		return false, err
	}
	switch op {
	case "==", "=", "===":
		return cmp == 0, nil
	case "!=":
		return cmp != 0, nil
	case ">=":
		return cmp >= 0, nil
	case "<=":
		return cmp <= 0, nil
	case ">", ">>":
		return cmp > 0, nil
	case "<", "<<":
		return cmp < 0, nil
	default:
		return false, fmt.Errorf("unsupported version operator %q", op)
	}
}
