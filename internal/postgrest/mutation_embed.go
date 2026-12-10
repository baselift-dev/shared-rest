package postgrest

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func BuildInsertWithCache(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences, cache *SchemaCache) (MutationQuery, error) {
	return BuildInsertWithCacheMaxRows(schema, relation, rows, q, prefs, cache, 0)
}

func BuildInsertWithCacheMaxRows(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, maxRows int64) (MutationQuery, error) {
	return BuildInsertWithCacheMaxRowsShape(schema, relation, rows, q, prefs, cache, maxRows, false)
}

func BuildInsertWithCacheMaxRowsShape(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, maxRows int64, jsonBodyIsObject bool) (MutationQuery, error) {
	args := &Args{}
	q, prefs, err := withDefaultUpsertConflict(schema, relation, q, prefs, cache)
	if err != nil {
		return MutationQuery{}, err
	}
	cte, err := insertCTEWithCache(schema, relation, rows, q, prefs, cache, jsonBodyIsObject, nil, args)
	if err != nil {
		return MutationQuery{}, err
	}
	planSource, planArgs, err := insertPlanSourceWithCache(schema, relation, rows, q, prefs, cache, maxRows, jsonBodyIsObject, prefs.ReturnRepresentation, nil)
	if err != nil {
		return MutationQuery{}, err
	}
	query, err := buildMutationRepresentation(schema, relation, cte, mutationSelectQuery(q, prefs), cache, args, maxRows, prefs.ReturnRepresentation, prefs.Resolution != "", planSource, planArgs)
	if err != nil {
		return MutationQuery{}, err
	}
	query.TracksInserted = prefs.Resolution == "merge-duplicates"
	query.AppliedPreferences = &prefs
	return query, nil
}

func BuildUpdateWithCache(schema, relation string, patch map[string]any, q url.Values, prefs Preferences, cache *SchemaCache) (MutationQuery, error) {
	return BuildUpdateWithCacheMaxRows(schema, relation, patch, q, prefs, cache, 0)
}

func BuildUpdateWithCacheMaxRows(schema, relation string, patch map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, maxRows int64) (MutationQuery, error) {
	args := &Args{}
	cte, err := updateCTEWithCache(schema, relation, patch, q, prefs, cache, args)
	if err != nil {
		return MutationQuery{}, err
	}
	planSource, planArgs, err := updatePlanSourceWithCache(schema, relation, patch, q, prefs, cache, prefs.ReturnRepresentation)
	if err != nil {
		return MutationQuery{}, err
	}
	return buildMutationRepresentation(schema, relation, cte, mutationSelectQuery(q, prefs), cache, args, maxRows, prefs.ReturnRepresentation, false, planSource, planArgs)
}

func BuildDeleteWithCache(schema, relation string, q url.Values, prefs Preferences, cache *SchemaCache) (MutationQuery, error) {
	return BuildDeleteWithCacheMaxRows(schema, relation, q, prefs, cache, 0)
}

func BuildDeleteWithCacheMaxRows(schema, relation string, q url.Values, prefs Preferences, cache *SchemaCache, maxRows int64) (MutationQuery, error) {
	args := &Args{}
	cte, err := deleteCTEWithCache(schema, relation, q, prefs, cache, args)
	if err != nil {
		return MutationQuery{}, err
	}
	planSource, planArgs, err := deletePlanSourceWithCache(schema, relation, q, cache, prefs.ReturnRepresentation)
	if err != nil {
		return MutationQuery{}, err
	}
	return buildMutationRepresentation(schema, relation, cte, mutationSelectQuery(q, prefs), cache, args, maxRows, prefs.ReturnRepresentation, false, planSource, planArgs)
}

func BuildPutWithCache(schema, relation string, row map[string]any, q url.Values, prefs Preferences, cache *SchemaCache) (PutQuery, error) {
	return BuildPutWithCacheMaxRows(schema, relation, row, q, prefs, cache, 0)
}

func BuildPutWithCacheMaxRows(schema, relation string, row map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, maxRows int64) (PutQuery, error) {
	return BuildPutWithCacheMaxRowsShape(schema, relation, row, q, prefs, cache, maxRows, false)
}

func BuildPutWithCacheMaxRowsShape(schema, relation string, row map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, maxRows int64, jsonBodyIsObject bool) (PutQuery, error) {
	if len(row) == 0 {
		return PutQuery{}, BadRequestf("empty put object")
	}
	if q.Get("limit") != "" || q.Get("offset") != "" {
		return PutQuery{}, PutLimitNotAllowed()
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return PutQuery{}, cache.TableNotFound(schema, relation)
	}
	pkFilters, err := putPrimaryKeyFilters(table, q)
	if err != nil {
		return PutQuery{}, err
	}
	if !putPayloadMatchesPK(row, pkFilters) {
		return PutQuery{}, PutMatchingPKError()
	}
	mutArgs := &Args{}
	putPrefs := prefs
	putPrefs.Resolution = "merge-duplicates"
	putQ := cloneValues(q)
	putQ.Set("on_conflict", strings.Join(table.PrimaryKey, ","))
	cte, err := insertCTEWithCache(schema, relation, []map[string]any{row}, putQ, putPrefs, cache, jsonBodyIsObject, q, mutArgs)
	if err != nil {
		return PutQuery{}, err
	}
	planSource, planArgs, err := insertPlanSourceWithCache(schema, relation, []map[string]any{row}, putQ, putPrefs, cache, maxRows, jsonBodyIsObject, prefs.ReturnRepresentation, q)
	if err != nil {
		return PutQuery{}, err
	}
	mutation, err := buildMutationRepresentation(schema, relation, cte, mutationSelectQuery(q, prefs), cache, mutArgs, maxRows, prefs.ReturnRepresentation, true, planSource, planArgs)
	if err != nil {
		return PutQuery{}, err
	}
	existsSQL, existsArgs, err := putExistsQuery(schema, relation, table, pkFilters)
	if err != nil {
		return PutQuery{}, err
	}
	return PutQuery{MutationQuery: mutation, ExistsSQL: existsSQL, ExistsArgs: existsArgs}, nil
}

