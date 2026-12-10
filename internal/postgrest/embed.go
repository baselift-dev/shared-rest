package postgrest

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type SelectNode struct {
	Name     string
	Alias    string
	Hint     string
	JoinType string
	Spread   bool
	Embed    bool
	Path     []JSONPathOp
	Cast     string
	Agg      string
	AggCast  string
	Children []SelectNode
}

func BuildReadWithCache(schema, relation string, q url.Values, h http.Header, method string, prefs Preferences, cache *SchemaCache) (ReadQuery, error) {
	return BuildReadWithCacheMaxRows(schema, relation, q, h, method, prefs, cache, 0)
}

func BuildReadWithCacheMaxRows(schema, relation string, q url.Values, h http.Header, method string, prefs Preferences, cache *SchemaCache, maxRows int64) (ReadQuery, error) {
	qualified, err := Qualified(schema, relation)
	if err != nil {
		return ReadQuery{}, err
	}
	sourceSQL := "select * from " + qualified
	return buildReadWithCacheFrom(schema, relation, sourceSQL, qualified+" as _root", q, h, method, prefs, cache, nil, nil, maxRows)
}

func BuildRPCWithCache(schema, routine string, q url.Values, h http.Header, method string, body RPCPayload, prefs Preferences, cache *SchemaCache) (ReadQuery, error) {
	return BuildRPCWithCacheMaxRows(schema, routine, q, h, method, body, prefs, cache, 0)
}

func BuildRPCWithCacheMaxRows(schema, routine string, q url.Values, h http.Header, method string, body RPCPayload, prefs Preferences, cache *SchemaCache, maxRows int64) (ReadQuery, error) {
	routineMeta, ok := cache.FindRoutine(schema, routine)
	if !ok {
		return ReadQuery{}, BadRequestf("routine %s does not return an embeddable set", routine)
	}
	chosen, err := chooseRPCRoutine(cache, schema, routine, q, method, body)
	if err != nil {
		return ReadQuery{}, err
	}
	if chosen != nil {
		routineMeta = *chosen
	}
	relationSchema, relation, ok := cache.RoutineReturnRelation(routineMeta)
	if !ok {
		return ReadQuery{}, BadRequestf("routine %s does not return an embeddable set", routine)
	}
	qualified, err := Qualified(schema, routine)
	if err != nil {
		return ReadQuery{}, err
	}
	args := &Args{}
	parts, rpcParamKeys, err := rpcCallParts(q, method, body, args, &routineMeta)
	if err != nil {
		return ReadQuery{}, err
	}
	if cache.CompatProfile.IsV12() {
		if err := validateV12RPCSelectedFilters(q, relation, rpcParamKeys); err != nil {
			return ReadQuery{}, err
		}
	}
	sourceSQL := rpcRelationSourceSQL(qualified, parts, routineMeta, relationSchema, relation)
	query, err := buildReadWithCacheFrom(relationSchema, relation, sourceSQL, "("+sourceSQL+") as _root", q, h, method, prefs, cache, args, rpcParamKeys, maxRows)
	if err != nil {
		return ReadQuery{}, err
	}
	planPageSQL := rpcPlanSQLFromSource(query.PageSQL, sourceSQL)
	planCountSQL := rpcPlanSQLFromSource(query.PlanCountSQL, sourceSQL)
	if planPageSQL != query.PageSQL {
		query.PlanSQL = BuildReadPlanFromSource(sourceSQL, planPageSQL, planCountSQL, prefs, query.Range, maxRows)
		query.PlanCountSQL = planCountSQL
	}
	query.SingleRow = !routineMeta.ReturnsSet
	if routineMeta.ReturnsSet && strings.TrimSpace(q.Get("select")) == "" {
		query.RecordAggregate = true
		query.SQL = readAggregateSQL(query.PageSQL, true)
	}
	return query.WithRoutineRuntime(routineMeta), nil
}

func rpcPlanSQLFromSource(sql, sourceSQL string) string {
	if sql == "" {
		return ""
	}
	for _, alias := range []string{"_root", "_postgrest_source"} {
		from := "from (" + sourceSQL + ") as " + alias
		to := "from pgrst_source as " + alias
		if replaced := strings.Replace(sql, from, to, 1); replaced != sql {
			return replaced
		}
	}
	return sql
}

func rpcRelationSourceSQL(qualified string, parts []string, routine Routine, relationSchema, relation string) string {
	call := fmt.Sprintf("%s(%s)", qualified, strings.Join(parts, ","))
	if routine.ReturnsSet {
		return "select * from " + call
	}
	if relationSchema != routine.ReturnTypeSchema || relation != routine.ReturnType {
		call = "(" + call + ")::" + CatalogQualified(relationSchema, relation)
	}
	return "select (" + call + ").*"
}

func validateV12RPCSelectedFilters(q url.Values, relation string, rpcParamKeys map[string]bool) error {
	rawSelect := strings.TrimSpace(q.Get("select"))
	if rawSelect == "" {
		return nil
	}
	items, err := ParseSelectTree(rawSelect)
	if err != nil {
		return err
	}
	selected := map[string]bool{}
	for _, item := range items {
		if item.Embed {
			return nil
		}
		if item.Name == "*" {
			return nil
		}
		selected[item.Name] = true
	}
	for key, values := range q {
		if isReserved(key) || rpcParamKeys[key] || isEmbeddedLogicKey(key) || strings.Contains(key, ".") {
			continue
		}
		if isLogicKey(key) {
			for _, value := range values {
				for _, field := range logicFilterFields(key + strings.TrimSpace(value)) {
					field = baseFilterField(field)
					if !selected[field] {
						return ColumnNotFound(relation, field)
					}
				}
			}
			continue
		}
		field := baseFilterField(key)
		if !selected[field] {
			return ColumnNotFound(relation, field)
		}
	}
	return nil
}

func logicFilterFields(raw string) []string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "not.")
	for _, op := range []string{"and", "or"} {
		if rest, ok := logicCallRest(raw, op); ok {
			var fields []string
			for _, part := range splitTopLevelPreserveEmpty(trimParens(rest), ',') {
				fields = append(fields, logicFilterFields(part)...)
			}
			return fields
		}
	}
	field, _, ok := splitLogicFilter(raw)
	if !ok {
		return nil
	}
	return []string{field}
}

func baseFilterField(raw string) string {
	expr, err := ParseFieldExpr(raw)
	if err == nil && expr.Name != "" {
		return expr.Name
	}
	return raw
}

