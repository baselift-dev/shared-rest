package postgrest

import (
	"fmt"
	"strconv"
	"strings"
)

type FieldExpr struct {
	Name string
	Path []JSONPathOp
	Cast string
}

type JSONPathOp struct {
	Arrow string
	Value string
	Index bool
}

func ParseFieldExpr(raw string) (FieldExpr, error) {
	raw = strings.TrimSpace(raw)
	original := raw
	if raw == "" {
		return FieldExpr{}, BadRequestf("empty field expression")
	}
	cast := ""
	if expr, c, ok := splitCast(raw); ok {
		if err := CheckSimpleIdent("cast", c); err != nil {
			return FieldExpr{}, err
		}
		raw = expr
		cast = c
	}
	name, rest := cutJSONPath(raw)
	var ok bool
	name, ok = normalizeIdentToken(name)
	if !ok {
		return FieldExpr{}, BadRequestf("bad field %q", name)
	}
	if err := CheckIdent("field", name); err != nil {
		return FieldExpr{}, err
	}
	pathOffset := strings.Index(original, rest)
	if pathOffset < 0 {
		pathOffset = len(original) - len(rest)
	}
	path, err := parseJSONPath(rest, original, pathOffset)
	if err != nil {
		return FieldExpr{}, err
	}
	return FieldExpr{Name: name, Path: path, Cast: cast}, nil
}

func FieldSQL(raw string) (string, error) {
	expr, err := ParseFieldExpr(raw)
	if err != nil {
		return "", err
	}
	return expr.SQL(""), nil
}

func QualifiedFieldSQL(alias, raw string) (string, error) {
	expr, err := ParseFieldExpr(raw)
	if err != nil {
		return "", err
	}
	return expr.SQL(alias), nil
}

func (e FieldExpr) SQL(alias string) string {
	return e.SQLWithJSONAwareness(alias, false)
}

func (e FieldExpr) SQLWithJSONAwareness(alias string, baseIsJSON bool) string {
	base := mustIdent(e.Name)
	if alias != "" {
		base = alias + "." + base
	}
	return e.SQLFromBase(base, baseIsJSON)
}

func (e FieldExpr) SQLFromBase(base string, baseIsJSON bool) string {
	out := base
	if len(e.Path) > 0 {
		if !baseIsJSON {
			out = "to_jsonb(" + out + ")"
		}
		for _, op := range e.Path {
			out += op.Arrow
			if op.Index {
				out += pgLiteral(op.Value) + "::int"
			} else {
				out += pgLiteral(op.Value)
			}
		}
	}
	if e.Cast != "" {
		out = "(" + out + ")::" + e.Cast
	}
	return out
}

func (e FieldExpr) OutputName(alias string) string {
	if alias != "" {
		return alias
	}
	for i := len(e.Path) - 1; i >= 0; i-- {
		if !e.Path[i].Index && e.Path[i].Value != "" {
			return e.Path[i].Value
		}
	}
	return e.Name
}

func splitCast(raw string) (expr, cast string, ok bool) {
	inQuote := false
	escape := false
	for i := len(raw) - 1; i >= 1; i-- {
		c := raw[i]
		if escape {
			escape = false
			continue
		}
		if c == '\\' {
			escape = true
			continue
		}
		if c == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && raw[i-1:i+1] == "::" {
			expr = strings.TrimSpace(raw[:i-1])
			cast = strings.TrimSpace(raw[i+1:])
			return expr, cast, expr != "" && cast != ""
		}
	}
	return raw, "", false
}

func cutJSONPath(raw string) (name, rest string) {
	inQuote := false
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] == '"' {
			if inQuote && i+1 < len(raw) && raw[i+1] == '"' {
				i++
				continue
			}
			inQuote = !inQuote
			continue
		}
		if !inQuote && raw[i:i+2] == "->" {
			return strings.TrimSpace(raw[:i]), raw[i:]
		}
	}
	return strings.TrimSpace(raw), ""
}

func parseJSONPath(raw, original string, offset int) ([]JSONPathOp, error) {
	var out []JSONPathOp
	for raw != "" {
		arrow := ""
		switch {
		case strings.HasPrefix(raw, "->>"):
			arrow = "->>"
			raw = raw[3:]
			offset += 3
		case strings.HasPrefix(raw, "->"):
			arrow = "->"
			raw = raw[2:]
			offset += 2
		default:
			return nil, BadRequestf("bad json path %q", raw)
		}
		if raw == "" {
			return nil, BadRequestf("empty json path operand")
		}
		value, rest, err := readJSONOperand(raw, original, offset)
		if err != nil {
			return nil, err
		}
		out = append(out, JSONPathOp{Arrow: arrow, Value: value, Index: isJSONIndex(value)})
		offset += len(raw) - len(rest)
		raw = rest
	}
	return out, nil
}

func readJSONOperand(raw, original string, offset int) (value, rest string, err error) {
	if strings.HasPrefix(raw, `"`) {
		var b strings.Builder
		escape := false
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			switch {
			case escape:
				b.WriteByte(c)
				escape = false
			case c == '\\':
				escape = true
			case c == '"':
				return b.String(), raw[i+1:], nil
			default:
				b.WriteByte(c)
			}
		}
		return "", "", BadRequestf("unterminated quoted json path operand")
	}
	if strings.HasPrefix(raw, "-") && (len(raw) == 1 || raw[1] < '0' || raw[1] > '9') {
		unexpected := "-"
		column := offset + 1
		if len(raw) > 1 {
			column = offset + 2
		}
		return "", "", selectParseError(original, fmt.Sprintf("unexpected %q expecting digit", unexpected), column)
	}
	if strings.ContainsAny(raw[:1], ".,>()") {
		return "", "", selectParseError(original, fmt.Sprintf("unexpected %q expecting \"-\", digit or any non reserved character different from: .,>()", raw[:1]), offset+1)
	}
	end := len(raw)
	for _, marker := range []string{"->", "::", ".", ",", ")"} {
		if i := strings.Index(raw, marker); i >= 0 && i < end {
			end = i
		}
	}
	value = strings.TrimSpace(raw[:end])
	if value == "" {
		return "", "", BadRequestf("empty json path operand")
	}
	return value, raw[end:], nil
}

func selectParseError(raw, details string, column int) error {
	return ParseError(
		fmt.Sprintf("%q (line 1, column %d)", "failed to parse select parameter ("+raw+")", column),
		details,
	)
}

func isJSONIndex(value string) bool {
	if value == "" {
		return false
	}
	_, err := strconv.Atoi(value)
	return err == nil
}

func pgLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func splitAliasSmart(raw string) (alias, name string, ok bool) {
	raw = strings.TrimSpace(raw)
	inQuote := false
	escape := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case escape:
			escape = false
		case c == '\\':
			escape = true
		case c == '"':
			inQuote = !inQuote
		case !inQuote && c == ':':
			if i+1 < len(raw) && raw[i+1] == ':' {
				i++
				continue
			}
			return strings.TrimSpace(raw[:i]), strings.TrimSpace(raw[i+1:]), true
		}
	}
	return "", raw, false
}

func stripQuotedValue(value string) string {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return value
	}
	var b strings.Builder
	escape := false
	for i := 1; i < len(value)-1; i++ {
		c := value[i]
		if escape {
			b.WriteByte(c)
			escape = false
			continue
		}
		if c == '\\' {
			escape = true
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}
