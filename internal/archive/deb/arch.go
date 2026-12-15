package deb

import (
	"github.com/oversonv/snowman/internal/platform"
)

func debArchitectureMatches(arch string) bool {
	if arch == "all" {
		return true
	}
	return arch == platform.DebianArchitecture()
}

// GoArchitectureForDebian maps a Debian architecture name to a Go GOARCH value.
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