func buildReadWithCacheFrom(schema, relation, sourceSQL, fromClause string, q url.Values, h http.Header, method string, prefs Preferences, cache *SchemaCache, seedArgs *Args, rpcParamKeys map[string]bool, maxRows int64) (ReadQuery, error) {
	items, err := ParseSelectTree(q.Get("select"))
	if err != nil {
		return ReadQuery{}, err
	}
	if cache == nil {
		return ReadQuery{}, BadRequestf("schema cache is required for relation planning")
	}
	if _, ok := cache.Table(schema, relation); !ok {
		return ReadQuery{}, cache.TableNotFound(schema, relation)
	}
	if err := validateEmbeddedReferences(q, items); err != nil {
		return ReadQuery{}, err
	}
	args := seedArgs
	if args == nil {
		args = &Args{}
	}
	countSeedArgs := cloneArgs(args)
	if !hasEmbeds(items) {
		rootResolver := tableFilterResolverForAlias(cache, schema, relation, "_postgrest_source")
		if err := validateNoEmbedRootColumns(relation, q, items, rootResolver, rpcParamKeys); err != nil {
			return ReadQuery{}, err
		}
		return buildReadFromSourceWithResolver(sourceSQL, q, h, method, prefs, args, rpcParamKeys, rootResolver)
	}
	rootResolver := embedFilterResolver(cache, schema, relation, items, 0)
	rng, err := ParseRange(q, h, method)
	if err != nil {
		return ReadQuery{}, err
	}
	rootAlias := "_root"
	rootSkip, err := embedNullFilterSkipKeys(q, "", items, rootResolver)
	if err != nil {
		return ReadQuery{}, err
	}
	rootWhere, err := WhereClauseForAliasSkippingWithResolver(q, args, rootAlias, "", rpcParamKeys, rootSkip, rootResolver)
	if err != nil {
		return ReadQuery{}, err
	}
	rootOrder, err := OrderClauseForAliasWithRelated(cache, schema, relation, rootAlias, items, q.Get("order"), 0)
	if err != nil {
		return ReadQuery{}, err
	}
	rootOrder = appendRootOrderTieBreakers(cache, schema, relation, rootAlias, items, q.Get("order"), rootOrder)
	selects, joins, groupBy, hasAgg, embedWhere, err := buildEmbeddedSelects(cache, schema, relation, rootAlias, items, q, args, 0, "", maxRows)
	if err != nil {
		return ReadQuery{}, err
	}
	rootWhere = appendWhere(rootWhere, embedWhere)
	if len(selects) == 0 {
		if starSQL, ok, err := selectStarSQLWithResolver(rootAlias, tableFilterResolverForAlias(cache, schema, relation, rootAlias)); err != nil {
			return ReadQuery{}, err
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
	pageSQL := fmt.Sprintf("select %s from %s%s%s%s",
		strings.Join(selects, ","),
		fromClause,
		joins,
		rootWhere,
		groupSQL+rootOrder,
	)
	pageSQL = rng.Apply(pageSQL)
	readSQL := readAggregateSQL(pageSQL, false)
	planSQL := BuildReadPlan(pageSQL, "", prefs, rng, 0)
	var countSQL string
	var explainSQL string
	var countSourceSQL string
	var countArgs []any
	if prefs.Count != "" || method == http.MethodHead {
		countBuilderArgs := cloneArgs(countSeedArgs)
		existsSQL, countConds, err := buildEmbeddedCountExists(cache, schema, relation, rootAlias, items, q, countBuilderArgs, 0, "")
		if err != nil {
			return ReadQuery{}, err
		}
		countResolver := embedCountFilterResolver(cache, schema, relation, existsSQL)
		countSkip, err := embedNullFilterSkipKeys(q, "", items, countResolver)
		if err != nil {
			return ReadQuery{}, err
		}
		countWhere, err := WhereClauseForAliasSkippingWithResolver(q, countBuilderArgs, rootAlias, "", rpcParamKeys, countSkip, countResolver)
		if err != nil {
			return ReadQuery{}, err
		}
		countWhere = appendWhere(countWhere, countConds)
		countSourceSQL = fmt.Sprintf("select 1 from %s%s%s", fromClause, countWhere, groupSQL)
		countArgs = append([]any(nil), countBuilderArgs.Values...)
		countSQL = "select count(*) from (" + countSourceSQL + ") as _postgrest_count"
		explainSQL = BuildExplainCount(countSourceSQL)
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
		ExplainArgs:  countArgs,
		Range:        rng,
	}, nil
}

func validateNoEmbedRootColumns(relation string, q url.Values, items []SelectNode, resolver filterFieldResolver, rpcParamKeys map[string]bool) error {
	for _, item := range items {
		if item.Embed || item.Name == "*" {
			continue
		}
		if !rootFieldExists(item.Name, resolver) {
			return ColumnNotFound(relation, item.Name)
		}
	}
	for key, values := range q {
		if isReserved(key) || isLogicKey(key) || strings.Contains(key, ".") || rpcParamKeys[key] {
			continue
		}
		expr, err := ParseFieldExpr(key)
		if err != nil {
			continue
		}
		for _, value := range values {
			if _, err := filterClauseWithInfo(`"__pgrst_column_check"`, value, &Args{}, filterFieldInfo{}); err != nil {
				return err
			}
		}
		if !rootFieldExists(expr.Name, resolver) {
			return ColumnNotFound(relation, expr.Name)
		}
	}
	return nil
}

func rootFieldExists(field string, resolver filterFieldResolver) bool {
	return resolveFilterField(resolver, field).HasColumn
}

func SelectHasEmbeds(raw string) bool {
	items, err := ParseSelectTree(raw)
	return err == nil && hasEmbeds(items)
}

func RejectAggregatesIfDisabled(raw string, enabled bool) error {
	if enabled {
		return nil
	}
	items, err := ParseSelectTree(raw)
	if err != nil {
		return err
	}
	if selectNodesHaveAggregate(items) {
		return AggregatesNotAllowed()
	}
	return nil
}

type embedRefNode struct {
	children map[string]*embedRefNode
}

func validateEmbeddedReferences(q url.Values, items []SelectNode) error {
	root := buildEmbedRefTree(items)
	for key, values := range q {
		switch key {
		case "select", "columns", "on_conflict", "limit", "offset":
			continue
		case "order":
			for _, value := range values {
				if err := validateRelatedOrderReferences(value, root); err != nil {
					return err
				}
			}
			continue
		}
		if isLogicKey(key) {
			continue
		}
		if path, ok := strings.CutSuffix(key, ".order"); ok {
			node, missing := lookupEmbedRefPath(root, path)
			if missing != "" {
				return NotEmbedded(missing)
			}
			for _, value := range values {
				if err := validateRelatedOrderReferences(value, node); err != nil {
					return err
				}
			}
			continue
		}
		skipKey := false
		for _, suffix := range []string{".limit", ".offset"} {
			if path, ok := strings.CutSuffix(key, suffix); ok {
				if _, missing := lookupEmbedRefPath(root, path); missing != "" {
					return NotEmbedded(missing)
				}
				skipKey = true
				break
			}
		}
		if skipKey {
			continue
		}
		if strings.Contains(key, ".") {
			if missing := missingEmbeddedFilterRef(root, key); missing != "" {
				return NotEmbedded(missing)
			}
		}
	}
	return nil
}

func buildEmbedRefTree(items []SelectNode) *embedRefNode {
	root := &embedRefNode{children: map[string]*embedRefNode{}}
	collectEmbedRefs(root, items)
	return root
}

func collectEmbedRefs(parent *embedRefNode, items []SelectNode) {
	for _, item := range items {
		if !item.Embed {
			continue
		}
		name := item.outputName()
		child := parent.children[name]
		if child == nil {
			child = &embedRefNode{children: map[string]*embedRefNode{}}
			parent.children[name] = child
		}
		collectEmbedRefs(child, item.Children)
	}
}

func lookupEmbedRefPath(root *embedRefNode, path string) (*embedRefNode, string) {
	node := root
	for _, segment := range strings.Split(path, ".") {
		if segment == "" {
			return nil, segment
		}
		child := node.children[segment]
		if child == nil {
			return nil, segment
		}
		node = child
	}
	return node, ""
}

func missingEmbeddedFilterRef(root *embedRefNode, key string) string {
	segments := strings.Split(key, ".")
	node := root
	matched := false
	for i, segment := range segments {
		if i == len(segments)-1 {
			return ""
		}
		child := node.children[segment]
		if child == nil {
			remainder := strings.Join(segments[i:], ".")
			if matched && isLogicKey(remainder) {
				return ""
			}
			return segment
		}
		matched = true
		node = child
	}
	return ""
}

func validateRelatedOrderReferences(raw string, root *embedRefNode) error {
	for _, term := range splitTopLevel(raw, ',') {
		resource, ok := relatedOrderResource(term)
		if !ok {
			continue
		}
		if _, missing := lookupEmbedRefPath(root, resource); missing != "" {
			return NotEmbedded(missing)
		}
	}
	return nil
}

func relatedOrderResource(term string) (string, bool) {
	term = strings.TrimSpace(term)
	open := strings.Index(term, "(")
	if open <= 0 {
		return "", false
	}
	resource := strings.TrimSpace(term[:open])
	if strings.Contains(resource, ".") {
		return "", false
	}
	if err := CheckIdent("embedded resource", resource); err != nil {
		return "", false
	}
	return resource, true
}

func ParseSelectTree(raw string) ([]SelectNode, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "*" {
		return []SelectNode{{Name: "*"}}, nil
	}
	parts := splitTopLevel(raw, ',')
	nodes := make([]SelectNode, 0, len(parts))
	for _, part := range parts {
		node, err := parseSelectNode(part)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func parseSelectNode(raw string) (SelectNode, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return SelectNode{}, BadRequestf("empty select item")
	}
	if node, ok, err := parseSelectFieldNode(raw); ok || err != nil {
		return node, err
	}
	open := strings.Index(raw, "(")
	if open < 0 {
		return SelectNode{}, BadRequestf("bad select item %q", raw)
	}
	end := open + matchingLogicCallEnd(raw[open:])
	if end < open {
		return SelectNode{}, BadRequestf("bad embedded select %q", raw)
	}
	trailing := strings.TrimSpace(raw[end+1:])
	if strings.Trim(trailing, ")'") != "" {
		return SelectNode{}, BadRequestf("bad embedded select %q", raw)
	}
	head := strings.TrimSpace(raw[:open])
	childrenRaw := strings.TrimSpace(raw[open+1 : end])
	spread := strings.HasPrefix(head, "...")
	head = strings.TrimPrefix(head, "...")
	alias, token, _ := splitAliasSmart(head)
	if spread && alias != "" {
		return SelectNode{}, BadRequestf("spread relationship %q cannot be aliased", raw)
	}
	name, hint, joinType := parseEmbedToken(token)
	if name == "" {
		return SelectNode{}, BadRequestf("bad embedded select %q", raw)
	}
	if err := CheckIdent("embedded resource", name); err != nil {
		return SelectNode{}, err
	}
	if alias != "" {
		if err := CheckIdent("embedded alias", alias); err != nil {
			return SelectNode{}, err
		}
	}
	var children []SelectNode
	if childrenRaw != "" {
		var err error
		children, err = ParseSelectTree(childrenRaw)
		if err != nil {
			return SelectNode{}, err
		}
	}
	return SelectNode{Name: name, Alias: alias, Hint: hint, JoinType: joinType, Spread: spread, Embed: true, Children: children}, nil
}

func parseSelectFieldNode(raw string) (SelectNode, bool, error) {
	if selectLooksLikeEmbed(raw) {
		return SelectNode{}, false, nil
	}
	alias, field, _ := splitAliasSmart(raw)
	if alias != "" {
		if err := CheckIdent("select alias", alias); err != nil {
			return SelectNode{}, true, err
		}
	}
	aggCast := ""
	if idx := strings.LastIndex(field, ")::"); idx >= 0 && idx+3 < len(field) {
		aggCast = strings.TrimSpace(field[idx+3:])
		if err := CheckSimpleIdent("aggregate cast", aggCast); err != nil {
			return SelectNode{}, true, err
		}
		field = strings.TrimSpace(field[:idx+1])
	}
	agg := ""
	if strings.EqualFold(field, "count()") || strings.EqualFold(field, "count") {
		agg = "count"
		field = "*"
	} else {
		for _, candidate := range []string{"sum", "avg", "max", "min", "count"} {
			suffix := "." + candidate + "()"
			if strings.HasSuffix(strings.ToLower(field), suffix) {
				agg = candidate
				field = strings.TrimSpace(field[:len(field)-len(suffix)])
				break
			}
		}
	}
	if aggCast != "" && agg == "" {
		field = raw
		aggCast = ""
	}
	if (containsUnquotedByte(field, '(') || containsUnquotedByte(field, ')')) &&
		!strings.Contains(field, "->(") &&
		!strings.Contains(field, "->>(") {
		return SelectNode{}, false, nil
	}
	if field == "" {
		return SelectNode{}, true, BadRequestf("empty select field")
	}
	if field == "*" {
		return SelectNode{Name: "*", Alias: alias, Agg: agg, AggCast: aggCast}, true, nil
	}
	expr, err := ParseFieldExpr(field)
	if err != nil {
		return SelectNode{}, true, err
	}
	return SelectNode{Name: expr.Name, Alias: alias, Path: expr.Path, Cast: expr.Cast, Agg: agg, AggCast: aggCast}, true, nil
}

func selectLooksLikeEmbed(raw string) bool {
	open := indexUnquotedByte(raw, '(')
	if open < 0 {
		return false
	}
	head := strings.ToLower(strings.TrimSpace(raw[:open]))
	_, token, _ := splitAliasSmart(head)
	head = strings.ToLower(strings.TrimSpace(token))
	if strings.HasSuffix(head, "->") || strings.HasSuffix(head, "->>") {
		return false
	}
	for _, suffix := range []string{".sum", ".avg", ".max", ".min", ".count"} {
		if strings.HasSuffix(head, suffix) {
			return false
		}
	}
	return head != "count"
}

func parseEmbedToken(token string) (name, hint, joinType string) {
	parts := strings.Split(strings.TrimSpace(token), "!")
	if len(parts) == 0 {
		return "", "", ""
	}
	name = parts[0]
	for _, part := range parts[1:] {
		switch strings.ToLower(part) {
		case "inner":
			joinType = "inner"
		case "left":
			joinType = "left"
		case "":
		default:
			hint = part
		}
	}
	return name, hint, joinType
}

func hasEmbeds(items []SelectNode) bool {
	for _, item := range items {
		if item.Embed {
			return true
		}
	}
	return false
}

func buildEmbeddedSelects(cache *SchemaCache, schema, table, alias string, items []SelectNode, q url.Values, args *Args, depth int, path string, maxRows int64) ([]string, string, []string, bool, []string, error) {
	var entries []embeddedSelectEntry
	var where []string
	hasAgg := false
	var joins strings.Builder
	resolver := tableFilterResolverForAlias(cache, schema, table, alias)
	for _, item := range items {
		if !item.Embed {
			colSQL, groupSQL, agg, err := selectColumnSQLWithResolver(alias, item, resolver)
			if err != nil {
				return nil, "", nil, false, nil, err
			}
			entries = append(entries, embeddedSelectEntry{SQL: colSQL, GroupSQL: groupSQL})
			hasAgg = hasAgg || agg
			continue
		}
		rel, err := cache.FindRelationship(schema, table, item.embedToken())
		if err != nil {
			return nil, "", nil, false, nil, err
		}
		outputName := item.outputName()
		if item.Spread {
			joinAlias := fmt.Sprintf("_spread_%d_%s", depth, outputName)
			childPath := joinEmbedPath(path, item.Name)
			spreadSQL, spreadCols, err := buildSpreadSubquery(cache, rel, item, alias, joinAlias, q, args, depth+1, childPath, maxRows)
			if err != nil {
				return nil, "", nil, false, nil, err
			}
			joinKind := "left"
			onCond := "true"
			if item.JoinType == "inner" {
				joinKind = "inner"
				onCond = joinAlias + "." + mustIdent("_exists")
			}
			joins.WriteString(" ")
			joins.WriteString(joinKind)
			joins.WriteString(" join lateral (")
			joins.WriteString(spreadSQL)
			joins.WriteString(") as ")
			joins.WriteString(joinAlias)
			joins.WriteString(" on ")
			joins.WriteString(onCond)
			for _, col := range spreadCols {
				entries = append(entries, spreadParentSelectEntry(joinAlias, col, rel.ToOne))
			}
			hasAgg = hasAgg || spreadHasAggregate(spreadCols)
			where = append(where, embedNullFilterConditions(q, path, item, joinAlias)...)
			continue
		}
		joinAlias := fmt.Sprintf("_embed_%d_%s", depth, outputName)
		childPath := joinEmbedPath(path, item.outputName())
		allowAltPath := aliasAlternateFilterPathAllowed(items, item)
		if cache.CompatProfile.IsV12() && duplicateEmbedRelation(items, item) {
			if item.Alias == "" {
				childPath = joinEmbedPath(path, fmt.Sprintf("_v12_unfiltered_%d_%s", depth, item.Name))
			} else {
				allowAltPath = true
			}
		}
		childSQL, childAlias, err := buildEmbeddedSubquery(cache, rel, item, alias, joinAlias, q, args, depth+1, childPath, allowAltPath, maxRows)
		if err != nil {
			return nil, "", nil, false, nil, err
		}
		joinKind := "left"
		onCond := "true"
		if item.JoinType == "inner" {
			joinKind = "inner"
			onCond = childAlias + "." + mustIdent("_exists")
		}
		joins.WriteString(" ")
		joins.WriteString(joinKind)
		joins.WriteString(" join lateral (")
		joins.WriteString(childSQL)
		joins.WriteString(") as ")
		joins.WriteString(childAlias)
		joins.WriteString(" on ")
		joins.WriteString(onCond)
		if selectNodeProducesOutput(item) {
			entries = append(entries, jsonSelectEntry(childAlias+"."+childAlias, outputName))
		}
		where = append(where, embedNullFilterConditions(q, path, item, childAlias)...)
	}
	selects, groupBy := finalizeEmbeddedSelectEntries(entries, hasAgg)
	if !hasAgg {
		groupBy = nil
	}
	return selects, joins.String(), groupBy, hasAgg, where, nil
}

func duplicateEmbedRelation(siblings []SelectNode, item SelectNode) bool {
	count := 0
	for _, sibling := range siblings {
		if sibling.Embed && sibling.Name == item.Name {
			count++
		}
	}
	return count > 1
}

type embeddedSelectEntry struct {
	SQL         string
	GroupSQL    string
	AggSQL      string
	AggGroupSQL string
}

func finalizeEmbeddedSelectEntries(entries []embeddedSelectEntry, hasAgg bool) ([]string, []string) {
	selects := make([]string, 0, len(entries))
	var groupBy []string
	for _, entry := range entries {
		if hasAgg && entry.AggSQL != "" {
			selects = append(selects, entry.AggSQL)
			if entry.AggGroupSQL != "" {
				groupBy = append(groupBy, entry.AggGroupSQL)
			}
			continue
		}
		selects = append(selects, entry.SQL)
		if entry.GroupSQL != "" {
			groupBy = append(groupBy, entry.GroupSQL)
		}
	}
	return selects, groupBy
}

type spreadColumn struct {
	Output   string
	Expr     string
	Agg      string
	AggCast  string
	CountAll bool
	JSON     bool
}

func buildSpreadSubquery(cache *SchemaCache, rel Relationship, item SelectNode, parentAlias, joinAlias string, q url.Values, args *Args, depth int, path string, maxRows int64) (string, []spreadColumn, error) {
	childAlias := fmt.Sprintf("_rel_%d_%s", depth, item.outputName())
	fromSQL, baseWhere, err := relationshipFromWhere(rel, parentAlias, childAlias, depth)
	if err != nil {
		return "", nil, err
	}
	childResolver := embedFilterResolver(cache, rel.TargetSchema, rel.TargetTable, item.Children, depth)
	skip, err := embedNullFilterSkipKeys(q, path, item.Children, childResolver)
	if err != nil {
		return "", nil, err
	}
	filterWhere, err := WhereClauseForAliasSkippingWithResolver(q, args, childAlias, path, nil, skip, childResolver)
	if err != nil {
		return "", nil, err
	}
	whereParts := []string{baseWhere}
	if filterWhere != "" {
		whereParts = append(whereParts, strings.TrimPrefix(filterWhere, " where "))
	}
	order, err := OrderClauseForAliasWithRelated(cache, rel.TargetSchema, rel.TargetTable, childAlias, item.Children, q.Get(path+".order"), depth)
	if err != nil {
		return "", nil, err
	}
	rangeSQL, err := embeddedLimitOffsetCapped(q, path, "", 0)
	if err != nil {
		return "", nil, err
	}
	cols, joins, nestedWhere, err := buildSpreadColumns(cache, rel.TargetSchema, rel.TargetTable, childAlias, item.Children, q, args, depth, path, maxRows)
	if err != nil {
		return "", nil, err
	}
	whereParts = append(whereParts, nestedWhere...)
	if len(cols) == 0 {
		existsSQL := relationshipExistsSQL(fromSQL, joins, whereParts)
		if rel.ToOne {
			sql := fmt.Sprintf("select true as %s from %s%s where %s%s%s limit 1",
				mustIdent("_exists"),
				fromSQL,
				joins,
				strings.Join(whereParts, " and "),
				order,
				rangeSQL,
			)
			return limitOneSQL(sql), nil, nil
		}
		return "select " + existsSQL + " as " + mustIdent("_exists"), nil, nil
	}
	if rel.ToOne {
		selects := make([]string, 0, len(cols))
		for _, col := range cols {
			sql := spreadRawSelect(col)
			selects = append(selects, sql+" as "+mustIdent(col.Output))
		}
		existsSQL := relationshipExistsSQL(fromSQL, joins, whereParts)
		sql := fmt.Sprintf("select %s from %s%s where %s%s%s%s",
			strings.Join(append(selects, existsSQL+" as "+mustIdent("_exists")), ","),
			fromSQL,
			joins,
			strings.Join(whereParts, " and "),
			"",
			order,
			rangeSQL,
		)
		return limitOneSQL(sql), cols, nil
	}
	if spreadHasAggregate(cols) {
		return "", nil, SpreadAggregateNotImplemented()
	}

	rowAlias := joinAlias + "_rows"
	rowSelects := make([]string, 0, len(cols))
	for _, col := range cols {
		if col.CountAll {
			rowSelects = append(rowSelects, "1 as "+mustIdent(col.Output))
			continue
		}
		rowSelects = append(rowSelects, col.Expr+" as "+mustIdent(col.Output))
	}
	rowSQL := fmt.Sprintf("select %s from %s%s where %s%s%s",
		strings.Join(rowSelects, ","),
		fromSQL,
		joins,
		strings.Join(whereParts, " and "),
		order,
		rangeSQL,
	)
	outerSelects := make([]string, 0, len(cols))
	for _, col := range cols {
		ref := rowAlias + "." + mustIdent(col.Output)
		sql := ""
		switch {
		case col.CountAll:
			sql = "count(*)"
		case col.Agg != "":
			sql = col.Agg + "(" + ref + ")"
		default:
			sql = "coalesce(json_agg(" + ref + "), '[]'::json)"
		}
		if col.AggCast != "" {
			sql = "(" + sql + ")::" + col.AggCast
		}
		outerSelects = append(outerSelects, sql+" as "+mustIdent(col.Output))
	}
	outerSelects = append(outerSelects, "count(*) > 0 as "+mustIdent("_exists"))
	parentCols := make([]spreadColumn, len(cols))
	for i, col := range cols {
		parentCols[i] = spreadColumn{Output: col.Output}
	}
	return "select " + strings.Join(outerSelects, ",") + " from (" + rowSQL + ") as " + rowAlias, parentCols, nil
}

func buildSpreadColumns(cache *SchemaCache, schema, table, alias string, items []SelectNode, q url.Values, args *Args, depth int, path string, maxRows int64) ([]spreadColumn, string, []string, error) {
	var cols []spreadColumn
	var where []string
	var joins strings.Builder
	for _, item := range items {
		if !item.Embed {
			leafCols, err := spreadLeafColumns(cache, schema, table, alias, item)
			if err != nil {
				return nil, "", nil, err
			}
			cols = append(cols, leafCols...)
			continue
		}
		rel, err := cache.FindRelationship(schema, table, item.embedToken())
		if err != nil {
			return nil, "", nil, err
		}
		outputName := item.outputName()
		joinAlias := fmt.Sprintf("_spread_%d_%s", depth, outputName)
		childPath := joinEmbedPath(path, outputName)
		joinKind := "left"
		onCond := "true"
		if item.JoinType == "inner" {
			joinKind = "inner"
			onCond = joinAlias + "." + mustIdent("_exists")
		}
		if item.Spread {
			spreadSQL, spreadCols, err := buildSpreadSubquery(cache, rel, item, alias, joinAlias, q, args, depth+1, childPath, maxRows)
			if err != nil {
				return nil, "", nil, err
			}
			joins.WriteString(" ")
			joins.WriteString(joinKind)
			joins.WriteString(" join lateral (")
			joins.WriteString(spreadSQL)
			joins.WriteString(") as ")
			joins.WriteString(joinAlias)
			joins.WriteString(" on ")
			joins.WriteString(onCond)
			for _, col := range spreadCols {
				cols = append(cols, spreadColumn{
					Output:   col.Output,
					Expr:     joinAlias + "." + mustIdent(col.Output),
					Agg:      col.Agg,
					AggCast:  col.AggCast,
					CountAll: col.CountAll,
					JSON:     col.JSON,
				})
			}
			where = append(where, embedNullFilterConditions(q, path, item, joinAlias)...)
			continue
		}
		allowAltPath := aliasAlternateFilterPathAllowed(items, item)
		childSQL, childAlias, err := buildEmbeddedSubquery(cache, rel, item, alias, joinAlias, q, args, depth+1, childPath, allowAltPath, maxRows)
		if err != nil {
			return nil, "", nil, err
		}
		joins.WriteString(" ")
		joins.WriteString(joinKind)
		joins.WriteString(" join lateral (")
		joins.WriteString(childSQL)
		joins.WriteString(") as ")
		joins.WriteString(childAlias)
		if item.JoinType == "inner" {
			onCond = childAlias + "." + mustIdent("_exists")
		}
		joins.WriteString(" on ")
		joins.WriteString(onCond)
		if selectNodeProducesOutput(item) {
			cols = append(cols, spreadColumn{Output: outputName, Expr: childAlias + "." + childAlias, JSON: true})
		}
		where = append(where, embedNullFilterConditions(q, path, item, childAlias)...)
	}
	return cols, joins.String(), where, nil
}

func spreadLeafColumns(cache *SchemaCache, schema, table, alias string, item SelectNode) ([]spreadColumn, error) {
	resolver := tableFilterResolverForAlias(cache, schema, table, alias)
	if item.Name == "*" {
		if item.Agg == "count" {
			return []spreadColumn{{Output: item.outputName(), Agg: item.Agg, AggCast: item.AggCast, CountAll: true}}, nil
		}
		tableMeta, ok := cache.Table(schema, table)
		if !ok {
			return nil, cache.TableNotFound(schema, table)
		}
		out := make([]spreadColumn, 0, len(tableMeta.Columns))
		for _, col := range tableMeta.Columns {
			expr, _ := selectColumnExpressionWithResolver(alias, SelectNode{Name: col.Name}, resolver)
			out = append(out, spreadColumn{Output: col.Name, Expr: expr})
		}
		return out, nil
	}
	expr, _ := selectColumnExpressionWithResolver(alias, item, resolver)
	return []spreadColumn{{
		Output:  item.outputName(),
		Expr:    expr,
		Agg:     item.Agg,
		AggCast: item.AggCast,
	}}, nil
}

func spreadHasAggregate(cols []spreadColumn) bool {
	for _, col := range cols {
		if col.Agg != "" || col.CountAll {
			return true
		}
	}
	return false
}

func spreadParentSelect(alias string, col spreadColumn) string {
	ref := alias + "." + mustIdent(col.Output)
	sql := ref
	switch {
	case col.CountAll:
		sql = "count(" + ref + ")"
	case col.Agg != "":
		sql = col.Agg + "(" + ref + ")"
	}
	if col.AggCast != "" {
		sql = "(" + sql + ")::" + col.AggCast
	}
	return sql
}

func spreadParentSelectEntry(alias string, col spreadColumn, groupable bool) embeddedSelectEntry {
	ref := alias + "." + mustIdent(col.Output)
	sql := spreadParentSelect(alias, col) + " as " + mustIdent(col.Output)
	entry := embeddedSelectEntry{SQL: sql}
	if col.Agg != "" || col.CountAll {
		return entry
	}
	if !groupable {
		return entry
	}
	if col.JSON {
		entry.AggSQL = jsonAggregateFirstSQL(ref) + " as " + mustIdent(col.Output)
		entry.AggGroupSQL = ref + "::text"
		return entry
	}
	entry.GroupSQL = ref
	return entry
}

func jsonSelectEntry(ref, output string) embeddedSelectEntry {
	return embeddedSelectEntry{
		SQL:         ref + " as " + mustIdent(output),
		AggSQL:      jsonAggregateFirstSQL(ref) + " as " + mustIdent(output),
		AggGroupSQL: ref + "::text",
	}
}

func jsonAggregateFirstSQL(ref string) string {
	return "(json_agg(" + ref + ")->0)"
}

func spreadRawSelect(col spreadColumn) string {
	if col.CountAll {
		return "1"
	}
	return col.Expr
}

func spreadScalarSelect(col spreadColumn) string {
	sql := col.Expr
	switch {
	case col.CountAll:
		sql = "count(*)"
	case col.Agg != "":
		sql = col.Agg + "(" + col.Expr + ")"
	}
	if col.AggCast != "" {
		sql = "(" + sql + ")::" + col.AggCast
	}
	return sql
}

func aliasAlternateFilterPathAllowed(siblings []SelectNode, item SelectNode) bool {
	if item.Alias == "" || item.Alias == item.Name {
		return false
	}
	for _, sibling := range siblings {
		if !sibling.Embed {
			continue
		}
		if sibling.Alias == "" && sibling.Name == item.Name {
			return false
		}
		if sibling.outputName() == item.Name {
			return false
		}
	}
	return true
}

func buildEmbeddedSubquery(cache *SchemaCache, rel Relationship, item SelectNode, parentAlias, joinAlias string, q url.Values, args *Args, depth int, path string, allowAltPath bool, maxRows int64) (string, string, error) {
	childAlias := fmt.Sprintf("_rel_%d_%s", depth, item.outputName())
	fromSQL, baseWhere, err := relationshipFromWhere(rel, parentAlias, childAlias, depth)
	if err != nil {
		return "", "", err
	}
	childResolver := embedFilterResolver(cache, rel.TargetSchema, rel.TargetTable, item.Children, depth)
	skip, err := embedNullFilterSkipKeys(q, path, item.Children, childResolver)
	if err != nil {
		return "", "", err
	}
	filterWhere, err := WhereClauseForAliasSkippingWithResolver(q, args, childAlias, path, nil, skip, childResolver)
	if err != nil {
		return "", "", err
	}
	filterWhereAlt := ""
	if allowAltPath {
		altPath := replaceLastEmbedPath(path, item.Name)
		altSkip, err := embedNullFilterSkipKeys(q, altPath, item.Children, childResolver)
		if err != nil {
			return "", "", err
		}
		filterWhereAlt, err = WhereClauseForAliasSkippingWithResolver(q, args, childAlias, altPath, nil, mergeSkipKeys(skip, altSkip), childResolver)
		if err != nil {
			return "", "", err
		}
	}
	whereParts := []string{baseWhere}
	if filterWhere != "" {
		whereParts = append(whereParts, strings.TrimPrefix(filterWhere, " where "))
	}
	if filterWhereAlt != "" {
		whereParts = append(whereParts, strings.TrimPrefix(filterWhereAlt, " where "))
	}
	order, err := OrderClauseForAliasWithRelated(cache, rel.TargetSchema, rel.TargetTable, childAlias, item.Children, q.Get(path+".order"), depth)
	if err != nil {
		return "", "", err
	}
	if order == "" && allowAltPath {
		order, err = OrderClauseForAliasWithRelated(cache, rel.TargetSchema, rel.TargetTable, childAlias, item.Children, q.Get(replaceLastEmbedPath(path, item.Name)+".order"), depth)
		if err != nil {
			return "", "", err
		}
	}
	altPath := ""
	if allowAltPath {
		altPath = replaceLastEmbedPath(path, item.Name)
	}
	childMaxRows := maxRows
	if rel.ToOne {
		childMaxRows = 0
	}
	rangeSQL, err := embeddedLimitOffsetCapped(q, path, altPath, childMaxRows)
	if err != nil {
		return "", "", err
	}
	selects, joins, groupBy, hasAgg, nestedWhere, err := buildEmbeddedSelects(cache, rel.TargetSchema, rel.TargetTable, childAlias, item.Children, q, args, depth, path, maxRows)
	if err != nil {
		return "", "", err
	}
	whereParts = append(whereParts, nestedWhere...)
	if len(selects) == 0 {
		selects = append(selects, "1")
	}
	groupSQL := ""
	if hasAgg && len(groupBy) > 0 {
		groupSQL = " group by " + strings.Join(groupBy, ",")
	}
	rowSQL := fmt.Sprintf("select %s from %s%s where %s%s%s",
		strings.Join(selects, ","),
		fromSQL,
		joins,
		strings.Join(whereParts, " and "),
		groupSQL+order,
		rangeSQL,
	)
	if rel.ToOne {
		return fmt.Sprintf("select row_to_json(%s.*)::jsonb as %s, true as %s from (%s) as %s",
			joinAlias,
			joinAlias,
			mustIdent("_exists"),
			limitOneSQL(rowSQL),
			joinAlias,
		), joinAlias, nil
	}
	requiresNonEmpty := embedRequiresNonEmpty(q, path, item)
	existsExpr := "count(*) > 0"
	havingSQL := ""
	if requiresNonEmpty {
		existsExpr = "true"
		havingSQL = " having count(*) > 0"
	}
	return fmt.Sprintf("select coalesce(json_agg(%s), '[]'::json)::jsonb as %s, %s as %s from (%s) as %s%s",
		joinAlias,
		joinAlias,
		existsExpr,
		mustIdent("_exists"),
		rowSQL,
		joinAlias,
		havingSQL,
	), joinAlias, nil
}

func embedRequiresNonEmpty(q url.Values, parentPath string, item SelectNode) bool {
	if item.JoinType == "inner" {
		return true
	}
	for _, key := range embedNullFilterKeys(parentPath, item) {
		for _, value := range q[key] {
			notNull, ok := parseEmbedNullFilter(value)
			if ok && notNull {
				return true
			}
		}
	}
	return false
}

func relationshipExistsSQL(fromSQL, joins string, whereParts []string) string {
	return fmt.Sprintf("exists(select 1 from %s%s where %s limit 1)", fromSQL, joins, strings.Join(whereParts, " and "))
}

func limitOneSQL(sql string) string {
	return "select * from (" + sql + ") as _postgrest_to_one limit 1"
}

func appendWhere(where string, clauses []string) string {
	if len(clauses) == 0 {
		return where
	}
	if where == "" {
		return " where " + strings.Join(clauses, " and ")
	}
	return where + " and " + strings.Join(clauses, " and ")
}

func embedNullFilterSkipKeys(q url.Values, parentPath string, items []SelectNode, resolver filterFieldResolver) (map[string]bool, error) {
	skip := map[string]bool{}
	for _, item := range items {
		if !item.Embed {
			continue
		}
		for _, key := range embedNullFilterKeys(parentPath, item) {
			values, ok := q[key]
			if !ok {
				continue
			}
			allNullFilters := true
			for _, value := range values {
				if _, ok := parseEmbedNullFilter(value); !ok {
					allNullFilters = false
					break
				}
			}
			if allNullFilters {
				skip[key] = true
				continue
			}
			field := key
			if parentPath != "" {
				field = strings.TrimPrefix(key, parentPath+".")
			}
			if resolveFilterField(resolver, field).HasColumn {
				continue
			}
			return nil, BadRequestf("embedded resource filter %q only supports is.null or not.is.null", key)
		}
	}
	return skip, nil
}

func embedFilterResolver(cache *SchemaCache, schema, table string, items []SelectNode, depth int) filterFieldResolver {
	base := tableFilterResolver(cache, schema, table)
	existsExpressions := map[string]string{}
	for _, item := range items {
		if !item.Embed {
			continue
		}
		alias := embedJoinAlias(depth, item)
		expr := "nullif(" + alias + "." + mustIdent("_exists") + ", false)"
		existsExpressions[item.outputName()] = expr
		if item.Alias != "" && item.Name != item.Alias {
			existsExpressions[item.Name] = expr
		}
	}
	if len(existsExpressions) == 0 {
		return base
	}
	return func(field string) filterFieldInfo {
		info := resolveFilterField(base, field)
		if info.HasColumn {
			return info
		}
		expr, ok := existsExpressions[field]
		if !ok {
			return info
		}
		info.SQLOverride = expr
		return info
	}
}

func embedCountFilterResolver(cache *SchemaCache, schema, table string, existsSQL map[string]string) filterFieldResolver {
	base := tableFilterResolver(cache, schema, table)
	if len(existsSQL) == 0 {
		return base
	}
	return func(field string) filterFieldInfo {
		info := resolveFilterField(base, field)
		if info.HasColumn {
			return info
		}
		expr, ok := existsSQL[field]
		if !ok {
			return info
		}
		info.ExistsSQL = expr
		info.SQLOverride = "nullif((" + expr + "), false)"
		return info
	}
}

func embedJoinAlias(depth int, item SelectNode) string {
	prefix := "_embed"
	if item.Spread {
		prefix = "_spread"
	}
	return fmt.Sprintf("%s_%d_%s", prefix, depth, item.outputName())
}

func cloneArgs(args *Args) *Args {
	if args == nil {
		return &Args{}
	}
	return &Args{Values: append([]any(nil), args.Values...)}
}

func buildEmbeddedCountExists(cache *SchemaCache, schema, table, parentAlias string, items []SelectNode, q url.Values, args *Args, depth int, path string) (map[string]string, []string, error) {
	existsByName := map[string]string{}
	var conditions []string
	for _, item := range items {
		if !item.Embed {
			continue
		}
		itemArgs := cloneArgs(args)
		rel, err := cache.FindRelationship(schema, table, item.embedToken())
		if err != nil {
			return nil, nil, err
		}
		outputName := item.outputName()
		childPath := joinEmbedPath(path, outputName)
		if item.Spread {
			childPath = joinEmbedPath(path, item.Name)
		}
		childAlias := fmt.Sprintf("_rel_%d_%s", depth+1, outputName)
		fromSQL, baseWhere, err := relationshipFromWhere(rel, parentAlias, childAlias, depth+1)
		if err != nil {
			return nil, nil, err
		}
		nestedExists, nestedConditions, err := buildEmbeddedCountExists(cache, rel.TargetSchema, rel.TargetTable, childAlias, item.Children, q, itemArgs, depth+1, childPath)
		if err != nil {
			return nil, nil, err
		}
		childResolver := embedCountFilterResolver(cache, rel.TargetSchema, rel.TargetTable, nestedExists)
		skip, err := embedNullFilterSkipKeys(q, childPath, item.Children, childResolver)
		if err != nil {
			return nil, nil, err
		}
		filterWhere, err := WhereClauseForAliasSkippingWithResolver(q, itemArgs, childAlias, childPath, nil, skip, childResolver)
		if err != nil {
			return nil, nil, err
		}
		filterWhereAlt := ""
		if aliasAlternateFilterPathAllowed(items, item) {
			altPath := replaceLastEmbedPath(childPath, item.Name)
			altSkip, err := embedNullFilterSkipKeys(q, altPath, item.Children, childResolver)
			if err != nil {
				return nil, nil, err
			}
			filterWhereAlt, err = WhereClauseForAliasSkippingWithResolver(q, itemArgs, childAlias, altPath, nil, mergeSkipKeys(skip, altSkip), childResolver)
			if err != nil {
				return nil, nil, err
			}
		}
		whereParts := []string{baseWhere}
		if filterWhere != "" {
			whereParts = append(whereParts, strings.TrimPrefix(filterWhere, " where "))
		}
		if filterWhereAlt != "" {
			whereParts = append(whereParts, strings.TrimPrefix(filterWhereAlt, " where "))
		}
		whereParts = append(whereParts, nestedConditions...)
		existsSQL := countExistsSQL(fromSQL, whereParts)
		for _, key := range embedNullFilterKeys(path, item) {
			existsByName[strings.TrimPrefix(key, path+".")] = existsSQL
		}
		nullConditions := embedCountNullFilterConditions(q, path, item, existsSQL)
		if item.JoinType == "inner" {
			conditions = append(conditions, existsSQL)
		}
		conditions = append(conditions, nullConditions...)
		if item.JoinType == "inner" || len(nullConditions) > 0 || embedExistsReferencedByLogic(q, path, item) {
			args.Values = itemArgs.Values
		}
	}
	return existsByName, conditions, nil
}

func embedExistsReferencedByLogic(q url.Values, parentPath string, item SelectNode) bool {
	names := []string{item.outputName()}
	if item.Alias != "" && item.Name != item.Alias {
		names = append(names, item.Name)
	}
	for key, values := range q {
		logicKey := key
		if parentPath != "" {
			prefix := parentPath + "."
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			logicKey = strings.TrimPrefix(key, prefix)
		}
		if !isLogicKey(logicKey) {
			continue
		}
		for _, value := range values {
			for _, name := range names {
				if strings.Contains(value, name+".is.null") ||
					strings.Contains(value, name+".not.is.null") ||
					strings.Contains(value, name+".is.not_null") {
					return true
				}
			}
		}
	}
	return false
}

func countExistsSQL(fromSQL string, whereParts []string) string {
	return fmt.Sprintf("exists(select 1 from %s where %s)", fromSQL, strings.Join(whereParts, " and "))
}

func embedCountNullFilterConditions(q url.Values, parentPath string, item SelectNode, existsSQL string) []string {
	var out []string
	for _, key := range embedNullFilterKeys(parentPath, item) {
		for _, value := range q[key] {
			notNull, ok := parseEmbedNullFilter(value)
			if !ok {
				continue
			}
			if notNull {
				out = append(out, existsSQL)
			} else {
				out = append(out, "not ("+existsSQL+")")
			}
		}
	}
	return out
}

func mergeSkipKeys(left, right map[string]bool) map[string]bool {
	if len(left) == 0 {
		return right
	}
	if len(right) == 0 {
		return left
	}
	out := make(map[string]bool, len(left)+len(right))
	for key := range left {
		out[key] = true
	}
	for key := range right {
		out[key] = true
	}
	return out
}

func embedNullFilterConditions(q url.Values, parentPath string, item SelectNode, alias string) []string {
	existsExpr := alias + "." + mustIdent("_exists")
	var out []string
	for _, key := range embedNullFilterKeys(parentPath, item) {
		for _, value := range q[key] {
			notNull, ok := parseEmbedNullFilter(value)
			if !ok {
				continue
			}
			if notNull {
				out = append(out, existsExpr+" is true")
			} else {
				out = append(out, existsExpr+" is not true")
			}
		}
	}
	return out
}

func embedNullFilterKeys(parentPath string, item SelectNode) []string {
	keys := []string{joinEmbedPath(parentPath, item.outputName())}
	if item.Alias != "" && item.Name != item.Alias {
		keys = append(keys, joinEmbedPath(parentPath, item.Name))
	}
	return keys
}

func parseEmbedNullFilter(raw string) (notNull bool, ok bool) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	switch raw {
	case "is.null":
		return false, true
	case "not.is.null", "is.not_null":
		return true, true
	default:
		return false, false
	}
}

func selectNodeProducesOutput(item SelectNode) bool {
	if !item.Embed {
		return true
	}
	for _, child := range item.Children {
		if selectNodeProducesOutput(child) {
			return true
		}
	}
	return false
}

func selectNodesHaveAggregate(items []SelectNode) bool {
	for _, item := range items {
		if item.Agg != "" {
			return true
		}
		if selectNodesHaveAggregate(item.Children) {
			return true
		}
	}
	return false
}

func relationshipFromWhere(rel Relationship, parentAlias, childAlias string, depth int) (string, string, error) {
	if rel.Computed {
		fn := CatalogQualified(rel.FunctionSchema, rel.FunctionName)
		sourceType := CatalogQualified(rel.SourceSchema, rel.SourceTable)
		return fmt.Sprintf("%s((%s.*)::%s) as %s", fn, parentAlias, sourceType, childAlias), "true", nil
	}
	target := CatalogQualified(rel.TargetSchema, rel.TargetTable)
	if rel.Junction == nil {
		conds, err := joinConditions(childAlias, rel.TargetColumns, parentAlias, rel.SourceColumns)
		if err != nil {
			return "", "", err
		}
		return target + " as " + childAlias, strings.Join(conds, " and "), nil
	}
	jAlias := fmt.Sprintf("_jn_%d_%s", depth, rel.Junction.Table)
	junction := CatalogQualified(rel.Junction.Schema, rel.Junction.Table)
	sourceConds, err := joinConditions(jAlias, rel.Junction.SourceFKCols, parentAlias, rel.Junction.SourceColumns)
	if err != nil {
		return "", "", err
	}
	targetConds, err := joinConditions(childAlias, rel.Junction.TargetColumns, jAlias, rel.Junction.TargetFKCols)
	if err != nil {
		return "", "", err
	}
	fromSQL := target + " as " + childAlias + " join " + junction + " as " + jAlias + " on " + strings.Join(targetConds, " and ")
	return fromSQL, strings.Join(sourceConds, " and "), nil
}

func joinConditions(leftAlias string, leftCols []string, rightAlias string, rightCols []string) ([]string, error) {
	if len(leftCols) != len(rightCols) {
		return nil, BadRequestf("relationship has mismatched column counts")
	}
	conds := make([]string, len(leftCols))
	for i := range leftCols {
		left, err := QualifiedColumn(leftAlias, leftCols[i])
		if err != nil {
			return nil, err
		}
		right, err := QualifiedColumn(rightAlias, rightCols[i])
		if err != nil {
			return nil, err
		}
		conds[i] = left + " = " + right
	}
	return conds, nil
}

func WhereClauseForAlias(q url.Values, args *Args, alias, prefix string, rpcParamKeys map[string]bool) (string, error) {
	return WhereClauseForAliasWithResolver(q, args, alias, prefix, rpcParamKeys, nil)
}

func WhereClauseForAliasWithResolver(q url.Values, args *Args, alias, prefix string, rpcParamKeys map[string]bool, resolver filterFieldResolver) (string, error) {
	var clauses []string
	for key, values := range q {
		if key == "select" || key == "columns" || key == "on_conflict" {
			continue
		}
		if prefix == "" {
			if key == "order" || key == "limit" || key == "offset" {
				continue
			}
			if strings.Contains(key, ".") {
				continue
			}
		} else {
			if !strings.HasPrefix(key, prefix+".") {
				continue
			}
			key = strings.TrimPrefix(key, prefix+".")
			if key == "order" || key == "limit" || key == "offset" {
				continue
			}
			if strings.Contains(key, ".") && !isLogicKey(key) {
				continue
			}
		}
		if isLogicKey(key) {
			for _, value := range values {
				clause, err := logicClauseForAliasWithResolver(key, value, alias, args, resolver)
				if err != nil {
					return "", err
				}
				clauses = append(clauses, clause)
			}
			continue
		}
		if rpcParamKeys[key] {
			continue
		}
		col, info, err := fieldSQLInfoWithResolver(alias, key, resolver)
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

func logicClauseForAlias(kind, raw, alias string, args *Args) (string, error) {
	return logicClauseForAliasWithResolver(kind, raw, alias, args, nil)
}

func logicClauseForAliasWithResolver(kind, raw, alias string, args *Args, resolver filterFieldResolver) (string, error) {
	return parseLogicExpressionWithResolver(kind+strings.TrimSpace(raw), alias, args, resolver)
}

func OrderClauseForAlias(raw, alias string) (string, error) {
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
		col, err := fieldSQLWithResolver(alias, segments[0], nil)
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
				return "", BadRequestf("bad order modifier %q", segment)
			}
		}
		terms = append(terms, col+" "+dir+nulls)
	}
	if len(terms) == 0 {
		return "", nil
	}
	return " order by " + strings.Join(terms, ","), nil
}

type relatedOrderTerm struct {
	Relation string
	Field    string
	Dir      string
	Nulls    string
}

func OrderClauseForAliasWithRelated(cache *SchemaCache, schema, table, alias string, items []SelectNode, raw string, depth int) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	parts := splitTopLevel(raw, ',')
	terms := make([]string, 0, len(parts))
	for _, part := range parts {
		if relOrder, ok, err := parseRelatedOrderTerm(part); ok || err != nil {
			if err != nil {
				return "", err
			}
			sql, err := relatedOrderSQL(cache, schema, table, alias, items, relOrder, depth)
			if err != nil {
				return "", err
			}
			terms = append(terms, sql)
			continue
		}
		sql, err := orderTermForAliasWithResolver(part, alias, tableFilterResolverForAlias(cache, schema, table, alias))
		if err != nil {
			return "", err
		}
		terms = append(terms, sql)
	}
	if len(terms) == 0 {
		return "", nil
	}
	return " order by " + strings.Join(terms, ","), nil
}