func withDefaultUpsertConflict(schema, relation string, q url.Values, prefs Preferences, cache *SchemaCache) (url.Values, Preferences, error) {
	if prefs.Resolution == "" || q.Get("on_conflict") != "" {
		return q, prefs, nil
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return nil, Preferences{}, cache.TableNotFound(schema, relation)
	}
	if len(table.PrimaryKey) == 0 {
		prefs.Resolution = ""
		return q, prefs, nil
	}
	out := cloneValues(q)
	out.Set("on_conflict", strings.Join(table.PrimaryKey, ","))
	return out, prefs, nil
}

func BuildInsertMediaWithCache(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences, handler MediaHandler) (MutationQuery, error) {
	args := &Args{}
	cte, err := insertCTE(schema, relation, rows, q, prefs, args)
	if err != nil {
		return MutationQuery{}, err
	}
	return buildMutationMedia(cte, handler, args), nil
}

func BuildUpdateMediaWithCache(schema, relation string, patch map[string]any, q url.Values, prefs Preferences, handler MediaHandler) (MutationQuery, error) {
	args := &Args{}
	cte, err := updateCTE(schema, relation, patch, q, prefs, args)
	if err != nil {
		return MutationQuery{}, err
	}
	return buildMutationMedia(cte, handler, args), nil
}

func BuildDeleteMediaWithCache(schema, relation string, q url.Values, handler MediaHandler) (MutationQuery, error) {
	args := &Args{}
	cte, err := deleteCTE(schema, relation, q, args)
	if err != nil {
		return MutationQuery{}, err
	}
	return buildMutationMedia(cte, handler, args), nil
}

