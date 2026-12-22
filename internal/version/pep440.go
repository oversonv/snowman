package version

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	pep440Pattern           = regexp.MustCompile(`(?i)^v?(?:(\d+)!)?(\d+(?:\.\d+)*)(?:(?:[-_.]?)(a|b|c|rc|alpha|beta|pre|preview)(?:[-_.]?(\d+))?)?(?:(?:-(\d+))|(?:[-_.]?(post|rev|r)(?:[-_.]?(\d+))?))?(?:[-_.]?(dev)(?:[-_.]?(\d+))?)?(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)
	pep440LocalSplitPattern = regexp.MustCompile(`[-_.]`)
	// Matches an explicit PEP 440 post marker (post/rev/r), as opposed to the
	// bare hyphen-digit form (-N) which is also a Debian revision.
	pep440ExplicitPostPattern = regexp.MustCompile(`(?i)(?:^|[-_.0-9])(?:post|rev|r)(?:[-_.]?\d|$)`)
)

type pepVersion struct {
	Epoch   string
	Release []string
	PreRank int
	PreNum  string
	Post    *string
	Dev     *string
	Local   []string
	Valid   bool
}

// parsePEP440 parses a PEP 440 version string.
func parsePEP440(value string) pepVersion {
	if value != strings.TrimSpace(value) {
		return pepVersion{}
	}
	m := pep440Pattern.FindStringSubmatch(value)
	if m == nil {
		return pepVersion{}
	}
	v := pepVersion{Epoch: m[1], Release: strings.Split(m[2], "."), PreRank: 3, PreNum: "0", Valid: true}
	if v.Epoch == "" {
		v.Epoch = "0"
	}
	if m[3] != "" {
		switch strings.ToLower(m[3]) {
		case "a", "alpha":
			v.PreRank = 0
		case "b", "beta":
			v.PreRank = 1
		default:
			v.PreRank = 2
		}
		if m[4] != "" {
			v.PreNum = m[4]
		}
	} else if m[8] != "" {
		v.PreRank = -1
	}
	post := m[5]
	if post == "" && m[6] != "" {
		post = m[7]
		if post == "" {
			post = "0"
		}
	}
	if post != "" {
		v.Post = &post
	}
	if m[8] != "" {
		dev := m[9]
		if dev == "" {
			dev = "0"
		}
		v.Dev = &dev
	}
	if m[10] != "" {
		v.Local = append(v.Local, pep440LocalSplitPattern.Split(strings.ToLower(m[10]), -1)...)
	}
	return v
}

// hasExplicitPEP440Post reports whether value uses an explicit PEP 440 post
// marker (post/rev/r, e.g. ".post1") rather than only a bare hyphen post
// ("-1"). The local segment after '+' is ignored. A bare "-N" is ambiguous
// with a Debian revision, so it does not count as explicit.
func hasExplicitPEP440Post(value string, parsed pepVersion) bool {
	if !parsed.Valid || parsed.Post == nil {
		return false
	}
	if i := strings.IndexByte(value, '+'); i >= 0 {
		value = value[:i]
	}
	return pep440ExplicitPostPattern.MatchString(value)
}

// IsValid reports whether v is a valid PEP 440 or (strict) Debian
// version. This is the user-spec validation gate (install/freeze specs):
// it deliberately uses the strict Debian rules, unlike ParseDebian,
// whose lenient Debian ordering semantics also apply to SPKG packages carrying upstream Debian-style versions.
func IsValid(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] > 0x7f {
			return false
		}
	}
	return parsePEP440(v).Valid || parseDebianStrict(v).Valid
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// compareNumericStrings compares two unsigned decimal digit strings numerically.
func compareNumericStrings(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if a == "" {
		a = "0"
	}
	if b == "" {
		b = "0"
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}

func compareOptionalNumber(a, b *string, absentLow bool) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		if absentLow {
			return -1
		}
		return 1
	}
	if b == nil {
		if absentLow {
			return 1
		}
		return -1
	}
	return compareNumericStrings(*a, *b)
}

// compareParsedPEP440 compares two already-parsed PEP 440 versions.
func compareParsedPEP440(va, vb pepVersion) int {
	if c := compareNumericStrings(va.Epoch, vb.Epoch); c != 0 {
		return c
	}
	max := len(va.Release)
	if len(vb.Release) > max {
		max = len(vb.Release)
	}
	for i := 0; i < max; i++ {
		x, y := "0", "0"
		if i < len(va.Release) {
			x = va.Release[i]
		}
		if i < len(vb.Release) {
			y = vb.Release[i]
		}
		if c := compareNumericStrings(x, y); c != 0 {
			return c
		}
	}
	if va.PreRank < vb.PreRank {
		return -1
	}
	if va.PreRank > vb.PreRank {
		return 1
	}
	if c := compareNumericStrings(va.PreNum, vb.PreNum); c != 0 {
		return c
	}
	if c := compareOptionalNumber(va.Post, vb.Post, true); c != 0 {
		return c
	}
	if c := compareOptionalNumber(va.Dev, vb.Dev, false); c != 0 {
		return c
	}
	if len(va.Local) == 0 && len(vb.Local) != 0 {
		return -1
	}
	if len(va.Local) != 0 && len(vb.Local) == 0 {
		return 1
	}
	for i := 0; i < len(va.Local) && i < len(vb.Local); i++ {
		x, y := va.Local[i], vb.Local[i]
		xNumeric := isASCIIDigits(x)
		yNumeric := isASCIIDigits(y)
		var c int
		if xNumeric && yNumeric {
			c = compareNumericStrings(x, y)
		} else if xNumeric {
			c = 1
		} else if yNumeric {
			c = -1
		} else {
			c = strings.Compare(x, y)
		}
		if c != 0 {
			return c
		}
	}
	if len(va.Local) < len(vb.Local) {
		return -1
	}
	if len(va.Local) > len(vb.Local) {
		return 1
	}
	return 0
}

// ComparePEP440 compares two PEP 440 version strings.
func ComparePEP440(a, b string) (int, error) {
	va, vb := parsePEP440(a), parsePEP440(b)
	if !va.Valid || !vb.Valid {
		return 0, fmt.Errorf("invalid PEP 440 version comparison: %q, %q", a, b)
	}
	return compareParsedPEP440(va, vb), nil
}

// Equal reports whether versions a and b are equal.
func Equal(a, b string) bool {
	cmp, err := Compare(a, b)
	return err == nil && cmp == 0
}

// IsPEP440Prerelease reports whether value is a PEP 440 prerelease or dev version.
func IsPEP440Prerelease(value string) bool {
	v := parsePEP440(value)
	return v.Valid && (v.PreRank < 3 || v.Dev != nil)
}

// sameRelease reports whether two PEP 440 versions share the same epoch and release segments.
func sameRelease(a, b pepVersion) bool {
	if compareNumericStrings(a.Epoch, b.Epoch) != 0 {
		return false
	}
	max := len(a.Release)
	if len(b.Release) > max {
		max = len(b.Release)
	}
	for i := 0; i < max; i++ {
		x, y := "0", "0"
		if i < len(a.Release) {
			x = a.Release[i]
		}
		if i < len(b.Release) {
			y = b.Release[i]
		}
		if compareNumericStrings(x, y) != 0 {
			return false
		}
	}
	return true
}

// matchesReleasePrefix reports whether version matches the first count release segments of prefix.
func matchesReleasePrefix(version string, prefix pepVersion, count int) (bool, error) {
	candidate := parsePEP440(version)
	if !candidate.Valid || !prefix.Valid || count < 1 || len(candidate.Release) < count || len(prefix.Release) < count {
		return false, fmt.Errorf("invalid PEP 440 release prefix")
	}
	if compareNumericStrings(candidate.Epoch, prefix.Epoch) != 0 {
		return false, nil
	}
	for i := 0; i < count; i++ {
		if compareNumericStrings(candidate.Release[i], prefix.Release[i]) != 0 {
			return false, nil
		}
	}
	return true, nil
}
