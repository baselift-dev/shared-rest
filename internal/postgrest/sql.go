package postgrest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

type ReadQuery struct {
	SQL              string
	PageSQL          string
	PlanSQL          string
	PlanArgs         []any
	PlanCountSQL     string
	Args             []any
	CountSQL         string
	CountArgs        []any
	ExplainSQL       string
	ExplainArgs      []any
	Range            RangeSpec
	FunctionSettings map[string]string
	IsolationLevel   string
	SingleRow        bool
	Void             bool
	RecordAggregate  bool
}

type RoutineRuntime struct {
	FunctionSettings map[string]string
	IsolationLevel   string
}

type MutationQuery struct {
	SQL                string
	Args               []any
	PlanSQL            string
	PlanObjectSQL      string
	PlanArgs           []any
	TracksInserted     bool
	AppliedPreferences *Preferences
}

type PutQuery struct {
	MutationQuery
	ExistsSQL  string
	ExistsArgs []any
}

type RPCPayload struct {
	Params    map[string]any
	Raw       []byte
	MediaType string
	HasRaw    bool
}

func NamedRPCPayload(params map[string]any) RPCPayload {
	if params == nil {
		params = map[string]any{}
	}
	return RPCPayload{Params: params}
}

func RawRPCPayload(mediaType string, raw []byte, params map[string]any) RPCPayload {
	if params == nil {
		params = map[string]any{}
	}
	return RPCPayload{Params: params, Raw: append([]byte(nil), raw...), MediaType: strings.ToLower(strings.TrimSpace(mediaType)), HasRaw: true}
}

func BuildRead(schema, relation string, q url.Values, h http.Header, method string, prefs Preferences) (ReadQuery, error) {
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return ReadQuery{}, err
	}
	return buildReadFromSource("select * from "+qualified, q, h, method, prefs, &Args{}, nil)
}

func buildReadFromSource(sourceSQL string, q url.Values, h http.Header, method string, prefs Preferences, args *Args, rpcParamKeys map[string]bool) (ReadQuery, error) {
	return buildReadFromSourceWithResolver(sourceSQL, q, h, method, prefs, args, rpcParamKeys, nil)
}

func buildReadFromSourceWithResolver(sourceSQL string, q url.Values, h http.Header, method string, prefs Preferences, args *Args, rpcParamKeys map[string]bool, resolver filterFieldResolver) (ReadQuery, error) {
	cols, groupBy, hasAgg, err := SelectListWithResolver(q, resolver)
	if err != nil {
		return ReadQuery{}, err
	}
	where, err := WhereClauseWithResolver(q, args, rpcParamKeys, resolver)
	if err != nil {
		return ReadQuery{}, err
	}
	order, err := OrderClauseWithResolver(q.Get("order"), resolver)
	if err != nil {
		return ReadQuery{}, err
	}
	rng, err := ParseRange(q, h, method)
	if err != nil {
		return ReadQuery{}, err
	}

	groupSQL := ""
	if hasAgg && len(groupBy) > 0 {
		groupSQL = " group by " + strings.Join(groupBy, ",")
	}
	pageSQL := fmt.Sprintf("select %s from (%s) as _postgrest_source%s%s%s", cols, sourceSQL, where, groupSQL, order)
	pageSQL = rng.Apply(pageSQL)
	readSQL := readAggregateSQL(pageSQL, false)
	planSQL := BuildReadPlan(pageSQL, "", prefs, rng, 0)

	var countSQL string
	var countArgs []any
	var countSourceSQL string
	var explainSQL string
	var explainArgs []any
	if prefs.Count != "" || method == http.MethodHead {
		countSourceSQL = "select 1 from (" + sourceSQL + ") as _postgrest_source" + where + groupSQL
		countSQL = "select count(*) from (" + countSourceSQL + ") as _postgrest_count"
		countArgs = append([]any(nil), args.Values...)
		explainSQL = BuildExplainCount(countSourceSQL)
		explainArgs = append([]any(nil), args.Values...)
		planSQL = BuildReadPlan(pageSQL, countSourceSQL, prefs, rng, 0)
	}
	return ReadQuery{
		SQL:          readSQL,
		PageSQL:      pageSQL,
		PlanSQL:      planSQL,
		PlanArgs:     append([]any(nil), args.Values...),
		PlanCountSQL: countSourceSQL,
		Args:         append([]any(nil), args.Values...),
		CountSQL:     countSQL,
		CountArgs:    countArgs,
		ExplainSQL:   explainSQL,
		ExplainArgs:  explainArgs,
		Range:        rng,
	}, nil
}

func BuildMediaHandlerRead(pageSQL string, handler MediaHandler) string {
	return fmt.Sprintf(
		"select %s from (%s) as _postgrest_t",
		MediaHandlerOutputSQL(MediaHandlerAggregateCallSQL("_postgrest_t", handler), handler, true),
		pageSQL,
	)
}

func BuildPageCount(pageSQL string) string {
	return "select count(*) from (" + pageSQL + ") as _postgrest_page_count"
}

func BuildLimitedCount(countSourceSQL string, limit int64) string {
	if limit <= 0 || strings.TrimSpace(countSourceSQL) == "" {
		return ""
	}
	return fmt.Sprintf("select count(*) from (%s limit %d) as _postgrest_count", countSourceSQL, limit)
}

func BuildPageAggregateCount(pageSQL string) string {
	return "with _postgrest_page as (" + pageSQL + ") select coalesce(json_agg(row_to_json(_postgrest_page)), '[]'::json), count(*) from _postgrest_page"
}

func BuildPageAggregateCountWithMaxRows(pageSQL string, maxRows int64) string {
	if maxRows <= 0 {
		return BuildPageAggregateCount(pageSQL)
	}
	return fmt.Sprintf(
		"with _postgrest_page as (%s), _postgrest_limited as (select * from _postgrest_page limit %d) select coalesce(json_agg(row_to_json(_postgrest_limited)), '[]'::json), (select count(*) from _postgrest_page) from _postgrest_limited",
		pageSQL,
		maxRows,
	)
}

func BuildReadPlan(pageSQL, countSourceSQL string, prefs Preferences, rng RangeSpec, maxRows int64) string {
	return buildReadPlan(pageSQL, countSourceSQL, prefs, rng, maxRows, false, "")
}

func BuildReadPlanFromSource(sourceSQL, pageSQL, countSourceSQL string, prefs Preferences, rng RangeSpec, maxRows int64) string {
	return buildReadPlanFromSource(sourceSQL, pageSQL, countSourceSQL, prefs, rng, maxRows, false, "")
}

func BuildReadPlanObject(pageSQL, countSourceSQL string, prefs Preferences, rng RangeSpec, maxRows int64) string {
	return buildReadPlan(pageSQL, countSourceSQL, prefs, rng, maxRows, true, "")
}