func insertCTE(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences, args *Args) (string, error) {
	if len(rows) == 0 {
		return "", BadRequestf("empty insert body")
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", err
	}
	keys, err := mutationColumns(rows, q, prefs)
	if err != nil {
		return "", err
	}
	values := make([]string, len(rows))
	for i, row := range rows {
		ph := make([]string, len(keys))
		for j, key := range keys {
			if value, ok := row[key]; ok {
				ph[j] = args.Add(value)
			} else if prefs.Missing == "default" {
				ph[j] = "default"
			} else {
				ph[j] = args.Add(nil)
			}
		}
		values[i] = "(" + strings.Join(ph, ",") + ")"
	}
	columnSQL, err := identifiers(keys)
	if err != nil {
		return "", err
	}
	conflict, err := conflictClause(keys, q.Get("on_conflict"), prefs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("with _postgrest_mutation as (insert into %s (%s) values %s%s returning *)",
		qualified,
		strings.Join(columnSQL, ","),
		strings.Join(values, ","),
		conflict,
	), nil
}

func insertCTEWithCache(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, jsonBodyIsObject bool, putConditions url.Values, args *Args) (string, error) {
	if cache == nil {
		return insertCTE(schema, relation, rows, q, prefs, args)
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return "", cache.TableNotFound(schema, relation)
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "with _postgrest_mutation as (select * from " + qualified + " where false)", nil
	}
	keys, err := mutationColumnsWithCache(rows, q, prefs, table, true)
	if err != nil {
		return "", err
	}
	conflict, err := conflictClause(keys, q.Get("on_conflict"), prefs)
	if err != nil {
		return "", err
	}
	if len(keys) == 0 {
		sourceSQL := "default values"
		if len(rows) > 1 {
			sourceSQL = fmt.Sprintf("select from generate_series(1,%d)", len(rows))
		}
		return "with _postgrest_mutation as (insert into " + qualified + " " + sourceSQL + " returning " + mutationActualReturning(relation, table, q, prefs) + ")", nil
	}
	columnSQL, err := identifiers(keys)
	if err != nil {
		return "", err
	}
	sourceSQL, err := insertSourceSQLWithCache(schema, relation, rows, keys, q, prefs, cache, table, jsonBodyIsObject, putConditions, args)
	if err != nil {
		return "", err
	}
	return "with _postgrest_mutation as (insert into " + qualified + " (" + strings.Join(columnSQL, ",") + ") " + sourceSQL + conflict + " returning " + mutationActualReturning(relation, table, q, prefs) + ")", nil
}

func insertPlanSourceWithCache(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, maxRows int64, jsonBodyIsObject bool, returnRepresentation bool, putConditions url.Values) (string, *Args, error) {
	if cache == nil {
		return "", nil, nil
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return "", nil, cache.TableNotFound(schema, relation)
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", nil, err
	}
	if len(rows) == 0 {
		return "select * from " + qualified + " where false", &Args{}, nil
	}
	keys, err := mutationColumnsWithCache(rows, q, prefs, table, true)
	if err != nil {
		return "", nil, err
	}
	args := &Args{}
	if len(keys) == 0 {
		sourceSQL := "default values"
		if len(rows) > 1 {
			sourceSQL = fmt.Sprintf("select from generate_series(1,%d)", len(rows))
		}
		return "insert into " + qualified + " " + sourceSQL + " returning " + mutationPlanReturning(relation, table, q, returnRepresentation), args, nil
	}
	columnSQL, err := identifiers(keys)
	if err != nil {
		return "", nil, err
	}
	sourceSQL, err := insertSourceSQLWithCache(schema, relation, rows, keys, q, prefs, cache, table, jsonBodyIsObject, putConditions, args)
	if err != nil {
		return "", nil, err
	}
	conflict, err := conflictClauseForPlan(keys, q.Get("on_conflict"), prefs)
	if err != nil {
		return "", nil, err
	}
	returning := mutationPlanReturning(relation, table, q, returnRepresentation)
	_ = maxRows
	return "insert into " + qualified + " (" + strings.Join(columnSQL, ",") + ") " + sourceSQL + conflict + " returning " + returning, args, nil
}

func insertSourceSQLWithCache(schema, relation string, rows []map[string]any, keys []string, q url.Values, prefs Preferences, cache *SchemaCache, table Table, jsonBodyIsObject bool, putConditions url.Values, args *Args) (string, error) {
	body, err := json.Marshal(rows)
	if err != nil {
		return "", err
	}
	if jsonBodyIsObject && len(rows) == 1 {
		body, err = json.Marshal(rows[0])
		if err != nil {
			return "", err
		}
	}
	jsonParam := args.Add(string(body))
	includeDefaults := prefs.Missing == "default"
	jsonCast := "json"
	bodySource := "pgrst_payload.json_data"
	jsonToRecord := "json_to_recordset"
	if jsonBodyIsObject && len(rows) == 1 {
		jsonToRecord = "json_to_record"
	}
	defaultsSQL := ""
	if includeDefaults {
		jsonCast = "jsonb"
		defaults := mutationDefaultPairs(keys, table)
		if len(defaults) > 0 {
			bodySource = "pgrst_json_defs.val"
			if jsonBodyIsObject && len(rows) == 1 {
				jsonToRecord = "jsonb_to_record"
				defaultsSQL = "LATERAL (SELECT jsonb_build_object(" + strings.Join(defaults, ",") + ") || pgrst_payload.json_data AS val) pgrst_json_defs, "
			} else {
				jsonToRecord = "jsonb_to_recordset"
				defaultsSQL = "LATERAL (SELECT jsonb_agg((" + "jsonb_build_object(" + strings.Join(defaults, ",") + ") || elem)) AS val from jsonb_array_elements(pgrst_payload.json_data) elem) pgrst_json_defs, "
			}
		} else if jsonBodyIsObject && len(rows) == 1 {
			jsonToRecord = "jsonb_to_record"
		} else {
			jsonToRecord = "jsonb_to_recordset"
		}
	}
	namedCols := make([]string, len(keys))
	parsedCols := make([]string, len(keys))
	typedCols := make([]string, len(keys))
	for i, key := range keys {
		ident, err := Ident(key)
		if err != nil {
			return "", err
		}
		col, _ := tableColumn(table, key)
		inputFn := columnInputRepresentationFunction(cache, col, "json")
		valueSQL := "pgrst_body." + ident
		colType := mutationPlanColumnType(key, table)
		if inputFn != "" {
			valueSQL = inputFn + "(" + valueSQL + ")"
			colType = "json"
		}
		namedCols[i] = valueSQL + " as " + ident
		parsedCols[i] = ident
		typedCols[i] = ident + " " + colType
	}
	whereParts := []string{}
	if prefs.Resolution == "merge-duplicates" {
		whereParts = append(whereParts, pgrstInsertedConfig(true))
	}
	if putConditions != nil && HasRootFilter(putConditions) {
		putWhere, err := WhereClauseForAliasWithResolver(rootOnlyQuery(putConditions), args, "pgrst_body", "", nil, tableFilterResolver(cache, schema, relation))
		if err != nil {
			return "", err
		}
		if trimmed, ok := strings.CutPrefix(strings.TrimSpace(putWhere), "where "); ok {
			whereParts = append(whereParts, trimmed)
		}
	}
	whereSQL := ""
	if len(whereParts) > 0 {
		whereSQL = " WHERE " + strings.Join(whereParts, " AND ")
	}
	sourceSQL := "SELECT " + strings.Join(namedCols, ", ") +
		" FROM (SELECT " + jsonParam + "::" + jsonCast + " AS json_data) pgrst_payload, " +
		defaultsSQL +
		"LATERAL (SELECT " + strings.Join(parsedCols, ", ") + " FROM " + jsonToRecord + "(" + bodySource + ") AS _(" + strings.Join(typedCols, ", ") + ")) pgrst_body" +
		whereSQL
	return sourceSQL, nil
}

func updatePlanSourceWithCache(schema, relation string, patch map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, returnRepresentation bool) (string, *Args, error) {
	if cache == nil {
		return "", nil, nil
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return "", nil, cache.TableNotFound(schema, relation)
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", nil, err
	}
	keys, err := updateColumnsWithCache(patch, q, table, true)
	if err != nil {
		return "", nil, err
	}
	if len(keys) == 0 {
		return "select * from " + qualified + " where false", &Args{}, nil
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return "", nil, err
	}
	args := &Args{}
	jsonParam := args.Add(string(body))
	setParts := make([]string, len(keys))
	parsedCols := make([]string, len(keys))
	typedCols := make([]string, len(keys))
	for i, key := range keys {
		ident, err := Ident(key)
		if err != nil {
			return "", nil, err
		}
		setParts[i] = ident + " = pgrst_body." + ident
		parsedCols[i] = ident
		typedCols[i] = ident + " " + mutationPlanColumnType(key, table)
	}
	where, err := WhereClauseWithResolver(rootOnlyQuery(q), args, nil, tableFilterResolver(cache, schema, relation))
	if err != nil {
		return "", nil, err
	}
	sourceSQL := "update " + qualified + " set " + strings.Join(setParts, ", ") + " " +
		"from (SELECT " + jsonParam + "::json AS json_data) pgrst_payload, " +
		"LATERAL (SELECT " + strings.Join(parsedCols, ", ") + " FROM json_to_record(pgrst_payload.json_data) AS _(" + strings.Join(typedCols, ", ") + ")) pgrst_body" +
		where +
		" returning " + mutationPlanReturning(relation, table, q, returnRepresentation)
	_ = prefs
	return sourceSQL, args, nil
}

func deletePlanSourceWithCache(schema, relation string, q url.Values, cache *SchemaCache, returnRepresentation bool) (string, *Args, error) {
	if cache == nil {
		return "", nil, nil
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return "", nil, cache.TableNotFound(schema, relation)
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", nil, err
	}
	args := &Args{}
	where, err := WhereClauseWithResolver(rootOnlyQuery(q), args, nil, tableFilterResolver(cache, schema, relation))
	if err != nil {
		return "", nil, err
	}
	return "delete from " + qualified + where + " returning " + mutationPlanReturning(relation, table, q, returnRepresentation), args, nil
}

func mutationDefaultPairs(keys []string, table Table) []string {
	columns := map[string]Column{}
	for _, col := range table.Columns {
		columns[col.Name] = col
	}
	var out []string
	for _, key := range keys {
		col, ok := columns[key]
		if !ok || strings.TrimSpace(col.Default) == "" {
			continue
		}
		out = append(out, pgLiteral(key)+", "+col.Default)
	}
	return out
}

func mutationColumnsWithCache(rows []map[string]any, q url.Values, prefs Preferences, table Table, allowEmptyObject bool) ([]string, error) {
	if raw, ok := rawColumnsParam(q); ok {
		if strings.TrimSpace(raw) == "" {
			return nil, ParseError(
				`"failed to parse columns parameter ()" (line 1, column 1)`,
				"unexpected end of input expecting field name (* or [a..z0..9_$])",
			)
		}
		cols, err := ColumnsParam(raw)
		if err != nil {
			return nil, err
		}
		for _, col := range cols {
			if _, ok := tableColumn(table, col); !ok {
				return nil, ColumnNotFoundInSchemaCache(table.Name, col)
			}
		}
		return cols, nil
	}
	if len(rows) == 0 {
		return nil, nil
	}
	keys := sortedKeys(rows[0])
	if len(keys) == 0 {
		if allowEmptyObject {
			return nil, nil
		}
		return nil, BadRequestf("empty insert object")
	}
	if prefs.Missing != "default" {
		want := strings.Join(keys, "\x00")
		for _, row := range rows[1:] {
			if got := strings.Join(sortedKeys(row), "\x00"); got != want {
				return nil, BadRequestf("all insert objects must have the same keys")
			}
		}
	}
	return keys, nil
}

func updateColumnsWithCache(patch map[string]any, q url.Values, table Table, allowEmptyObject bool) ([]string, error) {
	if raw, ok := rawColumnsParam(q); ok {
		if strings.TrimSpace(raw) == "" {
			return nil, ParseError(
				`"failed to parse columns parameter ()" (line 1, column 1)`,
				"unexpected end of input expecting field name (* or [a..z0..9_$])",
			)
		}
		cols, err := ColumnsParam(raw)
		if err != nil {
			return nil, err
		}
		for _, col := range cols {
			if _, ok := tableColumn(table, col); !ok {
				return nil, ColumnNotFoundInSchemaCache(table.Name, col)
			}
		}
		return cols, nil
	}
	keys := sortedKeys(patch)
	if len(keys) == 0 {
		if allowEmptyObject {
			return nil, nil
		}
		return nil, BadRequestf("empty patch object")
	}
	return keys, nil
}

func rawColumnsParam(q url.Values) (string, bool) {
	values, ok := q["columns"]
	if !ok {
		return "", false
	}
	if len(values) == 0 {
		return "", true
	}
	return values[0], true
}

func tableColumn(table Table, name string) (Column, bool) {
	for _, col := range table.Columns {
		if col.Name == name {
			return col, true
		}
	}
	return Column{}, false
}

func mutationPlanColumnType(key string, table Table) string {
	for _, col := range table.Columns {
		if col.Name != key {
			continue
		}
		if typ := strings.TrimSpace(col.Type); typ != "" {
			if col.MaxLength != nil {
				switch strings.ToLower(typ) {
				case "bit", "bit varying", "character", "character varying", "char", "varchar":
					return fmt.Sprintf("%s(%d)", typ, *col.MaxLength)
				}
			}
			return typ
		}
		if typ := strings.TrimSpace(col.NominalType); typ != "" {
			if col.MaxLength != nil {
				switch strings.ToLower(typ) {
				case "bit", "bit varying", "character", "character varying", "char", "varchar":
					return fmt.Sprintf("%s(%d)", typ, *col.MaxLength)
				}
			}
			return typ
		}
		if col.UDTSchema != "" && col.UDTName != "" {
			return CatalogQualified(col.UDTSchema, col.UDTName)
		}
	}
	return "jsonb"
}

func mutationPlanReturning(relation string, table Table, q url.Values, returnRepresentation bool) string {
	if !returnRepresentation {
		return "1"
	}
	if strings.TrimSpace(q.Get("select")) == "" {
		return "*"
	}
	items, err := ParseSelectTree(q.Get("select"))
	if err != nil {
		return "*"
	}
	needed := map[string]bool{}
	for _, item := range items {
		if item.Embed {
			continue
		}
		if item.Name == "*" {
			return "*"
		}
		if item.Name != "" {
			needed[item.Name] = true
		}
	}
	if len(needed) == 0 {
		return "*"
	}
	cols := make([]string, 0, len(table.Columns))
	for _, col := range table.Columns {
		if needed[col.Name] {
			ident, err := Ident(col.Name)
			if err == nil {
				cols = append(cols, ident)
			}
		}
	}
	if len(cols) == 0 {
		return "*"
	}
	_ = relation
	return strings.Join(cols, ", ")
}

func mutationActualReturning(relation string, table Table, q url.Values, prefs Preferences) string {
	if prefs.ReturnRepresentation {
		if SelectHasEmbeds(q.Get("select")) {
			return "*"
		}
		return mutationPlanReturning(relation, table, q, true)
	}
	if prefs.Return == "headers-only" {
		return mutationHeadersOnlyReturning(table)
	}
	return "1"
}

func mutationActualReturningForAlias(relation string, table Table, q url.Values, prefs Preferences, alias string) string {
	if prefs.ReturnRepresentation {
		if SelectHasEmbeds(q.Get("select")) {
			return alias + ".*"
		}
		return mutationPlanReturningForAlias(relation, table, q, true, alias)
	}
	if prefs.Return == "headers-only" {
		return mutationHeadersOnlyReturningForAlias(table, alias)
	}
	return "1"
}

func mutationPlanReturningForAlias(relation string, table Table, q url.Values, returnRepresentation bool, alias string) string {
	if !returnRepresentation {
		return "1"
	}
	if strings.TrimSpace(q.Get("select")) == "" {
		return alias + ".*"
	}
	items, err := ParseSelectTree(q.Get("select"))
	if err != nil {
		return alias + ".*"
	}
	needed := map[string]bool{}
	for _, item := range items {
		if item.Embed {
			continue
		}
		if item.Name == "*" {
			return alias + ".*"
		}
		if item.Name != "" {
			needed[item.Name] = true
		}
	}
	if len(needed) == 0 {
		return alias + ".*"
	}
	cols := make([]string, 0, len(table.Columns))
	for _, col := range table.Columns {
		if needed[col.Name] {
			ident, err := Ident(col.Name)
			if err == nil {
				cols = append(cols, alias+"."+ident)
			}
		}
	}
	if len(cols) == 0 {
		return alias + ".*"
	}
	_ = relation
	return strings.Join(cols, ", ")
}

func mutationHeadersOnlyReturning(table Table) string {
	if len(table.PrimaryKey) == 0 {
		return "1"
	}
	cols := make([]string, 0, len(table.PrimaryKey))
	for _, key := range table.PrimaryKey {
		ident, err := Ident(key)
		if err != nil {
			return "1"
		}
		cols = append(cols, ident)
	}
	return strings.Join(cols, ", ")
}

func mutationHeadersOnlyReturningForAlias(table Table, alias string) string {
	if len(table.PrimaryKey) == 0 {
		return "1"
	}
	cols := make([]string, 0, len(table.PrimaryKey))
	for _, key := range table.PrimaryKey {
		ident, err := Ident(key)
		if err != nil {
			return "1"
		}
		cols = append(cols, alias+"."+ident)
	}
	return strings.Join(cols, ", ")
}

func pgrstInsertedConfig(add bool) string {
	symbol := "+"
	num := "0"
	if !add {
		symbol = "-"
		num = "-1"
	}
	return "set_config('pgrst.inserted', (coalesce(nullif(current_setting('pgrst.inserted', true), '')::int, 0) " + symbol + " 1)::text, true) <> '" + num + "'"
}

func conflictClauseForPlan(insertKeys []string, raw string, prefs Preferences) (string, error) {
	if prefs.Resolution == "" {
		return "", nil
	}
	conflictCols := splitTopLevel(raw, ',')
	for _, col := range conflictCols {
		if err := CheckIdent("on_conflict column", col); err != nil {
			return "", err
		}
	}
	target := ""
	if len(conflictCols) > 0 {
		idents, _ := identifiers(conflictCols)
		target = "(" + strings.Join(idents, ", ") + ")"
	}
	switch prefs.Resolution {
	case "ignore-duplicates":
		return " on conflict" + target + " do nothing", nil
	case "merge-duplicates":
		if len(conflictCols) == 0 {
			return "", BadRequestf("Prefer: resolution=merge-duplicates requires on_conflict")
		}
		if len(insertKeys) == 0 {
			return " on conflict" + target + " do nothing", nil
		}
		sets := make([]string, 0, len(insertKeys))
		for _, key := range insertKeys {
			col, _ := Ident(key)
			sets = append(sets, col+" = EXCLUDED."+col)
		}
		return " on conflict" + target + " do update set " + strings.Join(sets, ", ") + " WHERE " + pgrstInsertedConfig(false), nil
	default:
		return "", BadRequestf("unsupported resolution %q", prefs.Resolution)
	}
}

func updateCTE(schema, relation string, patch map[string]any, q url.Values, prefs Preferences, args *Args) (string, error) {
	return updateCTEWithResolver(schema, relation, patch, q, prefs, args, nil)
}

func updateCTEWithResolver(schema, relation string, patch map[string]any, q url.Values, prefs Preferences, args *Args, resolver filterFieldResolver) (string, error) {
	if len(patch) == 0 {
		return "", BadRequestf("empty patch body")
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", err
	}
	keys, err := updateColumns(patch, q)
	if err != nil {
		return "", err
	}
	sets := make([]string, len(keys))
	for i, key := range keys {
		col, err := Ident(key)
		if err != nil {
			return "", err
		}
		if value, ok := patch[key]; ok {
			sets[i] = col + " = " + args.Add(value)
		} else if prefs.Missing == "default" {
			sets[i] = col + " = default"
		} else {
			sets[i] = col + " = " + args.Add(nil)
		}
	}
	where, err := WhereClauseWithResolver(rootOnlyQuery(q), args, nil, resolver)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("with _postgrest_mutation as (update %s set %s%s returning *)",
		qualified,
		strings.Join(sets, ","),
		where,
	), nil
}

func updateCTEWithCache(schema, relation string, patch map[string]any, q url.Values, prefs Preferences, cache *SchemaCache, args *Args) (string, error) {
	if cache == nil {
		return updateCTEWithResolver(schema, relation, patch, q, prefs, args, nil)
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return "", cache.TableNotFound(schema, relation)
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", err
	}
	keys, err := updateColumnsWithCache(patch, q, table, true)
	if err != nil {
		return "", err
	}
	if len(keys) == 0 {
		return "with _postgrest_mutation as (select * from " + qualified + " where false)", nil
	}
	sourceKeys := keys
	if prefs.Missing == "default" {
		sourceKeys = make([]string, 0, len(keys))
		for _, key := range keys {
			if _, ok := patch[key]; ok {
				sourceKeys = append(sourceKeys, key)
			}
		}
	}
	sets := make([]string, len(keys))
	for i, key := range keys {
		col, err := Ident(key)
		if err != nil {
			return "", err
		}
		if prefs.Missing == "default" {
			if _, ok := patch[key]; !ok {
				sets[i] = col + " = default"
				continue
			}
		}
		sets[i] = col + " = _postgrest_body." + col
	}
	fromSQL := ""
	if len(sourceKeys) > 0 {
		sourceSQL, err := updateSourceSQLWithCache(patch, sourceKeys, cache, table, args)
		if err != nil {
			return "", err
		}
		fromSQL = " from (" + sourceSQL + ") as _postgrest_body"
	}
	where, err := WhereClauseForAliasWithResolver(rootOnlyQuery(q), args, "_postgrest_target", "", nil, tableFilterResolver(cache, schema, relation))
	if err != nil {
		return "", err
	}
	return "with _postgrest_mutation as (update " + qualified + " as _postgrest_target set " + strings.Join(sets, ",") +
		fromSQL + where + " returning " + mutationActualReturningForAlias(relation, table, q, prefs, "_postgrest_target") + ")", nil
}

func updateSourceSQLWithCache(patch map[string]any, keys []string, cache *SchemaCache, table Table, args *Args) (string, error) {
	body, err := json.Marshal(patch)
	if err != nil {
		return "", err
	}
	jsonParam := args.Add(string(body))
	namedCols := make([]string, len(keys))
	parsedCols := make([]string, len(keys))
	typedCols := make([]string, len(keys))
	for i, key := range keys {
		ident, err := Ident(key)
		if err != nil {
			return "", err
		}
		col, _ := tableColumn(table, key)
		inputFn := columnInputRepresentationFunction(cache, col, "json")
		valueSQL := "pgrst_body." + ident
		colType := mutationPlanColumnType(key, table)
		if inputFn != "" {
			valueSQL = inputFn + "(" + valueSQL + ")"
			colType = "json"
		}
		namedCols[i] = valueSQL + " as " + ident
		parsedCols[i] = ident
		typedCols[i] = ident + " " + colType
	}
	return "SELECT " + strings.Join(namedCols, ", ") +
		" FROM (SELECT " + jsonParam + "::json AS json_data) pgrst_payload, " +
		"LATERAL (SELECT " + strings.Join(parsedCols, ", ") + " FROM json_to_record(pgrst_payload.json_data) AS _(" + strings.Join(typedCols, ", ") + ")) pgrst_body", nil
}

func deleteCTE(schema, relation string, q url.Values, args *Args) (string, error) {
	return deleteCTEWithResolver(schema, relation, q, args, nil)
}

func deleteCTEWithCache(schema, relation string, q url.Values, prefs Preferences, cache *SchemaCache, args *Args) (string, error) {
	if cache == nil {
		return deleteCTEWithResolver(schema, relation, q, args, nil)
	}
	table, ok := cache.Table(schema, relation)
	if !ok {
		return "", cache.TableNotFound(schema, relation)
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", err
	}
	where, err := WhereClauseForAliasWithResolver(rootOnlyQuery(q), args, "_postgrest_target", "", nil, tableFilterResolver(cache, schema, relation))
	if err != nil {
		return "", err
	}
	return "with _postgrest_mutation as (delete from " + qualified + " as _postgrest_target" + where +
		" returning " + mutationActualReturningForAlias(relation, table, q, prefs, "_postgrest_target") + ")", nil
}

func deleteCTEWithResolver(schema, relation string, q url.Values, args *Args, resolver filterFieldResolver) (string, error) {
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", err
	}
	where, err := WhereClauseWithResolver(rootOnlyQuery(q), args, nil, resolver)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("with _postgrest_mutation as (delete from %s%s returning *)", qualified, where), nil
}

