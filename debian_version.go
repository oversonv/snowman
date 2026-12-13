package snowman

import "github.com/oversonv/snowman/internal/version"

func compareDebianVersions(a, b string) (int, error) {
	return version.CompareDebian(a, b)
}

func compareVersions(a, b string) (int, error) {
	return version.Compare(a, b)
}