func appendRootOrderTieBreakers(cache *SchemaCache, schema, table, alias string, items []SelectNode, rawOrder, orderSQL string) string {
	if cache == nil || strings.TrimSpace(orderSQL) == "" {
		return orderSQL
	}
	tableMeta, ok := cache.Table(schema, table)
	if !ok || len(tableMeta.PrimaryKey) > 0 {
		return orderSQL
	}
	mentioned := rootOrderFieldSet(rawOrder)
	var terms []string
	for _, item := range items {
		if !item.Embed {
			continue
		}
		rel, err := cache.FindRelationship(schema, table, item.embedToken())
		if err != nil || !rel.ToOne {
			continue
		}
		for _, column := range rel.SourceColumns {
			if mentioned[column] {
				continue
			}
			colSQL, err := QualifiedColumn(alias, column)
			if err != nil {
				continue
			}
			mentioned[column] = true
			terms = append(terms, colSQL+" asc")
		}
	}
	if len(terms) == 0 {
		return orderSQL
	}
	return orderSQL + "," + strings.Join(terms, ",")
}

func rootOrderFieldSet(raw string) map[string]bool {
	out := map[string]bool{}
	for _, part := range splitTopLevel(raw, ',') {
		if _, ok, err := parseRelatedOrderTerm(part); ok || err != nil {
			continue
		}
		segments := splitTopLevel(part, '.')
		if len(segments) == 0 {
			continue
		}
		expr, err := ParseFieldExpr(segments[0])
		if err != nil {
			continue
		}
		out[expr.Name] = true
	}
	return out
}