func rootOnlyQuery(q url.Values) url.Values {
	out := make(url.Values, len(q))
	for key, values := range q {
		switch {
		case key == "select", key == "columns", key == "on_conflict", key == "order", key == "limit", key == "offset", key == "or", key == "and":
			out[key] = append([]string(nil), values...)
		case strings.Contains(key, "."):
			continue
		default:
			out[key] = append([]string(nil), values...)
		}
	}
	return out
}

func buildMutationRepresentation(schema, relation, cte string, q url.Values, cache *SchemaCache, args *Args, maxRows int64, returnRepresentation bool, inserted bool, planSource string, planArgs *Args) (MutationQuery, error) {
	items, err := ParseSelectTree(q.Get("select"))
	if err != nil {
		return MutationQuery{}, err
	}
	if cache == nil {
		return MutationQuery{}, BadRequestf("schema cache is required for embedded mutation representation")
	}
	resultSQL := "select _root.* from _postgrest_mutation as _root"
	if returnRepresentation || strings.TrimSpace(q.Get("select")) != "" {
		resultSQL, err = buildMutationRepresentationSelect(schema, relation, "_root", items, q, cache, args, maxRows)
		if err != nil {
			return MutationQuery{}, err
		}
	}
	sql := cte + " select coalesce(json_agg(row_to_json(_postgrest_result)), '[]'::json), count(*) from (" + resultSQL + ") as _postgrest_result"
	if planSource == "" {
		planSource = strings.TrimPrefix(cte, "with _postgrest_mutation as (")
		planSource = strings.TrimSuffix(planSource, ")")
	}
	if planArgs == nil {
		planArgs = args
	}
	planSelectArgs := cloneArgs(planArgs)
	planResultSQL := "SELECT * FROM pgrst_source"
	if returnRepresentation {
		planAlias := mustIdent(relation)
		planResultSQL, err = buildMutationRepresentationSelectFrom(schema, relation, "pgrst_source", planAlias, items, q, cache, planSelectArgs, maxRows)
		if err != nil {
			return MutationQuery{}, err
		}
	}
	planSQL := buildMutationPlanSourceNoAgg(planSource, planResultSQL, inserted)
	planObjectSQL := buildMutationPlanSourceNoAgg(planSource, planResultSQL, inserted)
	if returnRepresentation {
		planSQL = buildMutationPlanSource(planSource, planResultSQL, false, inserted)
		planObjectSQL = buildMutationPlanSource(planSource, planResultSQL, true, inserted)
	}
	return MutationQuery{
		SQL:           sql,
		Args:          args.Values,
		PlanSQL:       planSQL,
		PlanObjectSQL: planObjectSQL,
		PlanArgs:      append([]any(nil), planSelectArgs.Values...),
	}, nil
}

