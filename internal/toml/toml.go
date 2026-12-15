// Package toml implements the TOML value and table subset used by Snowman.
// It intentionally has no third-party dependencies. Supported values are
// strings, booleans, numbers, arrays, and inline tables; documents may contain
// ordinary tables and array-of-table declarations.
package toml

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxNestingDepth bounds recursive-descent parsing of nested arrays and
// inline tables. Snowman settings/profile/package documents nest only a
// few levels deep, so 100 is generous while keeping stack use trivial and
// preventing a crafted deeply nested value from exhausting the goroutine
// stack (a fatal, unrecoverable error in Go).
const maxNestingDepth = 100

// Parse parses the TOML forms used by package manifests, settings, and profiles.
// Duplicate keys/tables, malformed values, and mixed table/array declarations
// are rejected instead of being silently overwritten.
func Parse(input string) (map[string]any, error) {
	root := make(map[string]any)
	current := root
	inTable := false
	lines := strings.Split(input, "\n")

	for i := 0; i < len(lines); i++ {
		lineNumber := i + 1
		line := strings.TrimSpace(stripComment(lines[i]))
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "[") {
			if strings.HasPrefix(line, "[[") {
				if !strings.HasSuffix(line, "]] ") && !strings.HasSuffix(line, "]]") {
					return nil, atLine(lineNumber, "malformed array-table header")
				}
				name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "[["), "]]"))
				if !validKey(name) {
					return nil, atLine(lineNumber, "unsupported array-table name %q", name)
				}
				var entries []any
				if existing, ok := root[name]; ok {
					var valid bool
					entries, valid = existing.([]any)
					if !valid || len(entries) == 0 {
						return nil, atLine(lineNumber, "table %q is declared more than once or mixed with an array value", name)
					}
				}
				table := make(map[string]any)
				root[name] = append(entries, table)
				current = table
				inTable = true
				continue
			}
			if !strings.HasSuffix(line, "]") {
				return nil, atLine(lineNumber, "malformed table header")
			}
			name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
			if !validKey(name) {
				return nil, atLine(lineNumber, "unsupported table name %q", name)
			}
			if _, exists := root[name]; exists {
				return nil, atLine(lineNumber, "table %q is declared more than once", name)
			}
			table := make(map[string]any)
			root[name] = table
			current = table
			inTable = false
			continue
		}

		statement := line
		for valueBalance(statement) > 0 {
			i++
			if i >= len(lines) {
				return nil, atLine(lineNumber, "unterminated array or inline table")
			}
			next := strings.TrimSpace(stripComment(lines[i]))
			if next != "" {
				statement += "\n" + next
			}
		}
		key, rawValue, ok := splitAssignment(statement)
		if !ok || !validKey(key) {
			return nil, atLine(lineNumber, "expected key = value")
		}
		// Snowman's historic channels format treats enabled/channels declarations
		// following [[channels]] blocks as document-level settings. Preserve that
		// compatibility convention rather than attaching those keys to the last
		// channel table.
		if inTable && (key == "enabled" || key == "channels") {
			current = root
			inTable = false
		}
		if _, exists := current[key]; exists {
			return nil, atLine(lineNumber, "duplicate key %q", key)
		}
		value, err := parseValue(rawValue)
		if err != nil {
			return nil, atLine(lineNumber, "%v", err)
		}
		current[key] = value
	}
	return root, nil
}

func atLine(line int, format string, args ...any) error {
	return fmt.Errorf("TOML line %d: %s", line, fmt.Sprintf(format, args...))
}