func orderTermForAlias(part, alias string) (string, error) {
	return orderTermForAliasWithResolver(part, alias, nil)
}

func orderTermForAliasWithResolver(part, alias string, resolver filterFieldResolver) (string, error) {
	segments := splitTopLevel(part, '.')
	if len(segments) == 0 {
		return "", BadRequestf("bad order term %q", part)
	}
	col, err := fieldSQLWithResolver(alias, segments[0], resolver)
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
			return "", BadRequestf("bad order modifier %q", segment)
		}
	}
	return col + " " + dir + nulls, nil
}

func parseRelatedOrderTerm(part string) (relatedOrderTerm, bool, error) {
	part = strings.TrimSpace(part)
	open := strings.Index(part, "(")
	if open <= 0 {
		return relatedOrderTerm{}, false, nil
	}
	relation := strings.TrimSpace(part[:open])
	if strings.Contains(relation, ".") {
		return relatedOrderTerm{}, false, nil
	}
	if err := CheckIdent("embedded resource", relation); err != nil {
		return relatedOrderTerm{}, false, nil
	}
	close := matchingParen(part, open)
	if close < 0 {
		return relatedOrderTerm{}, false, nil
	}
	field := strings.TrimSpace(part[open+1 : close])
	if field == "" {
		return relatedOrderTerm{}, true, BadRequestf("bad related order term %q", part)
	}
	term := relatedOrderTerm{Relation: relation, Field: field, Dir: "asc"}
	rest := strings.TrimSpace(part[close+1:])
	if strings.HasPrefix(rest, ".") {
		rest = strings.TrimPrefix(rest, ".")
	}
	if rest != "" {
		for _, segment := range splitTopLevel(rest, '.') {
			switch strings.ToLower(strings.TrimSpace(segment)) {
			case "asc", "desc":
				term.Dir = strings.ToLower(strings.TrimSpace(segment))
			case "nullsfirst":
				term.Nulls = " nulls first"
			case "nullslast":
				term.Nulls = " nulls last"
			case "":
			default:
				return relatedOrderTerm{}, true, BadRequestf("bad order modifier %q", segment)
			}
		}
	}
	return term, true, nil
}

func matchingParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func relatedOrderSQL(cache *SchemaCache, schema, table, parentAlias string, items []SelectNode, term relatedOrderTerm, depth int) (string, error) {
	item, ok := findEmbeddedSelect(items, term.Relation)
	if !ok {
		return "", NotEmbedded(term.Relation)
	}
	rel, err := cache.FindRelationship(schema, table, item.embedToken())
	if err != nil {
		return "", err
	}
	target := item.outputName()
	if !rel.ToOne {
		return "", RelatedOrderNotToOne(table, target)
	}
	if item.Spread {
		if col, ok := relatedOrderSpreadColumn(item, term.Field); ok {
			return embedJoinAlias(depth, item) + "." + mustIdent(col) + " " + term.Dir + term.Nulls, nil
		}
	}
	childAlias := fmt.Sprintf("_order_%d_%s", depth, target)
	fromSQL, baseWhere, err := relationshipFromWhere(rel, parentAlias, childAlias, depth+1000)
	if err != nil {
		return "", err
	}
	resolver := tableFilterResolverForAlias(cache, rel.TargetSchema, rel.TargetTable, childAlias)
	col, ok := relatedOrderSelectExpression(childAlias, item, term.Field, resolver)
	if !ok {
		var err error
		col, err = fieldSQLWithResolver(childAlias, term.Field, resolver)
		if err != nil {
			return "", err
		}
	}
	return "(select " + col + " from " + fromSQL + " where " + baseWhere + " limit 1) " + term.Dir + term.Nulls, nil
}

