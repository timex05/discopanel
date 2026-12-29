package adapter

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// tomlPatch holds ordered key/value updates grouped by dotted table path
// ("" represents root-level keys before any [table] header).
type tomlPatch struct {
	sectionOrder []string
	sections     map[string]*tomlSectionPatch
}

type tomlSectionPatch struct {
	keyOrder []string
	values   map[string]any
}

func newTOMLPatch() *tomlPatch {
	return &tomlPatch{
		sections: make(map[string]*tomlSectionPatch),
	}
}

// Set schedules key = value under table ("" for root). Later calls for the same
// table and key overwrite earlier values while preserving insertion order.
func (p *tomlPatch) Set(table, key string, value any) {
	sec, ok := p.sections[table]
	if !ok {
		sec = &tomlSectionPatch{values: make(map[string]any)}
		p.sections[table] = sec
		p.sectionOrder = append(p.sectionOrder, table)
	}
	if _, exists := sec.values[key]; !exists {
		sec.keyOrder = append(sec.keyOrder, key)
	}
	sec.values[key] = value
}

// Apply patches existing TOML bytes in place while preserving comments, blank lines,
// unknown tables, and untouched keys. Existing non-empty content must be valid TOML.
func (p *tomlPatch) Apply(existing []byte) ([]byte, error) {
	if len(strings.TrimSpace(string(existing))) > 0 {
		var check map[string]any
		if err := toml.Unmarshal(existing, &check); err != nil {
			return nil, fmt.Errorf("existing TOML is invalid: %w", err)
		}
	}

	// Normalize CRLF to LF for patching
	src := strings.ReplaceAll(string(existing), "\r\n", "\n")
	var lines []string
	if len(src) > 0 {
		lines = strings.Split(src, "\n")
		// Drop trailing empty sentinel produced by trailing newline
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
	}

	type sectionSpan struct {
		name  string
		start int // index of header line, or 0 for root
		end   int // exclusive line index
	}

	// Parse document into table spans (skipping array-of-tables [[...]] headers)
	spans := []sectionSpan{{name: "", start: 0, end: 0}}
	cur := 0
	for i := 0; i < len(lines); i++ {
		if tbl, ok := parseTOMLTableHeader(lines[i]); ok {
			spans[cur].end = i
			spans = append(spans, sectionSpan{name: tbl, start: i, end: len(lines)})
			cur = len(spans) - 1
		} else if isTOMLArrayTableHeader(lines[i]) {
			spans[cur].end = i
			spans = append(spans, sectionSpan{name: "\x00array", start: i, end: len(lines)})
			cur = len(spans) - 1
		}
	}
	spans[cur].end = len(lines)

	// Track which table/key entries have been applied to existing sections
	applied := make(map[string]map[string]bool, len(p.sections))
	for tbl := range p.sections {
		applied[tbl] = make(map[string]bool)
	}

	// Rebuild lines section by section
	var out []string
	// Track last occurrence index of each table name so new keys go in the last matching span
	lastSpanFor := make(map[string]int)
	for idx, sp := range spans {
		if sp.name != "\x00array" {
			lastSpanFor[sp.name] = idx
		}
	}

	for idx, sp := range spans {
		secLines := lines[sp.start:sp.end]
		secPatch, hasPatch := p.sections[sp.name]
		if !hasPatch || sp.name == "\x00array" {
			out = append(out, secLines...)
			continue
		}

		// Copy header line if this is a named section
		bodyStart := 0
		if sp.name != "" && len(secLines) > 0 {
			out = append(out, secLines[0])
			bodyStart = 1
		}

		body := make([]string, 0, len(secLines)-bodyStart+len(secPatch.keyOrder))
		for i := bodyStart; i < len(secLines); {
			line := secLines[i]
			indent, key, rest, ok := parseTOMLKeyLine(line)
			if !ok {
				body = append(body, line)
				i++
				continue
			}

			val, wantReplace := secPatch.values[key]
			// Advance past any multiline value belonging to this key
			endIdx := findTOMLValueEnd(secLines, i, rest)
			if !wantReplace {
				body = append(body, secLines[i:endIdx+1]...)
				i = endIdx + 1
				continue
			}

			formatted, err := formatTOMLValue(val)
			if err != nil {
				return nil, fmt.Errorf("failed to format TOML key %s.%s: %w", sp.name, key, err)
			}
			// Preserve inline trailing comment on single-line assignments
			comment := ""
			if endIdx == i {
				comment = extractTOMLInlineComment(rest)
			}
			if comment != "" {
				body = append(body, fmt.Sprintf("%s%s = %s %s", indent, formatTOMLKey(key), formatted, comment))
			} else {
				body = append(body, fmt.Sprintf("%s%s = %s", indent, formatTOMLKey(key), formatted))
			}
			applied[sp.name][key] = true
			i = endIdx + 1
		}

		// Insert any remaining keys for this table right before trailing blank lines
		if lastSpanFor[sp.name] == idx {
			var missing []string
			for _, k := range secPatch.keyOrder {
				if applied[sp.name][k] {
					continue
				}
				formatted, err := formatTOMLValue(secPatch.values[k])
				if err != nil {
					return nil, fmt.Errorf("failed to format TOML key %s.%s: %w", sp.name, k, err)
				}
				missing = append(missing, fmt.Sprintf("%s = %s", formatTOMLKey(k), formatted))
				applied[sp.name][k] = true
			}
			if len(missing) > 0 {
				// Keep trailing blank lines after the inserted keys
				insertAt := len(body)
				for insertAt > 0 && strings.TrimSpace(body[insertAt-1]) == "" {
					insertAt--
				}
				trailing := append([]string(nil), body[insertAt:]...)
				body = append(body[:insertAt], missing...)
				body = append(body, trailing...)
			}
		}

		out = append(out, body...)
	}

	// Append brand-new tables that did not exist in the original document
	for _, tbl := range p.sectionOrder {
		if tbl == "" {
			continue
		}
		if _, existed := lastSpanFor[tbl]; existed {
			continue
		}
		secPatch := p.sections[tbl]
		var block []string
		for _, k := range secPatch.keyOrder {
			if applied[tbl][k] {
				continue
			}
			formatted, err := formatTOMLValue(secPatch.values[k])
			if err != nil {
				return nil, fmt.Errorf("failed to format TOML key %s.%s: %w", tbl, k, err)
			}
			block = append(block, fmt.Sprintf("%s = %s", formatTOMLKey(k), formatted))
		}
		if len(block) == 0 {
			continue
		}
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
			out = append(out, "")
		}
		out = append(out, "["+tbl+"]")
		out = append(out, block...)
	}

	result := strings.Join(out, "\n")
	if len(out) > 0 {
		result += "\n"
	}

	// Invariant check: never write invalid TOML
	var verify map[string]any
	if err := toml.Unmarshal([]byte(result), &verify); err != nil {
		return nil, fmt.Errorf("patched TOML failed validation: %w", err)
	}
	return []byte(result), nil
}