func BuildReadPlanCustom(pageSQL, countSourceSQL string, prefs Preferences, rng RangeSpec, maxRows int64, handler MediaHandler) string {
	return buildReadPlan(pageSQL, countSourceSQL, prefs, rng, maxRows, false, MediaHandlerAggregateCallSQL("_postgrest_t", handler))
}

func buildReadPlan(pageSQL, countSourceSQL string, prefs Preferences, rng RangeSpec, maxRows int64, singular bool, customBody string) string {
	return buildReadPlanFromSource(pageSQL, "SELECT * FROM pgrst_source", countSourceSQL, prefs, rng, maxRows, singular, customBody)
}

func buildReadPlanFromSource(sourceSQL, pageSQL, countSourceSQL string, prefs Preferences, rng RangeSpec, maxRows int64, singular bool, customBody string) string {
	countCTE := ""
	totalResult := "null::bigint"
	if prefs.Count != "" {
		if countSourceSQL != "" && (maxRows > 0 || rng.Limit != nil || rng.Offset > 0) {
			countCTE = ", pgrst_source_count AS (" + countSourceSQL + ")"
			totalResult = "(SELECT pg_catalog.count(*) FROM pgrst_source_count)"
		} else {
			totalResult = "pg_catalog.count(_postgrest_t)"
		}
	}
	body := "coalesce(json_agg(_postgrest_t), '[]') AS body"
	if singular {
		body = "coalesce((json_agg(_postgrest_t) -> 0), 'null'::json) AS body"
	}
	if customBody != "" {
		body = customBody + " AS body"
	}
	return "WITH pgrst_source AS ( " + sourceSQL + " ) " + countCTE + " SELECT " +
		totalResult + " AS total_result_set, " +
		"pg_catalog.count(_postgrest_t) AS page_total, " +
		body + ", " +
		"nullif(current_setting('response.headers', true), '') AS response_headers, " +
		"nullif(current_setting('response.status', true), '') AS response_status, " +
		"'' AS response_inserted " +
		"FROM ( " + pageSQL + " ) _postgrest_t"
}

func buildMutationPlan(cte, selectSQL string, singular bool, inserted bool) string {
	sourceSQL := strings.TrimPrefix(cte, "with _postgrest_mutation as (")
	sourceSQL = strings.TrimSuffix(sourceSQL, ")")
	return buildMutationPlanSource(sourceSQL, selectSQL, singular, inserted)
}

func buildMutationPlanSource(sourceSQL, selectSQL string, singular bool, inserted bool) string {
	return buildMutationPlanSourceWithBody(sourceSQL, selectSQL, singular, inserted, true)
}

func buildMutationPlanSourceNoAgg(sourceSQL, selectSQL string, inserted bool) string {
	return buildMutationPlanSourceWithBody(sourceSQL, selectSQL, false, inserted, false)
}

func buildMutationPlanSourceWithBody(sourceSQL, selectSQL string, singular bool, inserted bool, aggregateBody bool) string {
	body := "coalesce(json_agg(_postgrest_t), '[]')"
	if singular {
		body = "coalesce(json_agg(_postgrest_t)->0, 'null')"
	}
	if !aggregateBody {
		body = "''"
	}
	insertedSQL := "''"
	if inserted {
		insertedSQL = "nullif(current_setting('pgrst.inserted', true),'')::int"
	}
	return "WITH pgrst_source AS ( " + sourceSQL + " ) " +
		"SELECT " +
		"'' AS total_result_set, " +
		"pg_catalog.count(_postgrest_t) AS page_total, " +
		"'' AS header, " +
		body + " AS body, " +
		"nullif(current_setting('response.headers', true), '') AS response_headers, " +
		"nullif(current_setting('response.status', true), '') AS response_status, " +
		insertedSQL + " AS response_inserted " +
		"FROM ( " + selectSQL + " ) _postgrest_t"
}

func ApplyMaxRows(query ReadQuery, maxRows int64) ReadQuery {
	if maxRows <= 0 || query.PageSQL == "" {
		return query
	}
	if query.Range.Limit != nil && int64(*query.Range.Limit) <= maxRows {
		return query
	}
	limit := int(maxRows)
	query.Range.Limit = &limit
	query.PageSQL = fmt.Sprintf("select * from (%s) as _postgrest_max_rows limit %d", query.PageSQL, maxRows)
	query.SQL = readAggregateSQL(query.PageSQL, query.RecordAggregate)
	prefs := Preferences{}
	if query.CountSQL != "" {
		prefs.Count = "exact"
	}
	query.PlanSQL = BuildReadPlan(query.PageSQL, query.PlanCountSQL, prefs, query.Range, maxRows)
	query.PlanArgs = append([]any(nil), query.Args...)
	return query
}

func readAggregateSQL(pageSQL string, recordAggregate bool) string {
	return "select coalesce(json_agg(_postgrest_page), '[]'::json) from (" + pageSQL + ") as _postgrest_page"
}

// ReadWithCountSQL returns query.SQL's body and the number of page rows from one
// execution of the page, so callers neither run the page (and any routine in it)
// a second time nor parse the body to count rows. It is empty when query.SQL is
// not the JSON aggregate of PageSQL.
func ReadWithCountSQL(query ReadQuery) string {
	if query.PageSQL == "" || query.SQL != readAggregateSQL(query.PageSQL, query.RecordAggregate) {
		return ""
	}
	return "select coalesce(json_agg(_postgrest_page), '[]'::json), count(*) from (" + query.PageSQL + ") as _postgrest_page"
}

func BuildExplainCount(sourceSQL string) string {
	return "explain (format json) " + sourceSQL
}

func BuildInsert(schema, relation string, rows []map[string]any, q url.Values, prefs Preferences) (MutationQuery, error) {
	if len(rows) == 0 {
		return MutationQuery{}, BadRequestf("empty insert body")
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return MutationQuery{}, err
	}
	keys, err := mutationColumns(rows, q, prefs)
	if err != nil {
		return MutationQuery{}, err
	}
	returning, _, _, err := SelectList(mutationSelectQuery(q, prefs))
	if err != nil {
		return MutationQuery{}, err
	}
	args := &Args{}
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
		return MutationQuery{}, err
	}
	conflict, err := conflictClause(keys, q.Get("on_conflict"), prefs)
	if err != nil {
		return MutationQuery{}, err
	}
	sql := fmt.Sprintf(
		"with _postgrest_mutation as (insert into %s (%s) values %s%s returning %s) select coalesce(json_agg(row_to_json(_postgrest_mutation)), '[]'::json), count(*) from _postgrest_mutation",
		qualified,
		strings.Join(columnSQL, ","),
		strings.Join(values, ","),
		conflict,
		returning,
	)
	cte := fmt.Sprintf(
		"with _postgrest_mutation as (insert into %s (%s) values %s%s returning %s)",
		qualified,
		strings.Join(columnSQL, ","),
		strings.Join(values, ","),
		conflict,
		returning,
	)
	resultSQL := "select * from _postgrest_mutation"
	return MutationQuery{
		SQL:           sql,
		Args:          args.Values,
		PlanSQL:       buildMutationPlan(cte, resultSQL, false, false),
		PlanObjectSQL: buildMutationPlan(cte, resultSQL, true, false),
		PlanArgs:      append([]any(nil), args.Values...),
	}, nil
}

