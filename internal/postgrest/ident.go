package postgrest

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

func CheckIdent(kind, value string) error {
	if !validIdent(value) {
		return BadRequestf("bad %s %q", kind, value)
	}
	return nil
}

func CheckSimpleIdent(kind, value string) error {
	if !validSimpleIdent(value) {
		return BadRequestf("bad %s %q", kind, value)
	}
	return nil
}

func CheckSchemaIdent(kind, value string) error {
	value = strings.TrimSpace(value)
	if value == "" || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return BadRequestf("bad %s %q", kind, value)
	}
	return nil
}

func validIdent(value string) bool {
	value, ok := normalizeIdentToken(value)
	if !ok || value == "" || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsRune(value, 0) && !strings.ContainsRune(value, '/')
}

func validSimpleIdent(value string) bool {
	if value == "" || !utf8.ValidString(value) {
		return false
	}
	for i, r := range value {
		if r == '_' {
			continue
		}
		if unicode.IsLetter(r) {
			continue
		}
		if i > 0 && unicode.IsDigit(r) {
			continue
		}
		return false
	}
	return true
}

func Ident(value string) (string, error) {
	normalized, ok := normalizeIdentToken(value)
	if !ok {
		return "", BadRequestf("bad identifier %q", value)
	}
	value = normalized
	if err := CheckIdent("identifier", value); err != nil {
		return "", err
	}
	return pgx.Identifier{value}.Sanitize(), nil
}

func normalizeIdentToken(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", false
	}
	if strings.HasPrefix(trimmed, `"`) != strings.HasSuffix(trimmed, `"`) {
		return "", false
	}
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return value, !strings.Contains(trimmed, `"`)
	}
	var b strings.Builder
	for i := 1; i < len(trimmed)-1; i++ {
		if trimmed[i] == '"' {
			if i+1 < len(trimmed)-1 && trimmed[i+1] == '"' {
				b.WriteByte('"')
				i++
				continue
			}
			return "", false
		}
		b.WriteByte(trimmed[i])
	}
	return b.String(), true
}

func Qualified(schema, name string) (string, error) {
	if err := CheckSchemaIdent("schema", schema); err != nil {
		return "", err
	}
	if err := CheckIdent("identifier", name); err != nil {
		return "", err
	}
	return pgx.Identifier{schema, name}.Sanitize(), nil
}

func CatalogQualified(schema, name string) string {
	return pgx.Identifier{schema, name}.Sanitize()
}

func normalizeSchema(schema string, allowed []string) (string, error) {
	schema = strings.TrimSpace(schema)
	if schema == "" {
		if len(allowed) == 0 {
			return "", BadRequestf("no database schema configured")
		}
		return allowed[0], nil
	}
	for _, allowedSchema := range allowed {
		if schema == allowedSchema {
			return schema, nil
		}
	}
	return "", &Error{
		Status:  406,
		Code:    "PGRST106",
		Message: "Invalid schema: " + schema,
		Hint:    "Only the following schemas are exposed: " + strings.Join(allowed, ", "),
	}
}

// ColumnsParam parses the ?columns= query parameter the way PostgREST does: a comma-separated
// list of field names, each either a bare name or a double-quoted identifier (supabase-js sends
// `columns="title","priority"` for every array insert or upsert). Quoted names are returned
// without their quotes, with "" unescaped to ", so callers compare and quote plain names.
func ColumnsParam(raw string) ([]string, error) {
	parts := splitTopLevel(raw, ',')
	if len(parts) == 0 {
		return nil, BadRequestf("empty columns parameter")
	}
	cols := make([]string, 0, len(parts))
	for _, part := range parts {
		// CheckIdent validates the token as written (bare or quoted) and unquotes it itself.
		if err := CheckIdent("column", part); err != nil {
			return nil, err
		}
		name, _ := normalizeIdentToken(part)
		cols = append(cols, name)
	}
	return cols, nil
}