func parseTOMLTableHeader(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "[[") {
		return "", false
	}
	// Strip comment outside quotes
	noComment := stripTOMLComment(trimmed)
	noComment = strings.TrimSpace(noComment)
	if !strings.HasPrefix(noComment, "[") || !strings.HasSuffix(noComment, "]") {
		return "", false
	}
	inner := strings.TrimSpace(noComment[1 : len(noComment)-1])
	if inner == "" {
		return "", false
	}
	// Normalize spaces around dots while keeping quoted segments intact
	parts := strings.Split(inner, ".")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, "."), true
}

func isTOMLArrayTableHeader(line string) bool {
	trimmed := strings.TrimSpace(stripTOMLComment(line))
	return strings.HasPrefix(trimmed, "[[") && strings.HasSuffix(trimmed, "]]")
}

func parseTOMLKeyLine(line string) (indent, key, rest string, ok bool) {
	trimmedLeft := strings.TrimLeft(line, " \t")
	if trimmedLeft == "" || strings.HasPrefix(trimmedLeft, "#") || strings.HasPrefix(trimmedLeft, "[") {
		return "", "", "", false
	}
	indent = line[:len(line)-len(trimmedLeft)]

	// Find '=' outside quotes
	eqIdx := -1
	inSingle, inDouble, escaped := false, false, false
	for i := 0; i < len(trimmedLeft); i++ {
		c := trimmedLeft[i]
		if escaped {
			escaped = false
			continue
		}
		switch {
		case inDouble:
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inDouble = false
			}
		case inSingle:
			if c == '\'' {
				inSingle = false
			}
		default:
			switch c {
			case '"':
				inDouble = true
			case '\'':
				inSingle = true
			case '#':
				return "", "", "", false
			case '=':
				eqIdx = i
			}
		}
		if eqIdx >= 0 {
			break
		}
	}
	if eqIdx <= 0 {
		return "", "", "", false
	}

	rawKey := strings.TrimSpace(trimmedLeft[:eqIdx])
	if rawKey == "" {
		return "", "", "", false
	}
	// Unquote simple quoted keys if needed
	if len(rawKey) >= 2 && ((rawKey[0] == '"' && rawKey[len(rawKey)-1] == '"') || (rawKey[0] == '\'' && rawKey[len(rawKey)-1] == '\'')) {
		if unq, err := strconv.Unquote(rawKey); err == nil {
			rawKey = unq
		}
	}
	return indent, rawKey, trimmedLeft[eqIdx+1:], true
}

