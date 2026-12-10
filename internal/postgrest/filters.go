package postgrest

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/verdent/shared-rest/internal/compat"
)

type Args struct {
	Values []any
}

type filterFieldInfo struct {
	CompatProfile  compat.Profile
	IsTSVector     bool
	IsJSON         bool
	HasColumn      bool
	SQLOverride    string
	ExistsSQL      string
	OutputFunction string
	TextFunction   string
	JSONFunction   string
	StarColumns    []Column
}

type filterFieldResolver func(field string) filterFieldInfo

func (a *Args) Add(v any) string {
	a.Values = append(a.Values, v)
	return fmt.Sprintf("$%d", len(a.Values))
}

func (a *Args) AddAll(values []any) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = a.Add(value)
	}
	return out
}

func WhereClause(q url.Values, args *Args, rpcParamKeys map[string]bool) (string, error) {
	return WhereClauseWithResolver(q, args, rpcParamKeys, nil)
}

func ValidateRPCPostQueryFilters(q url.Values) error {
	args := &Args{}
	for key, values := range q {
		if isReserved(key) {
			continue
		}
		if isLogicKey(key) {
			for _, value := range values {
				if _, err := logicClauseWithResolver(key, value, args, nil); err != nil {
					return err
				}
			}
			continue
		}
		if isEmbeddedLogicKey(key) || strings.Contains(key, ".") {
			continue
		}
		if _, err := FieldSQL(key); err != nil {
			return err
		}
		for _, value := range values {
			if _, err := filterClauseWithInfo(`"__pgrst_rpc_filter_check"`, value, args, filterFieldInfo{}); err != nil {
				return err
			}
		}
	}
	return nil
}