func buildMutationRepresentationSelect(schema, relation, rootAlias string, items []SelectNode, q url.Values, cache *SchemaCache, args *Args, maxRows int64) (string, error) {
	return buildMutationRepresentationSelectFrom(schema, relation, "_postgrest_mutation", rootAlias, items, q, cache, args, maxRows)
}

func buildMutationRepresentationSelectFrom(schema, relation, sourceName, rootAlias string, items []SelectNode, q url.Values, cache *SchemaCache, args *Args, maxRows int64) (string, error) {
	selects, joins, groupBy, hasAgg, embedWhere, err := buildEmbeddedSelects(cache, schema, relation, rootAlias, items, q, args, 0, "", maxRows)
	if err != nil {
		return "", err
	}
	if len(selects) == 0 {
		if starSQL, ok, err := selectStarSQLWithResolver(rootAlias, tableFilterResolverForAlias(cache, schema, relation, rootAlias)); err != nil {
			return "", err
		} else if ok {
			selects = append(selects, starSQL)
		} else {
			selects = append(selects, rootAlias+".*")
		}
	}
	groupSQL := ""
	if hasAgg && len(groupBy) > 0 {
		groupSQL = " group by " + strings.Join(groupBy, ",")
	}
	whereSQL := appendWhere("", embedWhere)
	orderSQL, err := OrderClauseForAliasWithRelated(cache, schema, relation, rootAlias, items, q.Get("order"), 0)
	if err != nil {
		return "", err
	}
	orderSQL = appendRootOrderTieBreakers(cache, schema, relation, rootAlias, items, q.Get("order"), orderSQL)
	return fmt.Sprintf("select %s from %s as %s%s%s%s%s", strings.Join(selects, ","), sourceName, rootAlias, joins, whereSQL, groupSQL, orderSQL), nil
}