func BuildUpdate(schema, relation string, patch map[string]any, q url.Values, prefs Preferences) (MutationQuery, error) {
	if len(patch) == 0 {
		return MutationQuery{}, BadRequestf("empty patch body")
	}
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return MutationQuery{}, err
	}
	returning, _, _, err := SelectList(mutationSelectQuery(q, prefs))
	if err != nil {
		return MutationQuery{}, err
	}
	args := &Args{}
	keys, err := updateColumns(patch, q)
	if err != nil {
		return MutationQuery{}, err
	}
	sets := make([]string, len(keys))
	for i, key := range keys {
		col, err := Ident(key)
		if err != nil {
			return MutationQuery{}, err
		}
		if value, ok := patch[key]; ok {
			sets[i] = col + " = " + args.Add(value)
		} else if prefs.Missing == "default" {
			sets[i] = col + " = default"
		} else {
			sets[i] = col + " = " + args.Add(nil)
		}
	}
	where, err := WhereClause(q, args, nil)
	if err != nil {
		return MutationQuery{}, err
	}
	sql := fmt.Sprintf(
		"with _postgrest_mutation as (update %s set %s%s returning %s) select coalesce(json_agg(row_to_json(_postgrest_mutation)), '[]'::json), count(*) from _postgrest_mutation",
		qualified,
		strings.Join(sets, ","),
		where,
		returning,
	)
	cte := fmt.Sprintf(
		"with _postgrest_mutation as (update %s set %s%s returning %s)",
		qualified,
		strings.Join(sets, ","),
		where,
		returning,
	)
	resultSQL := "select * from _postgrest_mutation"
	return MutationQuery{
		SQL:           sql,
		Args:          args.Values,
		PlanSQL:       buildMutationPlan(cte, resultSQL, false, false),
		PlanObjectSQL: buildMutationPlan(cte, resultSQL, true, false),
		PlanArgs:      append([]any(nil), args.Values...),
	}, nil
}

func updateColumns(patch map[string]any, q url.Values) ([]string, error) {
	if raw := strings.TrimSpace(q.Get("columns")); raw != "" {
		return ColumnsParam(raw)
	}
	keys := sortedKeys(patch)
	if len(keys) == 0 {
		return nil, BadRequestf("empty patch object")
	}
	return keys, nil
}

func BuildDelete(schema, relation string, q url.Values, prefs Preferences) (MutationQuery, error) {
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return MutationQuery{}, err
	}
	returning, _, _, err := SelectList(mutationSelectQuery(q, prefs))
	if err != nil {
		return MutationQuery{}, err
	}
	args := &Args{}
	where, err := WhereClause(q, args, nil)
	if err != nil {
		return MutationQuery{}, err
	}
	sql := fmt.Sprintf(
		"with _postgrest_mutation as (delete from %s%s returning %s) select coalesce(json_agg(row_to_json(_postgrest_mutation)), '[]'::json), count(*) from _postgrest_mutation",
		qualified,
		where,
		returning,
	)
	cte := fmt.Sprintf("with _postgrest_mutation as (delete from %s%s returning %s)", qualified, where, returning)
	resultSQL := "select * from _postgrest_mutation"
	return MutationQuery{
		SQL:           sql,
		Args:          args.Values,
		PlanSQL:       buildMutationPlan(cte, resultSQL, false, false),
		PlanObjectSQL: buildMutationPlan(cte, resultSQL, true, false),
		PlanArgs:      append([]any(nil), args.Values...),
	}, nil
}

func BuildRPC(schema, routine string, q url.Values, h http.Header, method string, body map[string]any, prefs Preferences) (ReadQuery, error) {
	return BuildRPCWithPayload(schema, routine, q, h, method, NamedRPCPayload(body), prefs, nil)
}

func BuildRPCWithPayload(schema, routine string, q url.Values, h http.Header, method string, body RPCPayload, prefs Preferences, cache *SchemaCache) (ReadQuery, error) {
	qualified, err := Qualified(schema, routine)
	if err != nil {
		return ReadQuery{}, err
	}
	args := &Args{}
	routineMeta, err := chooseRPCRoutine(cache, schema, routine, q, method, body)
	if err != nil {
		return ReadQuery{}, err
	}
	if embeddableRPCRoutine(cache, schema, routine, routineMeta) {
		query, err := BuildRPCWithCache(schema, routine, q, h, method, body, prefs, cache)
		if err != nil {
			return ReadQuery{}, err
		}
		if routineMeta != nil {
			query = query.WithRoutineRuntime(*routineMeta)
		}
		return query, nil
	}
	parts, rpcParamKeys, err := rpcCallParts(q, method, body, args, routineMeta)
	if err != nil {
		return ReadQuery{}, err
	}
	if routineMeta != nil && !routineMeta.ReturnsSet {
		sql := fmt.Sprintf("select coalesce(to_json(%s(%s)), 'null'::json)", qualified, strings.Join(parts, ","))
		if len(routineMeta.OutParams) == 1 && strings.TrimSpace(routineMeta.OutParams[0].Name) != "" {
			sql = fmt.Sprintf("select json_build_object(%s, %s(%s))::json", pgLiteral(routineMeta.OutParams[0].Name), qualified, strings.Join(parts, ","))
		}
		planSQL := BuildScalarRPCPlan(qualified, routine, parts)
		query := ReadQuery{
			SQL:      sql,
			PlanSQL:  planSQL,
			PlanArgs: append([]any(nil), args.Values...),
			Args:     append([]any(nil), args.Values...),
			Range:    RangeSpec{},
			Void:     routineReturnsVoid(*routineMeta),
		}
		return query.WithRoutineRuntime(*routineMeta), nil
	}
	callSQL := fmt.Sprintf("%s(%s)", qualified, strings.Join(parts, ","))
	sourceSQL := "select * from " + callSQL
	if routineMeta != nil && routineMeta.ReturnsSet && !routineReturnsCachedTable(cache, *routineMeta) && len(routineMeta.OutParams) == 0 && strings.TrimSpace(q.Get("select")) == "" {
		sourceSQL = fmt.Sprintf("select %s as %s", callSQL, mustIdent(routine))
		query, err := buildScalarSetRPCRead(sourceSQL, routine, q, h, method, prefs, args, rpcParamKeys)
		if err != nil {
			return ReadQuery{}, err
		}
		return query.WithRoutineRuntime(*routineMeta), nil
	}
	query, err := buildReadFromSource(sourceSQL, q, h, method, prefs, args, rpcParamKeys)
	if err != nil {
		return ReadQuery{}, err
	}
	if routineMeta != nil {
		query = query.WithRoutineRuntime(*routineMeta)
	}
	return query, nil
}