func relatedOrderSpreadColumn(item SelectNode, field string) (string, bool) {
	for _, child := range item.Children {
		if child.Embed {
			continue
		}
		if child.outputName() == field || child.Name == field {
			return child.outputName(), true
		}
	}
	return "", false
}

func relatedOrderSelectExpression(alias string, item SelectNode, field string, resolver filterFieldResolver) (string, bool) {
	for _, child := range item.Children {
		if child.Embed {
			continue
		}
		if child.outputName() == field {
			col, _ := selectColumnExpressionWithResolver(alias, child, resolver)
			return col, true
		}
	}
	return "", false
}

func findEmbeddedSelect(items []SelectNode, outputName string) (SelectNode, bool) {
	for _, item := range items {
		if item.Embed && item.outputName() == outputName {
			return item, true
		}
	}
	return SelectNode{}, false
}

func QualifiedColumn(alias, column string) (string, error) {
	if err := CheckIdent("table alias", alias); err != nil {
		return "", err
	}
	if column == "*" {
		return alias + ".*", nil
	}
	col, err := Ident(column)
	if err != nil {
		return "", err
	}
	return alias + "." + col, nil
}

func selectColumnSQL(alias string, item SelectNode) (string, string, bool, error) {
	return selectColumnSQLWithResolver(alias, item, nil)
}

