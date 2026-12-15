// Package toml implements the TOML value and table subset used by Snowman.
// It intentionally has no third-party dependencies. Supported values are
// strings (basic and literal, single-line), booleans, numbers, datetimes,
// arrays, and inline tables; documents may contain ordinary tables,
// array-of-table declarations, and dotted bare keys/headers (a.b, [a.b]).
//
// Documented limitations (INT-13): multiline (triple-quoted) strings
// and quoted keys ("a b" = ...) are not supported and fail with a parse
// error naming the construct. No snowman-generated file uses them; if a
// future schema needs free-text values, add multiline support then rather
// than speculatively widening this line-oriented parser.
package toml

import (
	"fmt"
	"strconv"
	"strings"
	"time"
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
				segments, segmentsOK := splitKey(name)
				if !segmentsOK {
					return nil, atLine(lineNumber, "unsupported array-table name %q", name)
				}
				parent, err := descendTable(root, segments, true)
				if err != nil {
					return nil, atLine(lineNumber, "%v", err)
				}
				leaf := segments[len(segments)-1]
				var entries []any
				if existing, ok := parent[leaf]; ok {
					var valid bool
					entries, valid = existing.([]any)
					if !valid || len(entries) == 0 {
						return nil, atLine(lineNumber, "table %q is declared more than once or mixed with an array value", name)
					}
				}
				table := make(map[string]any)
				parent[leaf] = append(entries, table)
				current = table
				inTable = true
				continue
			}
			if !strings.HasSuffix(line, "]") {
				return nil, atLine(lineNumber, "malformed table header")
			}
			name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
			segments, segmentsOK := splitKey(name)
			if !segmentsOK {
				return nil, atLine(lineNumber, "unsupported table name %q", name)
			}
			parent, err := descendTable(root, segments, true)
			if err != nil {
				return nil, atLine(lineNumber, "%v", err)
			}
			leaf := segments[len(segments)-1]
			if _, exists := parent[leaf]; exists {
				return nil, atLine(lineNumber, "table %q is declared more than once", name)
			}
			table := make(map[string]any)
			parent[leaf] = table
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
		segments, segmentsOK := splitKey(key)
		if !ok || !segmentsOK {
			if strings.ContainsAny(key, "\"'") {
				return nil, atLine(lineNumber, "unsupported quoted TOML key %q; use bare keys", key)
			}
			return nil, atLine(lineNumber, "expected key = value")
		}
		// Snowman's historic channels format treats enabled/channels declarations
		// following [[channels]] blocks as document-level settings. Preserve that
		// compatibility convention rather than attaching those keys to the last
		// channel table.
		if inTable && len(segments) == 1 && (segments[0] == "enabled" || segments[0] == "channels") {
			current = root
			inTable = false
		}
		parent, err := descendTable(current, segments, false)
		if err != nil {
			return nil, atLine(lineNumber, "%v", err)
		}
		leaf := segments[len(segments)-1]
		if _, exists := parent[leaf]; exists {
			return nil, atLine(lineNumber, "duplicate key %q", key)
		}
		value, err := parseValue(rawValue)
		if err != nil {
			return nil, atLine(lineNumber, "%v", err)
		}
		parent[leaf] = value
	}
	return root, nil
}

func atLine(line int, format string, args ...any) error {
	return fmt.Errorf("TOML line %d: %s", line, fmt.Sprintf(format, args...))
}

// splitKey splits a bare or dotted-bare key (a, a.b.c) into segments.
// Quoted segments are not supported (see package comment).
func splitKey(key string) ([]string, bool) {
	parts := strings.Split(key, ".")
	for i, part := range parts {
		parts[i] = strings.TrimSpace(part)
		if !validKey(parts[i]) {
			return nil, false
		}
	}
	return parts, true
}

// descendTable walks all but the last segment of segments from root,
// creating intermediate tables as needed, and returns the parent table
// for the leaf segment. When allowArrayOfTables is set (table headers),
// an intermediate array-of-tables descends into its last element, per
// TOML semantics for subtables of [[array]] elements; dotted assignments
// pass false so they cannot silently mutate an array value.
func descendTable(root map[string]any, segments []string, allowArrayOfTables bool) (map[string]any, error) {
	current := root
	for _, segment := range segments[:len(segments)-1] {
		existing, ok := current[segment]
		if !ok {
			table := make(map[string]any)
			current[segment] = table
			current = table
			continue
		}
		switch value := existing.(type) {
		case map[string]any:
			current = value
		case []any:
			if !allowArrayOfTables || len(value) == 0 {
				return nil, fmt.Errorf("key %q conflicts with an existing non-table value", segment)
			}
			last, ok := value[len(value)-1].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("key %q conflicts with an existing non-table value", segment)
			}
			current = last
		default:
			return nil, fmt.Errorf("key %q conflicts with an existing non-table value", segment)
		}
	}
	return current, nil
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
		segments, segmentsOK := splitKey(key)
		if !segmentsOK {
			return nil, fmt.Errorf("invalid TOML inline-table key %q", key)
		}
		p.pos++
		parent, err := descendTable(values, segments, false)
		if err != nil {
			return nil, err
		}
		leaf := segments[len(segments)-1]
		if _, exists := parent[leaf]; exists {
			return nil, fmt.Errorf("duplicate TOML inline-table key %q", key)
		}
		value, err := p.value(depth)
		if err != nil {
			return nil, err
		}
		parent[leaf] = value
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
	// Datetimes appear in hand-written/foreign files as metadata values
	// (e.g. a future `updated = ...` key). Parse them to time.Time so a
	// known string field still rejects them by type, while unknown keys
	// carrying them can be warned about and ignored by the caller.
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02",
		"15:04:05.999999999",
		"15:04:05",
	} {
		if when, err := time.Parse(layout, token); err == nil {
			return when, nil
		}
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
