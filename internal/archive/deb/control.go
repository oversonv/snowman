package deb

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// ParseControlFieldsStrict parses RFC822-style Debian control fields, rejecting
// invalid field names, orphan continuations, and duplicate keys.
func ParseControlFieldsStrict(raw string) (map[string]string, error) {
	fields := map[string]string{}
	current := ""
	for lineNumber, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if current == "" {
				return nil, fmt.Errorf("orphan continuation on line %d", lineNumber+1)
			}
			fields[current] += "\n" + strings.TrimLeft(line, " \t")
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || !validControlFieldName(key) {
			return nil, fmt.Errorf("invalid control field on line %d", lineNumber+1)
		}
		current = strings.ToLower(key)
		if _, exists := fields[current]; exists {
			return nil, fmt.Errorf("duplicate control field %q", key)
		}
		fields[current] = strings.TrimSpace(value)
	}
	return fields, nil
}

func validControlFieldName(value string) bool {
	if value == "" {
		return false
	}
	for _, ch := range value {
		if !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
			return false
		}
	}
	return true
}

// SplitControlParagraphs splits a Debian control/Packages/status file into paragraphs.
func SplitControlParagraphs(raw string) []string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	paragraphs := []string{}
	var current []string
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if len(current) > 0 {
				paragraphs = append(paragraphs, strings.Join(current, "\n"))
				current = nil
			}
			continue
		}
		current = append(current, line)
	}
	if len(current) > 0 {
		paragraphs = append(paragraphs, strings.Join(current, "\n"))
	}
	return paragraphs
}

// ReadDebControlTarMetadata extracts the Debian control file and returns the
// names of maintainer scripts/triggers found beside it. Snowman records these
// names for user visibility but never executes package-provided scripts:
// installs are declarative (unpack + profile switch), like `nix profile install`.
func ReadDebControlTarMetadata(raw []byte) ([]byte, map[string][]byte, []string, error) {
	tr := tar.NewReader(bytes.NewReader(raw))
	var control []byte
	maintainerScripts := []string{}
	scriptContents := map[string][]byte{}
	seenScripts := map[string]bool{}
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, nil, fmt.Errorf("invalid control.tar archive: %w", err)
		}
		name, normalizeErr := normalizeDebPayloadPath(header.Name)
		if normalizeErr != nil {
			return nil, nil, nil, fmt.Errorf("invalid control.tar path: %w", normalizeErr)
		}
		baseName := path.Base(name)
		switch baseName {
		case "preinst", "postinst", "prerm", "postrm", "config", "triggers":
			// Debian control members are top-level files (usually prefixed by
			// ./). Do not mistake a nested payload-like filename for a hook.
			if name != baseName {
				continue
			}
			//lint:ignore SA1019 pre-POSIX tar entries use TypeRegA ('\0'); real control.tar archives must keep being accepted
			if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return nil, nil, nil, fmt.Errorf("Debian maintainer member %q is not a regular file", baseName)
			}
			if seenScripts[baseName] {
				return nil, nil, nil, fmt.Errorf("control.tar contains duplicate maintainer member %q", baseName)
			}
			seenScripts[baseName] = true
			maintainerScripts = append(maintainerScripts, baseName)
			content, err := io.ReadAll(io.LimitReader(tr, maxDebControlSize+1))
			if err != nil {
				return nil, nil, nil, err
			}
			if int64(len(content)) > maxDebControlSize {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return nil, nil, nil, fmt.Errorf("Debian maintainer script %q exceeds size limit", baseName)
			}
			scriptContents[baseName] = content
		case "control":
			if control != nil {
				return nil, nil, nil, fmt.Errorf("control.tar contains duplicate control files")
			}
			//lint:ignore SA1019 pre-POSIX tar entries use TypeRegA ('\0'); real control.tar archives must keep being accepted
			if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return nil, nil, nil, fmt.Errorf("Debian control member is not a regular file")
			}
			content, err := io.ReadAll(io.LimitReader(tr, maxDebControlSize+1))
			if err != nil {
				return nil, nil, nil, err
			}
			if int64(len(content)) > maxDebControlSize {
				//lint:ignore ST1005 "Debian" is a proper noun; Go's error-string convention explicitly allows capitalized proper nouns
				return nil, nil, nil, fmt.Errorf("Debian control file exceeds size limit")
			}
			control = content
		}
	}
	if control == nil {
		return nil, nil, nil, fmt.Errorf("control.tar does not contain a control file")
	}
	sort.Strings(maintainerScripts)
	return control, scriptContents, maintainerScripts, nil
}