func selectColumnSQLWithResolver(alias string, item SelectNode, resolver filterFieldResolver) (string, string, bool, error) {
	if item.Name == "*" {
		if item.Agg == "count" {
			sql := "count(*)"
			if item.AggCast != "" {
				sql = "(" + sql + ")::" + item.AggCast
			}
			return sql + " as " + mustIdent(item.outputName()), "", true, nil
		}
		if sql, ok, err := selectStarSQLWithResolver(alias, resolver); err != nil {
			return "", "", false, err
		} else if ok {
			return sql, "", false, nil
		}
		return alias + ".*", "", false, nil
	}
	col, needsAlias := selectColumnExpressionWithResolver(alias, item, resolver)
	if item.Agg != "" {
		sql := item.Agg + "(" + col + ")"
		if item.AggCast != "" {
			sql = "(" + sql + ")::" + item.AggCast
		}
		return sql + " as " + mustIdent(item.outputName()), "", true, nil
	}
	outputName := item.outputName()
	if needsAlias || outputName != item.Name || len(item.Path) > 0 || item.Cast != "" {
		return col + " as " + mustIdent(outputName), col, false, nil
	}
	return col, col, false, nil
}

func selectColumnExpressionWithResolver(alias string, item SelectNode, resolver filterFieldResolver) (string, bool) {
	expr := FieldExpr{Name: item.Name, Path: item.Path}
	info := resolveFilterField(resolver, item.Name)
	col := expr.SQLWithJSONAwareness(alias, info.IsJSON)
	needsAlias := false
	if info.SQLOverride != "" {
		col = expr.SQLFromBase(info.SQLOverride, info.IsJSON)
		needsAlias = true
	}
	if len(item.Path) == 0 {
		if info.OutputFunction != "" {
			col = info.OutputFunction + "(" + col + ")"
			needsAlias = true
		}
	}
	if item.Cast != "" {
		col = "(" + col + ")::" + item.Cast
	}
	return col, needsAlias
}