func BuildScalarRPCPlan(qualified, routine string, parts []string) string {
	alias := mustIdent(routine)
	return "SELECT null::bigint AS total_result_set, " +
		"1::bigint AS page_total, " +
		alias + "." + mustIdent("pgrst_scalar") + " AS body, " +
		"nullif(current_setting('response.headers', true), '') AS response_headers, " +
		"nullif(current_setting('response.status', true), '') AS response_status, " +
		"'' AS response_inserted " +
		"FROM " + qualified + "(" + strings.Join(parts, ",") + ") WITH ORDINALITY AS " + alias + "(" + mustIdent("pgrst_scalar") + ", ordinality), " +
		"(SELECT null AS " + mustIdent("pgrst_scalar") + ") AS _pgrst_scalar_disambiguate"
}

func buildScalarSetRPCRead(sourceSQL, routine string, q url.Values, h http.Header, method string, prefs Preferences, args *Args, rpcParamKeys map[string]bool) (ReadQuery, error) {
	where, err := WhereClause(q, args, rpcParamKeys)
	if err != nil {
		return ReadQuery{}, err
	}
	order, err := OrderClause(q.Get("order"))
	if err != nil {
		return ReadQuery{}, err
	}
	rng, err := ParseRange(q, h, method)
	if err != nil {
		return ReadQuery{}, err
	}
	pageSQL := fmt.Sprintf("select * from (%s) as _postgrest_source%s%s", sourceSQL, where, order)
	pageSQL = rng.Apply(pageSQL)
	valueSQL := "_postgrest_page." + mustIdent(routine)
	readSQL := "select coalesce(json_agg(" + valueSQL + "), '[]'::json) from (" + pageSQL + ") as _postgrest_page"
	planSQL := BuildReadPlan(pageSQL, "", prefs, rng, 0)
	var countSQL string
	var countArgs []any
	var countSourceSQL string
	var explainSQL string
	var explainArgs []any
	if prefs.Count != "" || method == http.MethodHead {
		countSourceSQL = fmt.Sprintf("select 1 from (%s) as _postgrest_source%s", sourceSQL, where)
		countSQL = "select count(*) from (" + countSourceSQL + ") as _postgrest_count"
		countArgs = append([]any(nil), args.Values...)
		explainSQL = BuildExplainCount(countSourceSQL)
		explainArgs = append([]any(nil), args.Values...)
		planSQL = BuildReadPlan(pageSQL, countSourceSQL, prefs, rng, 0)
	}
	return ReadQuery{
		SQL:          readSQL,
		PageSQL:      pageSQL,
		PlanSQL:      planSQL,
		PlanArgs:     append([]any(nil), args.Values...),
		PlanCountSQL: countSourceSQL,
		Args:         append([]any(nil), args.Values...),
		CountSQL:     countSQL,
		CountArgs:    countArgs,
		ExplainSQL:   explainSQL,
		ExplainArgs:  explainArgs,
		Range:        rng,
	}, nil
}

func (q ReadQuery) WithRoutineRuntime(routine Routine) ReadQuery {
	runtime := RuntimeForRoutine(&routine)
	q.FunctionSettings = runtime.FunctionSettings
	q.IsolationLevel = runtime.IsolationLevel
	return q
}

func RPCRoutineRuntime(cache *SchemaCache, schema, routine string, q url.Values, method string, body RPCPayload) (RoutineRuntime, error) {
	routineMeta, err := chooseRPCRoutine(cache, schema, routine, q, method, body)
	if err != nil {
		return RoutineRuntime{}, err
	}
	return RuntimeForRoutine(routineMeta), nil
}

func RuntimeForRoutine(routine *Routine) RoutineRuntime {
	if routine == nil {
		return RoutineRuntime{}
	}
	runtime := RoutineRuntime{IsolationLevel: routine.IsolationLevel}
	if len(routine.FunctionSettings) > 0 {
		runtime.FunctionSettings = map[string]string{}
		for key, value := range routine.FunctionSettings {
			runtime.FunctionSettings[key] = value
		}
	}
	return runtime
}

func embeddableRPCRoutine(cache *SchemaCache, schema, routine string, chosen *Routine) bool {
	if cache == nil {
		return false
	}
	if chosen != nil {
		return routineReturnsCachedTable(cache, *chosen)
	}
	found, ok := cache.FindRoutine(schema, routine)
	return ok && routineReturnsCachedTable(cache, found)
}

func routineReturnsCachedTable(cache *SchemaCache, routine Routine) bool {
	if routine.ReturnType == "" || routine.ReturnTypeSchema == "" {
		return false
	}
	_, _, ok := cache.RoutineReturnRelation(routine)
	return ok
}

func routineReturnsVoid(routine Routine) bool {
	return strings.EqualFold(strings.TrimSpace(routine.ReturnType), "void") &&
		(routine.ReturnTypeSchema == "" || strings.EqualFold(strings.TrimSpace(routine.ReturnTypeSchema), "pg_catalog"))
}

func BuildRPCCustomScalar(schema, routine string, q url.Values, method string, body RPCPayload, handler MediaHandler, cache *SchemaCache) (ReadQuery, error) {
	qualified, err := Qualified(schema, routine)
	if err != nil {
		return ReadQuery{}, err
	}
	args := &Args{}
	routineMeta, err := chooseRPCRoutine(cache, schema, routine, q, method, body)
	if err != nil {
		return ReadQuery{}, err
	}
	parts, _, err := rpcCallParts(q, method, body, args, routineMeta)
	if err != nil {
		return ReadQuery{}, err
	}
	sql := "select " + MediaHandlerOutputSQL(fmt.Sprintf("%s(%s)", qualified, strings.Join(parts, ",")), handler, true)
	if routineMeta != nil {
		return ReadQuery{SQL: sql, Args: args.Values, Range: RangeSpec{}}.WithRoutineRuntime(*routineMeta), nil
	}
	return ReadQuery{SQL: sql, Args: args.Values, Range: RangeSpec{}}, nil
}

func BuildRootSpec(schema, routine string, q url.Values, method string, body map[string]any) (ReadQuery, error) {
	qualified, err := Qualified(schema, routine)
	if err != nil {
		return ReadQuery{}, err
	}
	args := &Args{}
	parts, _, err := rpcCallParts(q, method, NamedRPCPayload(body), args, nil)
	if err != nil {
		return ReadQuery{}, err
	}
	sql := fmt.Sprintf("select coalesce(%s(%s)::json, 'null'::json)", qualified, strings.Join(parts, ","))
	return ReadQuery{SQL: sql, Args: args.Values, Range: RangeSpec{}}, nil
}

