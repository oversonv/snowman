package platform

import "runtime"

const (
	GOOS   = runtime.GOOS
	GOARCH = runtime.GOARCH
)

// DebianArchitecture returns the Debian/Termux architecture name for the current host.
func DebianArchitecture() string {
	if GOOS == "android" {
		switch GOARCH {
		case "arm64":
			return "aarch64"
		case "arm":
			return "arm"
		case "386":
			return "i686"
		case "amd64":
			return "x86_64"
		}
	}
	switch GOARCH {
	case "arm64":
		return "arm64"
	case "arm":
		return "armhf"
	case "386":
		return "i386"
	case "amd64":
		return "amd64"
	case "ppc64le":
		return "ppc64el"
	case "riscv64":
		return "riscv64"
	case "s390x":
		return "s390x"
	default:
		return GOARCH
	}
}
