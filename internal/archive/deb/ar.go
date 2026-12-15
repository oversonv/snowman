package deb

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

type ArMember struct {
	Name string
	Data []byte
}

// ReadDebAr parses an ar archive from raw .deb bytes.
func ReadDebAr(raw []byte) ([]ArMember, error) {
	if len(raw) < 8 || string(raw[:8]) != "!<arch>\n" {
		return nil, fmt.Errorf("invalid Debian ar archive signature")
	}
	members := []ArMember{}
	var stringTable []byte
	for offset := 8; offset < len(raw); {
		if len(members) >= 4096 {
			return nil, fmt.Errorf("ar archive contains too many members")
		}
		if len(raw)-offset < 60 {
			return nil, fmt.Errorf("truncated ar member header")
		}
		header := raw[offset : offset+60]
		if string(header[58:60]) != "`\n" {
			return nil, fmt.Errorf("invalid ar member trailer")
		}
		nameField := strings.TrimSpace(string(header[:16]))
		if nameField == "" {
			return nil, fmt.Errorf("ar member has an empty name")
		}
		for _, field := range []struct {
			name string
			text string
			base int
		}{{"mtime", string(header[16:28]), 10}, {"uid", string(header[28:34]), 10}, {"gid", string(header[34:40]), 10}, {"mode", string(header[40:48]), 8}} {
			value := strings.TrimSpace(field.text)
			if value == "" {
				continue
			}
			if _, parseErr := strconv.ParseUint(value, field.base, 64); parseErr != nil {
				return nil, fmt.Errorf("invalid ar member %s field %q", field.name, value)
			}
		}
		sizeText := strings.TrimSpace(string(header[48:58]))
		size, err := strconv.ParseInt(sizeText, 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid ar member size %q", sizeText)
		}
		start := offset + 60
		end := int64(start) + size
		if end < int64(start) || end > int64(len(raw)) {
			return nil, fmt.Errorf("ar member exceeds archive bounds")
		}
		content := raw[start:int(end)]
		switch {
		case nameField == "//":
			stringTable = append([]byte(nil), content...)
		case nameField == "/" || nameField == "__.SYMDEF" || nameField == "__.SYMDEF SORTED":
			// Symbol tables are not package payload.
		case strings.HasPrefix(nameField, "#1/"):
			nameLength, e := strconv.Atoi(strings.TrimPrefix(nameField, "#1/"))
			if e != nil || nameLength < 0 || nameLength > len(content) {
				return nil, fmt.Errorf("invalid BSD ar extended filename")
			}
			members = append(members, ArMember{Name: string(content[:nameLength]), Data: content[nameLength:]})
		case strings.HasPrefix(nameField, "/") && len(nameField) > 1:
			offsetValue, e := strconv.Atoi(strings.TrimPrefix(nameField, "/"))
			if e != nil || offsetValue < 0 || offsetValue >= len(stringTable) {
				return nil, fmt.Errorf("invalid GNU ar filename reference")
			}
			endName := bytes.IndexByte(stringTable[offsetValue:], '\n')
			if endName < 0 {
				return nil, fmt.Errorf("unterminated GNU ar filename")
			}
			name := strings.TrimSuffix(strings.TrimSuffix(string(stringTable[offsetValue:offsetValue+endName]), "/"), "\r")
			members = append(members, ArMember{Name: name, Data: content})
		default:
			name := strings.TrimSuffix(nameField, "/")
			members = append(members, ArMember{Name: name, Data: content})
		}
		offset = int(end)
		if offset%2 != 0 {
			if offset >= len(raw) || raw[offset] != '\n' {
				return nil, fmt.Errorf("missing or invalid ar member alignment padding")
			}
			offset++
		}
	}
	return members, nil
}
