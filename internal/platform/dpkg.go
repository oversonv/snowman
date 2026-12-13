package platform

import (
	"os"
	"path/filepath"
	"strings"
)

// SystemPackageVersion returns the installed host dpkg version for name, if any.
// The returned version is not validated; Debian version semantics belong to
// the caller (internal/version), keeping this package free of domain logic.
func SystemPackageVersion(name string) (string, bool) {
	statusPath := strings.TrimSpace(os.Getenv("SNOWMAN_DPKG_STATUS"))
	if statusPath == "" {
		switch GOOS {
		case "android":
			prefix := strings.TrimSpace(os.Getenv("PREFIX"))
			if prefix == "" {
				prefix = "/data/data/com.termux/files/usr"
			}
			statusPath = filepath.Join(prefix, "var", "lib", "dpkg", "status")
		case "linux":
			statusPath = "/var/lib/dpkg/status"
		default:
			return "", false
		}
	}
	raw, err := os.ReadFile(statusPath)
	if err != nil {
		return "", false
	}
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, paragraph := range strings.Split(normalized, "\n\n") {
		fields := parseDpkgFields(paragraph)
		if !strings.EqualFold(fields["package"], name) {
			continue
		}
		status := strings.Fields(fields["status"])
		if len(status) != 3 || status[1] != "ok" || status[2] != "installed" || fields["version"] == "" {
			return "", false
		}
		architecture := strings.TrimSpace(fields["architecture"])
		if architecture != "all" && !strings.EqualFold(architecture, DebianArchitecture()) {
			return "", false
		}
		return fields["version"], true
	}
	return "", false
}

func parseDpkgFields(paragraph string) map[string]string {
	fields := map[string]string{}
	var currentKey string
	for _, line := range strings.Split(paragraph, "\n") {
		if line == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if currentKey != "" {
				fields[currentKey] += "\n" + strings.TrimSpace(line)
			}
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		currentKey = strings.ToLower(strings.TrimSpace(key))
		fields[currentKey] = strings.TrimSpace(val)
	}
	return fields
}