func selectStarSQLWithResolver(alias string, resolver filterFieldResolver) (string, bool, error) {
	info := resolveFilterField(resolver, "*")
	if len(info.StarColumns) == 0 {
		return "", false, nil
	}
	hasRepresentation := false
	for _, column := range info.StarColumns {
		if resolveFilterField(resolver, column.Name).OutputFunction != "" {
			hasRepresentation = true
			break
		}
	}
	if !hasRepresentation {
		return "", false, nil
	}
	out := make([]string, 0, len(info.StarColumns))
	for _, column := range info.StarColumns {
		sql, _, _, err := selectColumnSQLWithResolver(alias, SelectNode{Name: column.Name}, resolver)
		if err != nil {
			return "", false, err
		}
		out = append(out, sql)
	}
	return strings.Join(out, ","), true, nil
}

func embeddedLimitOffset(q url.Values, prefix string) (string, error) {
	return embeddedLimitOffsetCapped(q, prefix, "", 0)
}

func embeddedLimitOffsetCapped(q url.Values, prefix, alternatePrefix string, maxRows int64) (string, error) {
	limit, offset, hasAny, err := embeddedLimitOffsetParts(q, prefix)
	if err != nil {
		return "", err
	}
	if !hasAny && alternatePrefix != "" {
		limit, offset, hasAny, err = embeddedLimitOffsetParts(q, alternatePrefix)
		if err != nil {
			return "", err
		}
	}
	if maxRows > 0 {
		if limit == nil || int64(*limit) > maxRows {
			n := int(maxRows)
			limit = &n
		}
	}
	if limit == nil && offset == nil {
		return "", nil
	}
	var out string
	if limit != nil {
		out += fmt.Sprintf(" limit %d", *limit)
	}
	if offset != nil {
		out += fmt.Sprintf(" offset %d", *offset)
	}
	return out, nil
}

func embeddedLimitOffsetParts(q url.Values, prefix string) (*int, *int, bool, error) {
	var limit *int
	var offset *int
	hasAny := false
	if raw := strings.TrimSpace(q.Get(prefix + ".limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return nil, nil, false, BadRequestf("bad embedded limit %q", raw)
		}
		limit = &n
		hasAny = true
	}
	if raw := strings.TrimSpace(q.Get(prefix + ".offset")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return nil, nil, false, BadRequestf("bad embedded offset %q", raw)
		}
		offset = &n
		hasAny = true
	}
	return limit, offset, hasAny, nil
}

func (n SelectNode) outputName() string {
	if n.Alias != "" {
		return n.Alias
	}
	if n.Agg != "" {
		return n.Agg
	}
	for i := len(n.Path) - 1; i >= 0; i-- {
		if !n.Path[i].Index && n.Path[i].Value != "" {
			return n.Path[i].Value
		}
	}
	return n.Name
}

func (n SelectNode) embedToken() string {
	token := n.Name
	if n.Hint != "" {
		token += "!" + n.Hint
	}
	if n.JoinType != "" {
		token += "!" + n.JoinType
	}
	return token
}

func mustIdent(value string) string {
	ident, err := Ident(value)
	if err != nil {
		panic(err)
	}
	return ident
}

func joinEmbedPath(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

func replaceLastEmbedPath(path, last string) string {
	if path == "" {
		return last
	}
	i := strings.LastIndex(path, ".")
	if i < 0 {
		return last
	}
	return path[:i+1] + last
}
