package snowman

import "github.com/oversonv/snowman/internal/version"

func parseDebianVersion(v string) version.DebianVersion {
	return version.ParseDebian(v)
}

func compareDebianVersions(a, b string) (int, error) {
	return version.CompareDebian(a, b)
}

func compareVersions(a, b string) (int, error) {
	return version.Compare(a, b)
}

func compareVersionConstraint(candidate, wanted, op string) (bool, error) {
	return version.CompareConstraint(candidate, wanted, op)
}