func putPrimaryKeyFilters(table Table, q url.Values) (map[string]string, error) {
	if len(table.PrimaryKey) == 0 {
		return nil, InvalidFilters()
	}
	pk := map[string]bool{}
	for _, col := range table.PrimaryKey {
		pk[col] = true
	}
	filters := map[string]string{}
	for key, values := range q {
		switch {
		case key == "select", key == "columns", key == "on_conflict", key == "order":
			continue
		case strings.HasSuffix(key, ".order") || strings.HasSuffix(key, ".limit") || strings.HasSuffix(key, ".offset"):
			continue
		case key == "limit" || key == "offset":
			return nil, PutLimitNotAllowed()
		}
		if !pk[key] || len(values) != 1 {
			return nil, InvalidFilters()
		}
		value := values[0]
		raw, ok := strings.CutPrefix(value, "eq.")
		if !ok {
			return nil, InvalidFilters()
		}
		filters[key] = raw
	}
	if len(filters) != len(table.PrimaryKey) {
		return nil, InvalidFilters()
	}
	for _, col := range table.PrimaryKey {
		if _, ok := filters[col]; !ok {
			return nil, InvalidFilters()
		}
	}
	return filters, nil
}

func putPayloadMatchesPK(row map[string]any, filters map[string]string) bool {
	for key, want := range filters {
		got, ok := row[key]
		if !ok {
			return false
		}
		if !scalarMatchesFilter(got, want) {
			return false
		}
	}
	return true
}

