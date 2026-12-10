package postgrest

import "strings"

func splitTopLevel(raw string, sep rune) []string {
	return splitTopLevelMode(raw, sep, false)
}

func splitTopLevelPreserveEmpty(raw string, sep rune) []string {
	return splitTopLevelMode(raw, sep, true)
}

func splitTopLevelMode(raw string, sep rune, preserveEmpty bool) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	var b strings.Builder
	depth := 0
	inQuote := false
	escape := false
	for _, r := range raw {
		switch {
		case escape:
			b.WriteRune(r)
			escape = false
		case r == '\\':
			b.WriteRune(r)
			escape = true
		case r == '"':
			b.WriteRune(r)
			inQuote = !inQuote
		case !inQuote && (r == '(' || r == '[' || r == '{'):
			depth++
			b.WriteRune(r)
		case !inQuote && (r == ')' || r == ']' || r == '}'):
			if depth > 0 {
				depth--
			}
			b.WriteRune(r)
		case !inQuote && depth == 0 && r == sep:
			part := strings.TrimSpace(b.String())
			if part != "" || preserveEmpty {
				out = append(out, part)
			}
			b.Reset()
		default:
			b.WriteRune(r)
		}
	}
	part := strings.TrimSpace(b.String())
	if part != "" || preserveEmpty {
		out = append(out, part)
	}
	return out
}

func indexUnquotedByte(raw string, target byte) int {
	inQuote := false
	for i := 0; i < len(raw); i++ {
		if raw[i] == '"' {
			if inQuote && i+1 < len(raw) && raw[i+1] == '"' {
				i++
				continue
			}
			inQuote = !inQuote
			continue
		}
		if !inQuote && raw[i] == target {
			return i
		}
	}
	return -1
}

func containsUnquotedByte(raw string, target byte) bool {
	return indexUnquotedByte(raw, target) >= 0
}

func trimParens(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "(") && strings.HasSuffix(raw, ")") {
		return strings.TrimSpace(raw[1 : len(raw)-1])
	}
	return raw
}
