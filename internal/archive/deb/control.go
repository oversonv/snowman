package deb

import (
	"fmt"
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