func scalarMatchesFilter(got any, want string) bool {
	switch v := got.(type) {
	case string:
		return v == want
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64) == want
	case bool:
		return strconv.FormatBool(v) == want
	case nil:
		return want == "null"
	default:
		return fmt.Sprint(v) == want
	}
}

func putExistsQuery(schema, relation string, table Table, filters map[string]string) (string, []any, error) {
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return "", nil, err
	}
	args := &Args{}
	parts := make([]string, len(table.PrimaryKey))
	for i, col := range table.PrimaryKey {
		ident, err := Ident(col)
		if err != nil {
			return "", nil, err
		}
		parts[i] = ident + " = " + args.Add(filters[col])
	}
	return "select count(*) from " + qualified + " where " + strings.Join(parts, " and "), args.Values, nil
}

func cloneValues(q url.Values) url.Values {
	out := make(url.Values, len(q))
	for key, values := range q {
		out[key] = append([]string(nil), values...)
	}
	return out
}

func mutationSelectQuery(q url.Values, prefs Preferences) url.Values {
	if prefs.ReturnRepresentation {
		return q
	}
	out := cloneValues(q)
	out.Del("select")
	return out
}

func buildMutationMedia(cte string, handler MediaHandler, args *Args) MutationQuery {
	sql := cte + " select " + mediaHandlerAggregateSQL("_postgrest_result", handler) + ", count(*) from (select * from _postgrest_mutation) as _postgrest_result"
	plan := cte +
		", pgrst_source AS ( select * from _postgrest_mutation ) " +
		"SELECT '' AS total_result_set, " +
		"pg_catalog.count(_postgrest_t) AS page_total, " +
		"'' AS header, " +
		MediaHandlerAggregateCallSQL("_postgrest_t", handler) + " AS body, " +
		"nullif(current_setting('response.headers', true), '') AS response_headers, " +
		"nullif(current_setting('response.status', true), '') AS response_status, " +
		"'' AS response_inserted FROM ( SELECT * FROM pgrst_source ) _postgrest_t"
	return MutationQuery{SQL: sql, Args: args.Values, PlanSQL: plan, PlanArgs: append([]any(nil), args.Values...)}
}