func validKey(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		if !(r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func splitAssignment(s string) (string, string, bool) {
	quoted := rune(0)
	escaped := false
	for i, r := range s {
		if escaped {
			escaped = false
			continue
		}
		if quoted == '"' && r == '\\' {
			escaped = true
			continue
		}
		if quoted != 0 {
			if r == quoted {
				quoted = 0
			}
			continue
		}
		if r == '"' || r == '\'' {
			quoted = r
			continue
		}
		if r == '=' {
			key := strings.TrimSpace(s[:i])
			value := strings.TrimSpace(s[i+1:])
			return key, value, value != ""
		}
	}
	return "", "", false
}

func stripComment(s string) string {
	quoted := rune(0)
	escaped := false
	for i, r := range s {
		if escaped {
			escaped = false
			continue
		}
		if quoted == '"' && r == '\\' {
			escaped = true
			continue
		}
		if quoted != 0 {
			if r == quoted {
				quoted = 0
			}
			continue
		}
		if r == '"' || r == '\'' {
			quoted = r
			continue
		}
		if r == '#' {
			return s[:i]
		}
	}
	return s
}

// valueBalance returns the number of unclosed array/table delimiters.
func valueBalance(s string) int {
	balance := 0
	quoted := rune(0)
	escaped := false
	for _, r := range s {
		if escaped {
			escaped = false
			continue
		}
		if quoted == '"' && r == '\\' {
			escaped = true
			continue
		}
		if quoted != 0 {
			if r == quoted {
				quoted = 0
			}
			continue
		}
		if r == '"' || r == '\'' {
			quoted = r
			continue
		}
		switch r {
		case '[', '{':
			balance++
		case ']', '}':
			balance--
		}
	}
	return balance
}

type valueParser struct {
	runes []rune
	pos   int
}

func parseValue(raw string) (any, error) {
	p := &valueParser{runes: []rune(strings.TrimSpace(raw))}
	value, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.pos != len(p.runes) {
		return nil, fmt.Errorf("unexpected TOML value suffix %q", string(p.runes[p.pos:]))
	}
	return value, nil
}

func (p *valueParser) space() {
	for p.pos < len(p.runes) && (p.runes[p.pos] == ' ' || p.runes[p.pos] == '\t' || p.runes[p.pos] == '\n' || p.runes[p.pos] == '\r') {
		p.pos++
	}
}

// value parses a value nested depth containers deep (0 at the top level).
// Entering an array or inline table increments the depth; beyond
// maxNestingDepth it fails with a normal error instead of recursing until
// the goroutine stack is exhausted.
func (p *valueParser) value(depth int) (any, error) {
	p.space()
	if p.pos >= len(p.runes) {
		return nil, fmt.Errorf("missing TOML value")
	}
	switch p.runes[p.pos] {
	case '"', '\'':
		return p.stringValue()
	case '[':
		if depth >= maxNestingDepth {
			return nil, fmt.Errorf("TOML value nesting exceeds maximum depth of %d", maxNestingDepth)
		}
		return p.arrayValue(depth + 1)
	case '{':
		if depth >= maxNestingDepth {
			return nil, fmt.Errorf("TOML value nesting exceeds maximum depth of %d", maxNestingDepth)
		}
		return p.inlineTable(depth + 1)
	default:
		return p.bareValue()
	}
}

func (p *valueParser) stringValue() (string, error) {
	quote := p.runes[p.pos]
	p.pos++
	var out strings.Builder
	for p.pos < len(p.runes) {
		r := p.runes[p.pos]
		p.pos++
		if r == quote {
			return out.String(), nil
		}
		if r != '\\' || quote == '\'' {
			out.WriteRune(r)
			continue
		}
		if p.pos >= len(p.runes) {
			return "", fmt.Errorf("unterminated TOML escape")
		}
		escape := p.runes[p.pos]
		p.pos++
		switch escape {
		case 'b':
			out.WriteByte('\b')
		case 't':
			out.WriteByte('\t')
		case 'n':
			out.WriteByte('\n')
		case 'f':
			out.WriteByte('\f')
		case 'r':
			out.WriteByte('\r')
		case '"':
			out.WriteByte('"')
		case '\\':
			out.WriteByte('\\')
		case 'u', 'U':
			digits := 4
			if escape == 'U' {
				digits = 8
			}
			if p.pos+digits > len(p.runes) {
				return "", fmt.Errorf("short Unicode escape")
			}
			hex := string(p.runes[p.pos : p.pos+digits])
			p.pos += digits
			code, err := strconv.ParseUint(hex, 16, 32)
			if err != nil || !utf8.ValidRune(rune(code)) {
				return "", fmt.Errorf("invalid Unicode escape %q", hex)
			}
			out.WriteRune(rune(code))
		default:
			return "", fmt.Errorf("invalid TOML escape \\%c", escape)
		}
	}
	return "", fmt.Errorf("unterminated TOML string")
}

func (p *valueParser) arrayValue(depth int) ([]any, error) {
	p.pos++ // [
	values := []any{}
	p.space()
	if p.take(']') {
		return values, nil
	}
	for {
		value, err := p.value(depth)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
		p.space()
		if p.take(']') {
			return values, nil
		}
		if !p.take(',') {
			return nil, fmt.Errorf("expected comma or ] in TOML array")
		}
		p.space()
		if p.take(']') {
			return values, nil
		} // TOML permits a trailing comma in arrays.
	}
}

func (p *valueParser) inlineTable(depth int) (map[string]any, error) {
	p.pos++ // {
	values := make(map[string]any)
	p.space()
	if p.take('}') {
		return values, nil
	}
	for {
		start := p.pos
		for p.pos < len(p.runes) && p.runes[p.pos] != '=' && p.runes[p.pos] != ',' && p.runes[p.pos] != '}' {
			p.pos++
		}
		if p.pos >= len(p.runes) || p.runes[p.pos] != '=' {
			return nil, fmt.Errorf("expected key = value in TOML inline table")
		}
		key := strings.TrimSpace(string(p.runes[start:p.pos]))
		if !validKey(key) {
			return nil, fmt.Errorf("invalid TOML inline-table key %q", key)
		}
		p.pos++
		if _, exists := values[key]; exists {
			return nil, fmt.Errorf("duplicate TOML inline-table key %q", key)
		}
		value, err := p.value(depth)
		if err != nil {
			return nil, err
		}
		values[key] = value
		p.space()
		if p.take('}') {
			return values, nil
		}
		if !p.take(',') {
			return nil, fmt.Errorf("expected comma or } in TOML inline table")
		}
		p.space()
		if p.pos < len(p.runes) && p.runes[p.pos] == '}' {
			return nil, fmt.Errorf("trailing comma in TOML inline table")
		}
	}
}

func (p *valueParser) bareValue() (any, error) {
	start := p.pos
	for p.pos < len(p.runes) && p.runes[p.pos] != ',' && p.runes[p.pos] != ']' && p.runes[p.pos] != '}' {
		p.pos++
	}
	token := strings.TrimSpace(string(p.runes[start:p.pos]))
	switch token {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "":
		return nil, fmt.Errorf("missing TOML value")
	}
	if integer, err := strconv.ParseInt(strings.ReplaceAll(token, "_", ""), 0, 64); err == nil {
		return integer, nil
	}
	if number, err := strconv.ParseFloat(strings.ReplaceAll(token, "_", ""), 64); err == nil {
		return number, nil
	}
	return nil, fmt.Errorf("unsupported or invalid bare TOML value %q", token)
}

func (p *valueParser) take(want rune) bool {
	if p.pos < len(p.runes) && p.runes[p.pos] == want {
		p.pos++
		return true
	}
	return false
}

// Quote returns a TOML basic string literal.
func Quote(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\b':
			out.WriteString(`\b`)
		case '\t':
			out.WriteString(`\t`)
		case '\n':
			out.WriteString(`\n`)
		case '\f':
			out.WriteString(`\f`)
		case '\r':
			out.WriteString(`\r`)
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&out, `\u%04X`, r)
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

// QuoteArray serializes a slice of strings as a TOML array.
func QuoteArray(values []string) string {
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = Quote(value)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