func WhereClauseWithResolver(q url.Values, args *Args, rpcParamKeys map[string]bool, resolver filterFieldResolver) (string, error) {
	var clauses []string
	for key, values := range q {
		if isReserved(key) {
			continue
		}
		if isLogicKey(key) {
			for _, value := range values {
				clause, err := logicClauseWithResolver(key, value, args, resolver)
				if err != nil {
					return "", err
				}
				clauses = append(clauses, clause)
			}
			continue
		}
		if strings.Contains(key, ".") {
			return "", NotEmbedded(strings.Split(key, ".")[0])
		}
		if rpcParamKeys[key] {
			continue
		}
		col, info, err := fieldSQLInfoWithResolver("", key, resolver)
		if err != nil {
			return "", err
		}
		for _, value := range values {
			clause, err := filterClauseWithInfo(col, value, args, info)
			if err != nil {
				return "", err
			}
			clauses = append(clauses, clause)
		}
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return " where " + strings.Join(clauses, " and "), nil
}

func HasRootFilter(q url.Values) bool {
	for key, values := range q {
		if len(values) == 0 {
			continue
		}
		if isReserved(key) {
			continue
		}
		if isLogicKey(key) {
			return true
		}
		if isEmbeddedLogicKey(key) || strings.Contains(key, ".") {
			continue
		}
		return true
	}
	return false
}

func WhereClauseForAliasSkipping(q url.Values, args *Args, alias, prefix string, rpcParamKeys map[string]bool, skipKeys map[string]bool) (string, error) {
	return WhereClauseForAliasSkippingWithResolver(q, args, alias, prefix, rpcParamKeys, skipKeys, nil)
}

func WhereClauseForAliasSkippingWithResolver(q url.Values, args *Args, alias, prefix string, rpcParamKeys map[string]bool, skipKeys map[string]bool, resolver filterFieldResolver) (string, error) {
	if len(skipKeys) == 0 {
		return WhereClauseForAliasWithResolver(q, args, alias, prefix, rpcParamKeys, resolver)
	}
	filtered := make(url.Values, len(q))
	for key, values := range q {
		if skipKeys[key] {
			continue
		}
		filtered[key] = values
	}
	return WhereClauseForAliasWithResolver(filtered, args, alias, prefix, rpcParamKeys, resolver)
}

func logicClause(kind, raw string, args *Args) (string, error) {
	return logicClauseWithResolver(kind, raw, args, nil)
}

func logicClauseWithResolver(kind, raw string, args *Args, resolver filterFieldResolver) (string, error) {
	return parseLogicExpressionWithResolver(kind+strings.TrimSpace(raw), "", args, resolver)
}

func filterClause(col, raw string, args *Args) (string, error) {
	return filterClauseWithInfo(col, raw, args, filterFieldInfo{})
}

func filterClauseWithInfo(col, raw string, args *Args, info filterFieldInfo) (string, error) {
	originalRaw := raw
	negated := false
	if strings.HasPrefix(raw, "not.") {
		negated = true
		raw = strings.TrimPrefix(raw, "not.")
	}
	op, value, ok := strings.Cut(raw, ".")
	if !ok {
		return "", badFilterExpression(originalRaw)
	}
	op, quant, err := splitQuantifier(op)
	if err != nil {
		return "", err
	}
	clause, err := positiveFilterClauseWithInfo(col, op, quant, stripQuotedValue(value), args, info, originalRaw)
	if err != nil {
		return "", err
	}
	if negated {
		return "not (" + clause + ")", nil
	}
	return clause, nil
}

func positiveFilterClause(col, op, quant, value string, args *Args) (string, error) {
	return positiveFilterClauseWithInfo(col, op, quant, value, args, filterFieldInfo{}, op+"."+value)
}

func positiveFilterClauseWithInfo(col, op, quant, value string, args *Args, info filterFieldInfo, originalRaw string) (string, error) {
	if strings.HasPrefix(op, "fts") || strings.HasPrefix(op, "plfts") || strings.HasPrefix(op, "phfts") || strings.HasPrefix(op, "wfts") {
		return ftsClause(col, op, value, args, info)
	}
	switch op {
	case "eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch":
		sqlop := map[string]string{
			"eq": "=", "neq": "<>", "gt": ">", "gte": ">=", "lt": "<", "lte": "<=",
			"like": "like", "ilike": "ilike", "match": "~", "imatch": "~*",
		}[op]
		allowTextRepresentation := op == "eq" || op == "neq" || op == "gt" || op == "gte" || op == "lt" || op == "lte"
		if op == "like" || op == "ilike" {
			value = strings.ReplaceAll(value, "*", "%")
		}
		if quant != "" {
			values := parseBraceList(value)
			if len(values) == 0 {
				return "", BadRequestf("empty %s filter", quant)
			}
			if op == "like" || op == "ilike" {
				for i := range values {
					values[i] = strings.ReplaceAll(values[i], "*", "%")
				}
			}
			parts := make([]string, len(values))
			for i, candidate := range values {
				parts[i] = fmt.Sprintf("%s %s %s", col, sqlop, filterValueSQL(args, candidate, info, allowTextRepresentation))
			}
			joiner := " or "
			if quant == "all" {
				joiner = " and "
			}
			return "(" + strings.Join(parts, joiner) + ")", nil
		}
		return fmt.Sprintf("%s %s %s", col, sqlop, filterValueSQL(args, value, info, allowTextRepresentation)), nil
	case "cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj":
		sqlop := map[string]string{
			"cs": "@>", "cd": "<@", "ov": "&&", "sl": "<<", "sr": ">>", "nxr": "&<", "nxl": "&>", "adj": "-|-",
		}[op]
		return fmt.Sprintf("%s %s %s", col, sqlop, args.Add(value)), nil
	case "is":
		normalized := strings.ToLower(value)
		switch normalized {
		case "null":
			return col + " is null", nil
		case "not_null":
			if info.CompatProfile.IsV12() {
				return "", badIsFilter(originalRaw, value)
			}
			return col + " is not null", nil
		case "true", "false", "unknown":
			return col + " is " + normalized, nil
		default:
			return "", badIsFilter(originalRaw, value)
		}
	case "isdistinct":
		return fmt.Sprintf("%s is distinct from %s", col, filterValueSQL(args, value, info, true)), nil
	case "in":
		list, ok := parenthesizedFilterList(value)
		if !ok {
			return "", badInFilter(originalRaw)
		}
		parts := splitTopLevelPreserveEmpty(list, ',')
		if len(parts) == 0 {
			return "false", nil
		}
		values := make([]string, len(parts))
		for i, part := range parts {
			values[i] = stripQuotedValue(part)
		}
		placeholders := make([]string, len(values))
		for i, value := range values {
			placeholders[i] = filterValueSQL(args, value, info, true)
		}
		return fmt.Sprintf("%s in (%s)", col, strings.Join(placeholders, ",")), nil
	default:
		return "", BadRequestf("unknown filter operator %q", op)
	}
}

func filterValueSQL(args *Args, value string, info filterFieldInfo, allowTextRepresentation bool) string {
	sql := args.Add(value)
	if allowTextRepresentation && info.TextFunction != "" {
		return info.TextFunction + "(" + sql + ")"
	}
	return sql
}

func badFilterExpression(raw string) error {
	unexpected := "end of input"
	if raw != "" {
		unexpected = fmt.Sprintf("%q", raw[:1])
	}
	return ParseError(
		fmt.Sprintf("%q (line 1, column 1)", "failed to parse filter ("+raw+")"),
		"unexpected "+unexpected+` expecting "not" or operator (eq, gt, ...)`,
	)
}

func emptyLogicExpression() error {
	return ParseError(
		`"failed to parse logic tree (())" (line 1, column 4)`,
		`unexpected ")" expecting field name (* or [a..z0..9_$]), negation operator (not) or logic operator (and, or)`,
	)
}

func badInFilter(raw string) error {
	return ParseError(
		fmt.Sprintf("%s (line 1, column %d)", quoteParseFilterMessage(raw), len(raw)+1),
		`unexpected end of input expecting "," or ")"`,
	)
}

func quoteParseFilterMessage(raw string) string {
	msg := strings.ReplaceAll("failed to parse filter ("+raw+")", `"`, `\"`)
	return `"` + msg + `"`
}

func badIsFilter(raw, value string) error {
	valueStart := strings.LastIndex(raw, ".") + 1
	if valueStart <= 0 {
		valueStart = len(raw)
	}
	lowerValue := strings.ToLower(value)
	offset := 0
	if strings.HasPrefix(lowerValue, "n") && lowerValue != "null" && len(lowerValue) > 1 {
		offset = 1
	}
	column := valueStart + offset + 1
	unexpected := ""
	if idx := valueStart + offset; idx >= 0 && idx < len(raw) {
		unexpected = strings.ToLower(raw[idx : idx+1])
	}
	if unexpected == "" {
		unexpected = "end of input"
	} else {
		unexpected = fmt.Sprintf("%q", unexpected)
	}
	return ParseError(
		fmt.Sprintf("%q (line 1, column %d)", "failed to parse filter ("+raw+")", column),
		"unexpected "+unexpected+" expecting null or trilean value (unknown, true, false)",
	)
}

func parenthesizedFilterList(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "(") || !strings.HasSuffix(value, ")") {
		return "", false
	}
	return strings.TrimSpace(value[1 : len(value)-1]), true
}