func rpcCallParts(q url.Values, method string, body RPCPayload, args *Args, routine *Routine) ([]string, map[string]bool, error) {
	rpcParamKeys := map[string]bool{}
	callArgs := map[string]any{}
	if method == http.MethodGet || method == http.MethodHead {
		for key, values := range q {
			if isReserved(key) || isLogicKey(key) || isEmbeddedLogicKey(key) || len(values) == 0 {
				continue
			}
			value, filterValues, hasArgument := rpcQueryArgumentValueAndFilters(key, values, routine)
			if !hasArgument {
				continue
			}
			if err := CheckIdent("rpc argument", key); err != nil {
				return nil, nil, err
			}
			callArgs[key] = value
			if len(filterValues) == 0 {
				rpcParamKeys[key] = true
			} else {
				q[key] = filterValues
			}
		}
	} else {
		if part, ok := rawRPCArgument(body, routine, args); ok {
			return []string{part}, rpcParamKeys, nil
		}
		for key, value := range body.Params {
			if err := CheckIdent("rpc argument", key); err != nil {
				return nil, nil, err
			}
			callArgs[key] = rpcBodyArgumentValue(key, value, routine)
		}
	}
	names := sortedKeysAny(callArgs)
	parts := make([]string, len(names))
	for i, name := range names {
		part, err := rpcArgumentSQL(name, args.Add(callArgs[name]), routine)
		if err != nil {
			return nil, nil, err
		}
		parts[i] = part
	}
	return parts, rpcParamKeys, nil
}

func rpcQueryArgumentValue(name string, values []string, routine *Routine) any {
	value, _, _ := rpcQueryArgumentValueAndFilters(name, values, routine)
	return value
}

func rpcQueryArgumentValueAndFilters(name string, values []string, routine *Routine) (any, []string, bool) {
	if len(values) == 0 {
		return "", nil, false
	}
	if rpcParamIsVariadic(routine, name) {
		return append([]string(nil), values...), nil, true
	}
	argValues := make([]string, 0, len(values))
	filterValues := make([]string, 0, len(values))
	for _, value := range values {
		if looksLikeFilter(value) {
			filterValues = append(filterValues, value)
			continue
		}
		argValues = append(argValues, value)
	}
	if len(argValues) == 0 {
		return "", nil, false
	}
	return argValues[len(argValues)-1], filterValues, true
}

func rpcBodyArgumentValue(name string, value any, routine *Routine) any {
	param, hasParam := rpcParamByName(routine, name)
	if rpcParamIsVariadic(routine, name) {
		return normalizeVariadicArgument(value)
	}
	if hasParam {
		return normalizeRPCParamValue(value, param.Type)
	}
	switch typed := value.(type) {
	case []string:
		if len(typed) == 0 {
			return ""
		}
		return typed[len(typed)-1]
	default:
		return value
	}
}

func normalizeRPCParamValue(value any, typ string) any {
	normalized := strings.ToLower(strings.TrimSpace(typ))
	normalized = strings.TrimPrefix(normalized, "pg_catalog.")
	if normalized == "json" || normalized == "jsonb" {
		raw, err := json.Marshal(value)
		if err == nil {
			return string(raw)
		}
		return fmt.Sprint(value)
	}
	if strings.HasSuffix(normalized, "[]") {
		switch typed := value.(type) {
		case []string:
			return postgresArrayLiteral(typed)
		case []any:
			out := make([]string, len(typed))
			for i, item := range typed {
				out[i] = fmt.Sprint(item)
			}
			return postgresArrayLiteral(out)
		}
	}
	return value
}

