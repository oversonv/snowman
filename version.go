package snowman

import "github.com/oversonv/snowman/internal/version"

func isValidVersion(v string) bool { return version.IsValid(v) }
func comparePEP440(a, b string) (int, error) {
	return version.ComparePEP440(a, b)
}
func versionsEqual(a, b string) bool { return version.Equal(a, b) }
func isPEP440Prerelease(v string) bool {
	return version.IsPEP440Prerelease(v)
}
func specifierRequestsPrerelease(constraints string) bool {
	return version.SpecifierRequestsPrerelease(constraints)
}
func versionSatisfies(ver, constraints string) (bool, error) {
	return version.Satisfies(ver, constraints)
}