func mediaHandlerAggregateSQL(alias string, handler MediaHandler) string {
	return MediaHandlerOutputSQL(MediaHandlerAggregateCallSQL(alias, handler), handler, true)
}

func MediaHandlerAggregateCallSQL(alias string, handler MediaHandler) string {
	arg := alias
	if !handler.AnyElement {
		arg = alias + "::" + CatalogQualified(handler.TargetSchema, handler.TargetName)
	}
	return fmt.Sprintf("%s(%s)", CatalogQualified(handler.Schema, handler.Name), arg)
}

func MediaHandlerOutputSQL(expr string, handler MediaHandler, coalesceEmpty bool) string {
	typ := CatalogQualified(handler.MediaSchema, handler.MediaTypeName)
	if mediaHandlerIsJSONB(handler) {
		return "('\\x01'::bytea || convert_to((" + expr + ")::text, 'UTF8'))"
	}
	if mediaHandlerIsJSON(handler) {
		return expr
	}
	if mediaHandlerIsBytea(handler) {
		if coalesceEmpty {
			return "coalesce(" + expr + ", ''::" + typ + ")::bytea"
		}
		return "(" + expr + ")::bytea"
	}
	if coalesceEmpty {
		return "coalesce(" + expr + ", ''::" + typ + ")"
	}
	return expr
}

func mediaHandlerIsJSON(handler MediaHandler) bool {
	media := strings.ToLower(handler.MediaType + " " + handler.ResolvedType + " " + handler.MediaTypeName)
	return strings.Contains(media, "json")
}

func mediaHandlerIsJSONB(handler MediaHandler) bool {
	media := strings.ToLower(handler.MediaType + " " + handler.ResolvedType + " " + handler.MediaTypeName)
	return strings.Contains(media, "geo+json") || strings.Contains(media, "geo2+json")
}

func mediaHandlerIsBytea(handler MediaHandler) bool {
	media := strings.ToLower(handler.MediaType + " " + handler.ResolvedType + " " + handler.MediaTypeName)
	switch {
	case strings.Contains(media, "octet-stream"),
		strings.Contains(media, "image/"),
		strings.Contains(media, "vnd.twkb"),
		strings.Contains(media, "*/*"):
		return true
	default:
		return false
	}
}