func postgresArrayLiteral(values []string) string {
	parts := make([]string, len(values))
	for i, value := range values {
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		parts[i] = `"` + escaped + `"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func normalizeVariadicArgument(value any) any {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []any:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = fmt.Sprint(item)
		}
		return out
	case string:
		if typed == "" {
			return []string{}
		}
		return []string{typed}
	default:
		return value
	}
}

func rpcArgumentSQL(name, placeholder string, routine *Routine) (string, error) {
	argName, err := Ident(name)
	if err != nil {
		return "", err
	}
	param, ok := rpcParamByName(routine, name)
	if !ok {
		return argName + " => " + placeholder, nil
	}
	if !param.Variadic {
		return argName + " => " + placeholder, nil
	}
	return "VARIADIC " + argName + " => " + placeholder + "::" + param.Type, nil
}

func rpcParamIsVariadic(routine *Routine, name string) bool {
	param, ok := rpcParamByName(routine, name)
	return ok && param.Variadic
}

func rpcParamByName(routine *Routine, name string) (RoutineParam, bool) {
	if routine == nil {
		return RoutineParam{}, false
	}
	for _, param := range routine.Params {
		if param.Name == name {
			return param, true
		}
	}
	return RoutineParam{}, false
}

func chooseRPCRoutine(cache *SchemaCache, schema, routine string, q url.Values, method string, body RPCPayload) (*Routine, error) {
	if cache == nil {
		return nil, nil
	}
	candidates := cache.FindRoutines(schema, routine)
	if len(candidates) == 0 {
		if method == http.MethodGet || method == http.MethodHead {
			keys, err := rpcQueryArgumentNames(q)
			if err != nil {
				return nil, err
			}
			return nil, routineNotFoundForSearch(cache, candidates, schema, routine, rpcNotFoundSearch{ParamNames: keys})
		}
		return nil, routineNotFoundForPayload(cache, candidates, schema, routine, body)
	}
	if method == http.MethodGet || method == http.MethodHead {
		keys, err := rpcQueryArgumentNames(q)
		if err != nil {
			return nil, err
		}
		if matches := namedRPCRoutineMatches(candidates, keys); len(matches) > 0 {
			return singleRPCRoutineMatch(profileRoutineMatches(cache, matches))
		}
		return nil, routineNotFoundForSearch(cache, candidates, schema, routine, rpcNotFoundSearch{ParamNames: keys})
	}
	if method != http.MethodPost {
		return nil, nil
	}
	if !body.HasRaw || body.MediaType == "application/json" {
		if matches := namedRPCRoutineMatches(candidates, sortedKeysAny(body.Params)); len(matches) > 0 {
			return singleRPCRoutineMatch(profileRoutineMatches(cache, matches))
		}
	}
	if body.HasRaw {
		if matches := rawRPCRoutineMatches(candidates, body.MediaType); len(matches) > 0 {
			return singleRPCRoutineMatch(profileRoutineMatches(cache, matches))
		}
		if body.MediaType != "application/json" {
			return nil, routineNotFoundForPayload(cache, candidates, schema, routine, body)
		}
	}
	return nil, routineNotFoundForPayload(cache, candidates, schema, routine, body)
}

func profileRoutineMatches(cache *SchemaCache, matches []Routine) []Routine {
	if cache != nil && cache.CompatProfile.IsV12() {
		return matches
	}
	return dedupeRoutineMatches(matches)
}

type rpcNotFoundSearch struct {
	ParamNames       []string
	RawUnnamedType   string
	JSONRawFallback  bool
	ForcePlainSuffix bool
}

func routineNotFoundForPayload(cache *SchemaCache, candidates []Routine, schema, routine string, body RPCPayload) error {
	if body.HasRaw {
		if body.MediaType == "application/json" {
			if cache != nil && cache.CompatProfile.IsV12() && hasSingleNamedJSONCandidate(candidates) {
				return &Error{
					Status:  http.StatusNotFound,
					Code:    "42883",
					Message: fmt.Sprintf("function %s.%s() does not exist", schema, routine),
					Hint:    "No function matches the given name and argument types. You might need to add explicit type casts.",
				}
			}
			return routineNotFoundForSearch(cache, candidates, schema, routine, rpcNotFoundSearch{
				ParamNames:      sortedKeysAny(body.Params),
				JSONRawFallback: true,
			})
		}
		if typ := mediaTypeUnnamedParamType(body.MediaType); typ != "" {
			return routineNotFoundForSearch(cache, candidates, schema, routine, rpcNotFoundSearch{
				RawUnnamedType:   typ,
				ForcePlainSuffix: true,
			})
		}
	}
	return routineNotFoundForSearch(cache, candidates, schema, routine, rpcNotFoundSearch{ParamNames: sortedKeysAny(body.Params)})
}

func mediaTypeUnnamedParamType(mediaType string) string {
	switch mediaType {
	case "text/plain":
		return "text"
	case "text/xml":
		return "xml"
	case "application/octet-stream":
		return "bytea"
	default:
		return ""
	}
}

func routineNotFoundForSearch(cache *SchemaCache, candidates []Routine, schema, routine string, search rpcNotFoundSearch) error {
	searched, suffix := routineSearchDescription(search)
	return RoutineNotFoundSearch(schema, routine, searched, suffix, routineSearchHint(cache, candidates, schema, routine, search))
}

func routineSearchDescription(search rpcNotFoundSearch) (searched string, suffix string) {
	if search.RawUnnamedType != "" {
		return "with a single unnamed " + search.RawUnnamedType + " parameter", ""
	}
	paramDesc := routineParamDescription(search.ParamNames)
	suffix = routineParamSuffix(search.ParamNames)
	if search.ForcePlainSuffix {
		suffix = ""
	}
	if search.JSONRawFallback {
		if len(search.ParamNames) == 0 {
			return "without parameters or with a single unnamed json/jsonb parameter", " without parameters"
		}
		return paramDesc + " or with a single unnamed json/jsonb parameter", suffix
	}
	return paramDesc, suffix
}

func routineParamDescription(names []string) string {
	switch len(names) {
	case 0:
		return "without parameters"
	case 1:
		return "with parameter " + names[0]
	default:
		return "with parameters " + strings.Join(names, ", ")
	}
}

func routineParamSuffix(names []string) string {
	if len(names) == 0 {
		return " without parameters"
	}
	return "(" + strings.Join(names, ", ") + ")"
}

func routineSearchHint(cache *SchemaCache, candidates []Routine, schema, routine string, search rpcNotFoundSearch) any {
	if search.RawUnnamedType != "" {
		return nil
	}
	if search.JSONRawFallback && hasSingleNamedJSONCandidate(candidates) {
		return nil
	}
	if hint := sameNameRoutineHint(candidates, schema, search.ParamNames); hint != "" {
		return hint
	}
	if hint := similarRoutineNameHint(cache, schema, routine); hint != "" {
		return hint
	}
	return nil
}

func hasSingleNamedJSONCandidate(candidates []Routine) bool {
	for _, candidate := range candidates {
		params := routineInputParams(candidate)
		if len(params) != 1 {
			continue
		}
		param := params[0]
		if param.Name == "" {
			continue
		}
		if isJSONTypeName(param.Type) {
			return true
		}
	}
	return false
}

func sameNameRoutineHint(candidates []Routine, schema string, names []string) string {
	if len(names) == 0 {
		return ""
	}
	bestScore := -1
	bestSig := ""
	for _, candidate := range candidates {
		paramNames := routineInputParamNames(candidate)
		if len(names) == 1 && names[0] == "{}" && len(paramNames) == 0 {
			return "Perhaps you meant to call the function " + routineHintSignature(schema, candidate.Name, paramNames)
		}
		score := routineParamHintScore(names, paramNames)
		if len(candidates) == 1 && score <= 1 {
			continue
		}
		if score > bestScore || (score == bestScore && bestSig != "" && routineHintSignature(schema, candidate.Name, paramNames) < bestSig) {
			bestScore = score
			bestSig = routineHintSignature(schema, candidate.Name, paramNames)
		}
	}
	if bestScore <= 0 && len(names) > 0 {
		return ""
	}
	if bestSig == "" {
		return ""
	}
	return "Perhaps you meant to call the function " + bestSig
}

func similarRoutineNameHint(cache *SchemaCache, schema, name string) string {
	if cache == nil {
		return ""
	}
	bestName := ""
	bestScore := 0.0
	for _, routine := range cache.Routines {
		if routine.Schema != schema || routine.Name == name {
			continue
		}
		score := routineNameSimilarity(name, routine.Name)
		if score > bestScore || (score == bestScore && routine.Name < bestName) {
			bestScore = score
			bestName = routine.Name
		}
	}
	if bestScore < 0.75 || bestName == "" {
		return ""
	}
	return "Perhaps you meant to call the function " + schema + "." + bestName
}

func routineNameSimilarity(name, candidate string) float64 {
	score := identifierSimilarity(strings.ToLower(name), strings.ToLower(candidate))
	if suffixScore, ok := functionSuffixCompatibilityScore(name, candidate); ok && score < suffixScore {
		score = suffixScore
	}
	return score
}

func functionSuffixCompatibilityScore(name, candidate string) (float64, bool) {
	_, nameSuffix, nameOK := trimFunctionishSuffix(name)
	_, candidateSuffix, candidateOK := trimFunctionishSuffix(candidate)
	if !nameOK || !candidateOK {
		return 0, false
	}
	if candidateSuffix == "function" && nameSuffix == "func" {
		return 0.76, true
	}
	return 0.75, true
}

func trimFunctionishSuffix(name string) (string, string, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.HasSuffix(lower, "function"):
		return strings.TrimSuffix(lower, "function"), "function", true
	case strings.HasSuffix(lower, "func"):
		return strings.TrimSuffix(lower, "func"), "func", true
	default:
		return lower, "", false
	}
}

func routineParamHintScore(want, got []string) int {
	score := -absInt(len(want) - len(got))
	for _, name := range want {
		for _, candidate := range got {
			if name == candidate {
				score += 4
				continue
			}
			if identifierSimilarity(name, candidate) >= 0.75 {
				score += 2
			}
		}
	}
	if len(got) > 0 {
		score++
	}
	return score
}

func routineInputParamNames(routine Routine) []string {
	names := make([]string, 0, len(routine.Params))
	for _, param := range routine.Params {
		if strings.TrimSpace(param.Name) == "" {
			continue
		}
		names = append(names, param.Name)
	}
	return names
}

func routineInputParams(routine Routine) []RoutineParam {
	return routine.Params
}

func isJSONTypeName(typ string) bool {
	normalized := normalizeRPCParamType(typ)
	return normalized == "json" || normalized == "jsonb"
}

func routineHintSignature(schema, name string, params []string) string {
	if len(params) == 0 {
		return schema + "." + name + "()"
	}
	return schema + "." + name + "(" + strings.Join(params, ", ") + ")"
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func rpcQueryArgumentNames(q url.Values) ([]string, error) {
	var names []string
	for key, values := range q {
		if isReserved(key) || isLogicKey(key) || isEmbeddedLogicKey(key) || len(values) == 0 {
			continue
		}
		if looksLikeFilter(values[0]) {
			continue
		}
		if err := CheckIdent("rpc argument", key); err != nil {
			return nil, err
		}
		names = append(names, key)
	}
	sort.Strings(names)
	return names, nil
}

func namedRPCRoutineMatches(candidates []Routine, keys []string) []Routine {
	var matches []Routine
	for _, candidate := range candidates {
		if routineParamsMatchKeys(candidate.Params, keys) {
			matches = append(matches, candidate)
		}
	}
	return matches
}

func routineParamsMatchKeys(params []RoutineParam, keys []string) bool {
	paramByName := map[string]RoutineParam{}
	for _, param := range params {
		name := strings.TrimSpace(param.Name)
		if name == "" {
			return false
		}
		paramByName[name] = param
	}
	for _, param := range params {
		name := strings.TrimSpace(param.Name)
		if param.Required && !containsString(keys, name) {
			return false
		}
	}
	for _, key := range keys {
		if _, ok := paramByName[key]; !ok {
			return false
		}
	}
	return true
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func rawRPCRoutineMatches(candidates []Routine, mediaType string) []Routine {
	var matches []Routine
	for _, candidate := range candidates {
		if rawRPCParamCast(mediaType, candidate.Params) != "" {
			matches = append(matches, candidate)
		}
	}
	return matches
}

func singleRPCRoutineMatch(matches []Routine) (*Routine, error) {
	if len(matches) == 1 {
		return &matches[0], nil
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return routineOpenAPILess(matches[i], matches[j])
	})
	names := make([]string, len(matches))
	for i, match := range matches {
		names[i] = rpcSignature(match)
	}
	return nil, AmbiguousRPC(names)
}

func dedupeRoutineMatches(matches []Routine) []Routine {
	if len(matches) < 2 {
		return matches
	}
	out := make([]Routine, 0, len(matches))
	seen := map[string]bool{}
	for _, match := range matches {
		key := routineIdentityKey(match)
		if key != "" && seen[key] {
			continue
		}
		if key != "" {
			seen[key] = true
		}
		out = append(out, match)
	}
	return out
}

func routineIdentityKey(r Routine) string {
	if r.OID == 0 {
		return ""
	}
	return fmt.Sprintf("%d|%s|%s|%s|%s", r.OID, r.Schema, r.Name, r.ReturnType, rpcSignature(r))
}

func rpcSignature(r Routine) string {
	parts := make([]string, len(r.Params))
	for i, param := range r.Params {
		name := strings.TrimSpace(param.Name)
		if name == "" {
			parts[i] = " => " + param.Type
			continue
		}
		parts[i] = name + " => " + param.Type
	}
	return r.Schema + "." + r.Name + "(" + strings.Join(parts, ", ") + ")"
}

func rawRPCArgument(body RPCPayload, routine *Routine, args *Args) (string, bool) {
	if routine == nil || !body.HasRaw {
		return "", false
	}
	cast := rawRPCParamCast(body.MediaType, routine.Params)
	if cast == "" {
		return "", false
	}
	var value any
	switch cast {
	case "bytea":
		value = append([]byte(nil), body.Raw...)
	default:
		value = string(body.Raw)
	}
	return args.Add(value) + "::" + cast, true
}

func rawRPCParamCast(mediaType string, params []RoutineParam) string {
	if len(params) != 1 || strings.TrimSpace(params[0].Name) != "" {
		return ""
	}
	typ := normalizeRPCParamType(params[0].Type)
	switch mediaType {
	case "application/json":
		if typ == "json" || typ == "jsonb" {
			return typ
		}
	case "text/plain":
		if typ == "text" {
			return "text"
		}
	case "text/xml":
		if typ == "xml" {
			return "xml"
		}
	case "application/octet-stream":
		if typ == "bytea" {
			return "bytea"
		}
	}
	return ""
}

func normalizeRPCParamType(typ string) string {
	typ = strings.ToLower(strings.TrimSpace(typ))
	typ = strings.TrimPrefix(typ, "pg_catalog.")
	switch typ {
	case "json", "jsonb", "text", "xml", "bytea":
		return typ
	default:
		return ""
	}
}

func isEmbeddedLogicKey(key string) bool {
	return strings.HasSuffix(key, ".or") ||
		strings.HasSuffix(key, ".and") ||
		strings.HasSuffix(key, ".not.or") ||
		strings.HasSuffix(key, ".not.and")
}

func BuildOpenAPI(schema string) (ReadQuery, error) {
	if err := CheckSchemaIdent("schema", schema); err != nil {
		return ReadQuery{}, err
	}
	sql := `
with exposed_tables as (
  select table_name
  from information_schema.tables
  where table_schema = $1 and table_type in ('BASE TABLE','VIEW','FOREIGN','LOCAL TEMPORARY')
  order by table_name
)
select jsonb_build_object(
  'openapi', '3.0.0',
  'info', jsonb_build_object('title', 'shared-rest', 'version', '1.0.0'),
  'paths', coalesce(jsonb_object_agg('/' || table_name, jsonb_build_object(
    'get', jsonb_build_object('summary', 'Read ' || table_name),
    'post', jsonb_build_object('summary', 'Insert into ' || table_name),
    'patch', jsonb_build_object('summary', 'Update ' || table_name),
    'delete', jsonb_build_object('summary', 'Delete from ' || table_name)
  )), '{}'::jsonb)
)::json
from exposed_tables`
	return ReadQuery{SQL: sql, Args: []any{schema}}, nil
}

func SelectList(q url.Values) (string, []string, bool, error) {
	return SelectListWithResolver(q, nil)
}

func SelectListWithResolver(q url.Values, resolver filterFieldResolver) (string, []string, bool, error) {
	raw := strings.TrimSpace(q.Get("select"))
	if raw == "" || raw == "*" {
		if sql, ok, err := selectStarSQLWithResolver("", resolver); err != nil {
			return "", nil, false, err
		} else if ok {
			return sql, nil, false, nil
		}
		return "*", nil, false, nil
	}
	parts := splitTopLevel(raw, ',')
	if len(parts) == 0 {
		return "", nil, false, BadRequestf("empty select")
	}
	out := make([]string, 0, len(parts))
	var groupBy []string
	hasAgg := false
	for _, part := range parts {
		node, ok, err := parseSelectFieldNode(part)
		if err != nil {
			return "", nil, false, err
		}
		if !ok {
			node, err := parseSelectNode(part)
			if err != nil {
				return "", nil, false, err
			}
			if node.Embed {
				return "", nil, false, NotEmbedded(node.outputName())
			}
			return "", nil, false, BadRequestf("bad select item %q", part)
		}
		sql, groupSQL, agg, err := selectColumnSQLWithResolver("", node, resolver)
		if err != nil {
			return "", nil, false, err
		}
		out = append(out, sql)
		if groupSQL != "" {
			groupBy = append(groupBy, groupSQL)
		}
		hasAgg = hasAgg || agg
	}
	if !hasAgg {
		groupBy = nil
	}
	return strings.Join(out, ","), groupBy, hasAgg, nil
}

func OrderClause(raw string) (string, error) {
	return OrderClauseWithResolver(raw, nil)
}

func OrderClauseWithResolver(raw string, resolver filterFieldResolver) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	parts := splitTopLevel(raw, ',')
	terms := make([]string, 0, len(parts))
	for _, part := range parts {
		segments := splitTopLevel(part, '.')
		if len(segments) == 0 {
			return "", BadRequestf("bad order term %q", part)
		}
		col, err := fieldSQLWithResolver("", segments[0], resolver)
		if err != nil {
			return "", err
		}
		dir := "asc"
		nulls := ""
		for _, segment := range segments[1:] {
			switch strings.ToLower(segment) {
			case "asc", "desc":
				dir = strings.ToLower(segment)
			case "nullsfirst":
				nulls = " nulls first"
			case "nullslast":
				nulls = " nulls last"
			default:
				return "", badOrderParse(raw, segment)
			}
		}
		terms = append(terms, col+" "+dir+nulls)
	}
	if len(terms) == 0 {
		return "", nil
	}
	return " order by " + strings.Join(terms, ","), nil
}

func badOrderParse(raw, segment string) error {
	lower := strings.ToLower(segment)
	offset := 0
	switch {
	case strings.HasPrefix(lower, "nullslast"):
		offset = len("nullslast")
	case strings.HasPrefix(lower, "nullsfirst"):
		offset = len("nullsfirst")
	case strings.HasPrefix(lower, "asc"):
		offset = len("asc")
	case strings.HasPrefix(lower, "desc"):
		offset = len("desc")
	}
	segmentStart := strings.Index(raw, segment)
	column := len(raw) + 1
	unexpected := "end of input"
	if segmentStart >= 0 {
		idx := segmentStart + offset
		if idx >= 0 && idx < len(raw) {
			column = idx + 1
			unexpected = fmt.Sprintf("'%s'", raw[idx:idx+1])
		}
	}
	return ParseError(
		fmt.Sprintf("%q (line 1, column %d)", "failed to parse order ("+raw+")", column),
		"unexpected "+unexpected+` expecting "," or end of input`,
	)
}

func fieldSQLWithResolver(alias, raw string, resolver filterFieldResolver) (string, error) {
	col, _, err := fieldSQLInfoWithResolver(alias, raw, resolver)
	return col, err
}

func mutationColumns(rows []map[string]any, q url.Values, prefs Preferences) ([]string, error) {
	if raw := strings.TrimSpace(q.Get("columns")); raw != "" {
		return ColumnsParam(raw)
	}
	keys := sortedKeys(rows[0])
	if len(keys) == 0 {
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

func conflictClause(insertKeys []string, raw string, prefs Preferences) (string, error) {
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
		target = " (" + strings.Join(idents, ",") + ")"
	}
	switch prefs.Resolution {
	case "ignore-duplicates":
		return " on conflict" + target + " do nothing", nil
	case "merge-duplicates":
		if len(conflictCols) == 0 {
			return "", BadRequestf("Prefer: resolution=merge-duplicates requires on_conflict")
		}
		conflicts := map[string]bool{}
		for _, col := range conflictCols {
			conflicts[col] = true
		}
		var sets []string
		for _, key := range insertKeys {
			if conflicts[key] {
				continue
			}
			col, _ := Ident(key)
			sets = append(sets, col+" = excluded."+col)
		}
		if len(sets) == 0 {
			col, _ := Ident(conflictCols[0])
			return " on conflict" + target + " do update set " + col + " = excluded." + col + " WHERE " + pgrstInsertedConfig(false), nil
		}
		return " on conflict" + target + " do update set " + strings.Join(sets, ",") + " WHERE " + pgrstInsertedConfig(false), nil
	default:
		return "", BadRequestf("unsupported resolution %q", prefs.Resolution)
	}
}

func identifiers(values []string) ([]string, error) {
	out := make([]string, len(values))
	for i, value := range values {
		ident, err := Ident(value)
		if err != nil {
			return nil, err
		}
		out[i] = ident
	}
	return out, nil
}

func sortedKeys(row map[string]any) []string {
	keys := make([]string, 0, len(row))
	for key := range row {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeysAny(row map[string]any) []string {
	return sortedKeys(row)
}

func looksLikeFilter(raw string) bool {
	if strings.HasPrefix(raw, "not.") {
		raw = strings.TrimPrefix(raw, "not.")
	}
	op, _, ok := strings.Cut(raw, ".")
	if !ok {
		return false
	}
	if strings.HasPrefix(op, "fts") || strings.HasPrefix(op, "plfts") || strings.HasPrefix(op, "phfts") || strings.HasPrefix(op, "wfts") {
		return true
	}
	switch op {
	case "eq", "neq", "gt", "gte", "lt", "lte", "like", "ilike", "match", "imatch", "cs", "cd", "ov", "sl", "sr", "nxl", "nxr", "adj", "is", "in", "isdistinct":
		return true
	default:
		return strings.HasPrefix(op, "eq(") ||
			strings.HasPrefix(op, "gt(") ||
			strings.HasPrefix(op, "gte(") ||
			strings.HasPrefix(op, "lt(") ||
			strings.HasPrefix(op, "lte(") ||
			strings.HasPrefix(op, "like(") ||
			strings.HasPrefix(op, "ilike(") ||
			strings.HasPrefix(op, "match(") ||
			strings.HasPrefix(op, "imatch(")
	}
}