func findTOMLValueEnd(lines []string, startIdx int, firstRest string) int {
	bracketDepth := 0
	braceDepth := 0
	inTripleDouble := false
	inTripleSingle := false

	scan := func(s string) {
		inDouble := false
		inSingle := false
		escaped := false
		for i := 0; i < len(s); i++ {
			c := s[i]
			if inTripleDouble {
				if c == '\\' && !escaped {
					escaped = true
					continue
				}
				if !escaped && strings.HasPrefix(s[i:], `"""`) {
					inTripleDouble = false
					i += 2
				}
				escaped = false
				continue
			}
			if inTripleSingle {
				if strings.HasPrefix(s[i:], `'''`) {
					inTripleSingle = false
					i += 2
				}
				continue
			}
			if escaped {
				escaped = false
				continue
			}
			if inDouble {
				if c == '\\' {
					escaped = true
				} else if c == '"' {
					inDouble = false
				}
				continue
			}
			if inSingle {
				if c == '\'' {
					inSingle = false
				}
				continue
			}
			if strings.HasPrefix(s[i:], `"""`) {
				inTripleDouble = true
				i += 2
				continue
			}
			if strings.HasPrefix(s[i:], `'''`) {
				inTripleSingle = true
				i += 2
				continue
			}
			switch c {
			case '#':
				return
			case '"':
				inDouble = true
			case '\'':
				inSingle = true
			case '[':
				bracketDepth++
			case ']':
				if bracketDepth > 0 {
					bracketDepth--
				}
			case '{':
				braceDepth++
			case '}':
				if braceDepth > 0 {
					braceDepth--
				}
			}
		}
	}

	scan(firstRest)
	idx := startIdx
	for (bracketDepth > 0 || braceDepth > 0 || inTripleDouble || inTripleSingle) && idx+1 < len(lines) {
		idx++
		scan(lines[idx])
	}
	return idx
}

func stripTOMLComment(s string) string {
	inSingle, inDouble, escaped := false, false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			return s[:i]
		}
	}
	return s
}

func extractTOMLInlineComment(s string) string {
	stripped := stripTOMLComment(s)
	if len(stripped) == len(s) {
		return ""
	}
	return strings.TrimSpace(s[len(stripped):])
}

func formatTOMLKey(key string) string {
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return strconv.Quote(key)
		}
	}
	return key
}

func formatTOMLValue(v any) (string, error) {
	switch x := v.(type) {
	case bool:
		return strconv.FormatBool(x), nil
	case int:
		return strconv.Itoa(x), nil
	case int32:
		return strconv.FormatInt(int64(x), 10), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case string:
		return formatTOMLString(x), nil
	case []string:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = formatTOMLString(item)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	default:
		// Fallback via go-toml for any structured value
		b, err := toml.Marshal(map[string]any{"k": v})
		if err != nil {
			return "", err
		}
		line := strings.TrimSpace(string(b))
		if _, rhs, ok := strings.Cut(line, "="); ok {
			return strings.TrimSpace(rhs), nil
		}
		return "", fmt.Errorf("unsupported TOML value type %T", v)
	}
}

func formatTOMLString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// sortedKeys returns map keys in deterministic order (used by tests/helpers).
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