func splitQuantifier(op string) (base, quant string, err error) {
	start := strings.Index(op, "(")
	if start < 0 {
		return op, "", nil
	}
	if !strings.HasSuffix(op, ")") {
		return "", "", BadRequestf("bad filter operator %q", op)
	}
	base = op[:start]
	if isFTSOperator(base) {
		return op, "", nil
	}
	switch strings.ToLower(op[start+1 : len(op)-1]) {
	case "any":
		return base, "any", nil
	case "all":
		return base, "all", nil
	default:
		return "", "", BadRequestf("bad filter quantifier %q", op)
	}
}

func isFTSOperator(op string) bool {
	switch op {
	case "fts", "plfts", "phfts", "wfts":
		return true
	default:
		return false
	}
}

func parseBraceList(value string) []string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
		value = value[1 : len(value)-1]
	}
	parts := splitTopLevel(value, ',')
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = stripQuotedValue(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func isLogicKey(key string) bool {
	return key == "or" || key == "and" || key == "not.or" || key == "not.and"
}

func parseLogicExpression(raw, alias string, args *Args) (string, error) {
	return parseLogicExpressionWithResolver(raw, alias, args, nil)
}

func parseLogicExpressionWithResolver(raw, alias string, args *Args, resolver filterFieldResolver) (string, error) {
	raw = strings.TrimSpace(raw)
	negated := false
	if strings.HasPrefix(raw, "not.") {
		negated = true
		raw = strings.TrimSpace(strings.TrimPrefix(raw, "not."))
	}
	for _, op := range []string{"and", "or"} {
		if rest, ok := logicCallRest(raw, op); ok {
			parts := splitTopLevelPreserveEmpty(trimParens(rest), ',')
			if len(parts) == 0 {
				return "", emptyLogicExpression()
			}
			clauses := make([]string, 0, len(parts))
			for _, part := range parts {
				if strings.TrimSpace(part) == "" {
					return "", emptyLogicExpression()
				}
				clause, err := parseLogicExpressionWithResolver(part, alias, args, resolver)
				if err != nil {
					return "", err
				}
				clauses = append(clauses, clause)
			}
			joiner := " " + op + " "
			out := "(" + strings.Join(clauses, joiner) + ")"
			if negated {
				out = "not " + out
			}
			return out, nil
		}
	}
	field, expr, ok := splitLogicFilter(raw)
	if !ok {
		return "", BadRequestf("bad logic term %q", raw)
	}
	info := resolveFilterField(resolver, field)
	if info.ExistsSQL != "" {
		if clause, ok := embedNullLogicClause(info.ExistsSQL, expr); ok {
			if negated {
				return "not (" + clause + ")", nil
			}
			return clause, nil
		}
	}
	col, info, err := fieldSQLInfoWithResolver(alias, field, resolver)
	if err != nil {
		return "", err
	}
	clause, err := filterClauseWithInfo(col, expr, args, info)
	if err != nil {
		return "", err
	}
	if negated {
		return "not (" + clause + ")", nil
	}
	return clause, nil
}

func logicCallRest(raw, op string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, op) {
		return "", false
	}
	rest := strings.TrimSpace(raw[len(op):])
	if !strings.HasPrefix(rest, "(") {
		return "", false
	}
	end := matchingLogicCallEnd(rest)
	if end < 0 {
		return "", false
	}
	trailing := strings.TrimSpace(rest[end+1:])
	if strings.Trim(trailing, ")") != "" {
		return "", false
	}
	return rest[:end+1], true
}

func matchingLogicCallEnd(raw string) int {
	depth := 0
	inQuote := false
	escape := false
	for i, r := range raw {
		switch {
		case escape:
			escape = false
		case r == '\\':
			escape = true
		case r == '"':
			inQuote = !inQuote
		case !inQuote && (r == '(' || r == '[' || r == '{'):
			depth++
		case !inQuote && (r == ')' || r == ']' || r == '}'):
			if depth > 0 {
				depth--
			}
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func splitLogicFilter(raw string) (field, expr string, ok bool) {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '.' {
			continue
		}
		field = strings.TrimSpace(raw[:i])
		expr = strings.TrimSpace(raw[i+1:])
		if field != "" && expr != "" {
			return field, expr, true
		}
	}
	return "", "", false
}

func qualifiedOrPlainFieldSQL(alias, field string) (string, error) {
	if alias == "" {
		return FieldSQL(field)
	}
	return QualifiedFieldSQL(alias, field)
}

func fieldSQLInfoWithResolver(alias, raw string, resolver filterFieldResolver) (string, filterFieldInfo, error) {
	expr, err := ParseFieldExpr(raw)
	if err != nil {
		return "", filterFieldInfo{}, err
	}
	info := resolveFilterField(resolver, raw)
	if info.SQLOverride != "" {
		return expr.SQLFromBase(info.SQLOverride, info.IsJSON), info, nil
	}
	if len(expr.Path) > 0 || expr.Cast != "" || !info.HasColumn {
		if baseInfo := resolveFilterField(resolver, expr.Name); baseInfo.HasColumn || baseInfo.SQLOverride != "" {
			info = baseInfo
		}
	}
	if info.SQLOverride != "" {
		return expr.SQLFromBase(info.SQLOverride, info.IsJSON), info, nil
	}
	return expr.SQLWithJSONAwareness(alias, info.IsJSON), info, nil
}

func embedNullLogicClause(existsSQL, expr string) (string, bool) {
	notNull, ok := parseEmbedNullFilter(expr)
	if !ok {
		return "", false
	}
	if notNull {
		return existsSQL, true
	}
	return "not (" + existsSQL + ")", true
}

func ftsClause(col, op, value string, args *Args, info filterFieldInfo) (string, error) {
	lang := "english"
	if start := strings.Index(op, "("); start >= 0 && strings.HasSuffix(op, ")") {
		lang = strings.TrimSpace(op[start+1 : len(op)-1])
		op = op[:start]
		if err := CheckIdent("text search config", lang); err != nil {
			return "", err
		}
	}
	fn := map[string]string{
		"fts": "to_tsquery", "plfts": "plainto_tsquery", "phfts": "phraseto_tsquery", "wfts": "websearch_to_tsquery",
	}[op]
	if fn == "" {
		return "", BadRequestf("unknown filter operator %q", op)
	}
	langArg := args.Add(lang) + "::regconfig"
	left := fmt.Sprintf("to_tsvector(%s, %s)", langArg, col)
	if info.IsTSVector || info.CompatProfile.IsV12() {
		left = col
	}
	return fmt.Sprintf("%s @@ %s(%s, %s)", left, fn, langArg, args.Add(value)), nil
}

func isReserved(key string) bool {
	switch key {
	case "select", "columns", "on_conflict", "order", "limit", "offset":
		return true
	default:
		return strings.HasSuffix(key, ".order") ||
			strings.HasSuffix(key, ".limit") ||
			strings.HasSuffix(key, ".offset")
	}
}

func resolveFilterField(resolver filterFieldResolver, field string) filterFieldInfo {
	if resolver == nil {
		return filterFieldInfo{}
	}
	return resolver(field)
}

func tableFilterResolver(cache *SchemaCache, schema, table string) filterFieldResolver {
	return tableFilterResolverForAlias(cache, schema, table, "")
}

func tableFilterResolverForAlias(cache *SchemaCache, schema, table, alias string) filterFieldResolver {
	tableMeta, ok := cache.Table(schema, table)
	if !ok {
		return nil
	}
	columns := make(map[string]Column, len(tableMeta.Columns))
	for _, column := range tableMeta.Columns {
		columns[column.Name] = column
	}
	return func(field string) filterFieldInfo {
		if field == "*" {
			return filterFieldInfo{CompatProfile: cache.CompatProfile, StarColumns: tableMeta.Columns, HasColumn: true}
		}
		if column, ok := columns[field]; ok {
			return tableColumnFilterInfo(cache, column)
		}
		expr, err := ParseFieldExpr(field)
		if err != nil || len(expr.Path) > 0 || expr.Cast != "" {
			return filterFieldInfo{}
		}
		column, ok := columns[expr.Name]
		if !ok {
			if alias != "" {
				if routine, ok := cache.FindComputedField(schema, table, expr.Name); ok {
					return filterFieldInfo{
						CompatProfile:  cache.CompatProfile,
						IsTSVector:     isTSVectorType(routine.ReturnType, routine.ReturnBaseType),
						IsJSON:         isJSONType(routine.ReturnType, routine.ReturnBaseType),
						SQLOverride:    computedFieldCallSQL(routine, schema, table, alias),
						HasColumn:      true,
						OutputFunction: routineRepresentationFunction(cache, routine, "json"),
						TextFunction:   routineInputRepresentationFunction(cache, routine, "text"),
						JSONFunction:   routineInputRepresentationFunction(cache, routine, "json"),
					}
				}
			}
			return filterFieldInfo{CompatProfile: cache.CompatProfile}
		}
		return tableColumnFilterInfo(cache, column)
	}
}

func tableColumnFilterInfo(cache *SchemaCache, column Column) filterFieldInfo {
	return filterFieldInfo{
		CompatProfile:  cache.CompatProfile,
		IsTSVector:     isTSVectorColumn(column),
		IsJSON:         isJSONColumn(column),
		HasColumn:      true,
		OutputFunction: columnRepresentationFunction(cache, column, "json"),
		TextFunction:   columnInputRepresentationFunction(cache, column, "text"),
		JSONFunction:   columnInputRepresentationFunction(cache, column, "json"),
	}
}

func columnRepresentationFunction(cache *SchemaCache, column Column, targetType string) string {
	return dataRepresentationFunction(cache, columnRepresentationTypeCandidates(column), []string{targetType})
}

func columnInputRepresentationFunction(cache *SchemaCache, column Column, sourceType string) string {
	return dataRepresentationFunction(cache, []string{sourceType}, columnRepresentationTypeCandidates(column))
}

func routineRepresentationFunction(cache *SchemaCache, routine Routine, targetType string) string {
	return dataRepresentationFunction(cache, routineRepresentationTypeCandidates(routine), []string{targetType})
}

func routineInputRepresentationFunction(cache *SchemaCache, routine Routine, sourceType string) string {
	return dataRepresentationFunction(cache, []string{sourceType}, routineRepresentationTypeCandidates(routine))
}

func dataRepresentationFunction(cache *SchemaCache, sources, targets []string) string {
	if cache == nil {
		return ""
	}
	for _, source := range normalizedRepresentationTypeCandidates(sources...) {
		for _, target := range normalizedRepresentationTypeCandidates(targets...) {
			if rep, ok := cache.Representation(source, target); ok {
				return rep.Function
			}
		}
	}
	return ""
}

func columnRepresentationTypeCandidates(column Column) []string {
	return normalizedRepresentationTypeCandidates(
		column.NominalType,
		column.UDTName,
		qualifiedTypeCandidate(column.UDTSchema, column.UDTName),
		column.Type,
	)
}

func routineRepresentationTypeCandidates(routine Routine) []string {
	return normalizedRepresentationTypeCandidates(
		routine.ReturnType,
		qualifiedTypeCandidate(routine.ReturnTypeSchema, routine.ReturnType),
		routine.ReturnBaseType,
		qualifiedTypeCandidate(routine.ReturnBaseSchema, routine.ReturnBaseType),
	)
}

func qualifiedTypeCandidate(schema, name string) string {
	schema = strings.TrimSpace(schema)
	name = strings.TrimSpace(name)
	if schema == "" || name == "" || schema == "pg_catalog" {
		return name
	}
	return schema + "." + name
}

func normalizedRepresentationTypeCandidates(values ...string) []string {
	out := make([]string, 0, len(values)*2)
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
		if before, after, ok := strings.Cut(value, "."); ok && before != "" && after != "" && !seen[after] {
			seen[after] = true
			out = append(out, after)
		}
	}
	return out
}

func isTSVectorColumn(column Column) bool {
	return isTSVectorType(column.Type, column.UDTName, column.BaseType)
}

func isJSONColumn(column Column) bool {
	return isJSONType(column.Type, column.UDTName, column.BaseType)
}

func isTSVectorType(values ...string) bool {
	for _, value := range values {
		normalized := strings.ToLower(strings.TrimSpace(value))
		if normalized == "tsvector" || strings.Contains(normalized, "tsvector") {
			return true
		}
	}
	return false
}

func isJSONType(values ...string) bool {
	for _, value := range values {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "json", "jsonb":
			return true
		}
	}
	return false
}

func computedFieldCallSQL(routine Routine, schema, table, alias string) string {
	arg := alias
	if alias != "" {
		arg = "(" + alias + ".*)::" + CatalogQualified(schema, table)
	}
	return CatalogQualified(routine.Schema, routine.Name) + "(" + arg + ")"
}
