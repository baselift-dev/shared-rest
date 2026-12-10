package postgrest

import (
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestBuildReadSQL(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,title")
	q.Set("id", "eq.123")
	q.Set("or", "(status.eq.open,status.eq.done)")
	q.Set("order", "created_at.desc.nullslast")
	q.Set("limit", "10")
	prefs := Preferences{Count: "exact"}
	query, err := BuildRead("public", "widgets", q, http.Header{}, http.MethodGet, prefs)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`select "id","title" from (select * from "public"."widgets") as _postgrest_source`,
		`"id" = $`,
		`("status" = $`,
		`or "status" = $`,
		`order by "created_at" desc nulls last`,
		`limit 10`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if query.CountSQL == "" {
		t.Fatal("count query should be built")
	}
	if !strings.Contains(query.CountSQL, `select count(*) from (select 1 from (select * from "public"."widgets") as _postgrest_source`) {
		t.Fatalf("count sql = %s", query.CountSQL)
	}
	if !strings.Contains(query.ExplainSQL, `explain (format json) select 1 from (select * from "public"."widgets") as _postgrest_source`) {
		t.Fatalf("explain sql = %s", query.ExplainSQL)
	}
	if strings.Contains(query.ExplainSQL, "limit 10") || strings.Contains(query.ExplainSQL, "order by") {
		t.Fatalf("explain count should ignore range/order: %s", query.ExplainSQL)
	}
	if len(query.Args) != 3 {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestUnicodeIdentifiersAreQuotedSafely(t *testing.T) {
	q := url.Values{}
	q.Set("select", "هویت")
	q.Set("هویت", "eq.1")
	query, err := BuildRead("تست", "موارد", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`select "هویت" from (select * from "تست"."موارد") as _postgrest_source`,
		`"هویت" = $1`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestSchemaIdentifiersAllowPostgresQuotedSpecialNames(t *testing.T) {
	qualified, err := Qualified(`SPECIAL "@/\#~_-`, "people")
	if err != nil {
		t.Fatal(err)
	}
	if qualified != `"SPECIAL ""@/\#~_-"."people"` {
		t.Fatalf("qualified = %s", qualified)
	}
	if _, err := Qualified("public", "people/unsafe"); err == nil {
		t.Fatal("relation identifiers should still reject slash")
	}
}

func TestIdentifiersAllowQuotedPostgresNames(t *testing.T) {
	q := url.Values{}
	q.Set("select", `":arr->ow::cast","(inside,parens)","a.dotted.column","  col  w  space  "`)
	q.Set(`"*id*"`, "eq.1")
	query, err := BuildRead("public", "Server Today", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`select ":arr->ow::cast","(inside,parens)","a.dotted.column","  col  w  space  " from (select * from "public"."Server Today") as _postgrest_source`,
		`"*id*" = $1`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestIdentifierValidationRejectsUnsafeUnicodeAdjacentCharacters(t *testing.T) {
	for _, value := range []string{"", "bad/name", "bad\x00name", `"unterminated`, `bad"quote"`} {
		if err := CheckIdent("identifier", value); err == nil {
			t.Fatalf("expected %q to be rejected", value)
		}
	}
	for _, value := range []string{"1abc", "bad-name", "bad name"} {
		if err := CheckSimpleIdent("cast", value); err == nil {
			t.Fatalf("expected simple identifier %q to be rejected", value)
		}
	}
}

func TestHasRootFilterForSafeUpdate(t *testing.T) {
	tests := []struct {
		name string
		q    url.Values
		want bool
	}{
		{name: "none", q: url.Values{}, want: false},
		{name: "reserved only", q: url.Values{"select": {"id"}, "order": {"id.asc"}, "limit": {"1"}}, want: false},
		{name: "root column", q: url.Values{"id": {"gt.0"}}, want: true},
		{name: "root or", q: url.Values{"or": {"(id.eq.1,id.eq.2)"}}, want: true},
		{name: "root negated or", q: url.Values{"not.or": {"(id.eq.1,id.eq.2)"}}, want: true},
		{name: "embedded column", q: url.Values{"projects.id": {"eq.1"}}, want: false},
		{name: "embedded logic", q: url.Values{"projects.or": {"(id.eq.1,id.eq.2)"}}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasRootFilter(tc.q); got != tc.want {
				t.Fatalf("HasRootFilter(%v) = %v, want %v", tc.q, got, tc.want)
			}
		})
	}
}

func TestApplyMaxRowsCapsReadPageWithoutChangingCount(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,title")
	q.Set("limit", "10")
	prefs := Preferences{Count: "exact"}
	query, err := BuildRead("public", "widgets", q, http.Header{}, http.MethodGet, prefs)
	if err != nil {
		t.Fatal(err)
	}
	capped := ApplyMaxRows(query, 1)
	if capped.Range.Limit == nil || *capped.Range.Limit != 1 {
		t.Fatalf("range = %#v", capped.Range)
	}
	if !strings.Contains(capped.PageSQL, `from (select "id","title"`) || !strings.Contains(capped.PageSQL, `as _postgrest_max_rows limit 1`) {
		t.Fatalf("page sql = %s", capped.PageSQL)
	}
	if !strings.Contains(capped.SQL, `as _postgrest_max_rows limit 1`) {
		t.Fatalf("read sql = %s", capped.SQL)
	}
	if capped.CountSQL != query.CountSQL {
		t.Fatalf("count sql changed: %s", capped.CountSQL)
	}
}

func TestReadWithCountSQLOnlyWrapsTheJSONAggregate(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,title")
	query, err := BuildRead("public", "widgets", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []ReadQuery{query, ApplyMaxRows(query, 1)} {
		want := "select coalesce(json_agg(_postgrest_page), '[]'::json), count(*) from (" + read.PageSQL + ") as _postgrest_page"
		if got := ReadWithCountSQL(read); got != want {
			t.Fatalf("ReadWithCountSQL = %s, want %s", got, want)
		}
	}
	custom := query
	custom.SQL = BuildMediaHandlerRead(query.PageSQL, MediaHandler{Schema: "public", Name: "to_csv", MediaType: "text/csv"})
	if got := ReadWithCountSQL(custom); got != "" {
		t.Fatalf("custom media read = %s", got)
	}
	if got := ReadWithCountSQL(ReadQuery{SQL: "select 1"}); got != "" {
		t.Fatalf("direct read = %s", got)
	}
}

func TestBuildReadWithJSONPathSelectFilterAndOrder(t *testing.T) {
	q := url.Values{}
	q.Set("select", "payload->foo->>bar::int,label:payload->>name")
	q.Set("payload->foo->>bar", "gte.10")
	q.Set("order", "payload->>name.desc.nullslast")
	query, err := BuildRead("public", "events", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`(to_jsonb("payload")->'foo'->>'bar')::int as "bar"`,
		`to_jsonb("payload")->>'name' as "label"`,
		`to_jsonb("payload")->'foo'->>'bar' >= $1`,
		`order by to_jsonb("payload")->>'name' desc nulls last`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadPlanObjectUsesSingularBodyAggregate(t *testing.T) {
	plan := BuildReadPlanObject(`select "id","name" from "public"."projects"`, "", Preferences{}, RangeSpec{}, 0)
	for _, want := range []string{
		`coalesce((json_agg(_postgrest_t) -> 0), 'null'::json) AS body`,
		`FROM ( SELECT * FROM pgrst_source ) _postgrest_t`,
	} {
		if !strings.Contains(plan, want) {
			t.Fatalf("plan missing %q in %s", want, plan)
		}
	}
	if strings.Contains(plan, `coalesce(json_agg(_postgrest_t), '[]') AS body`) {
		t.Fatalf("object plan used array body aggregate: %s", plan)
	}
}

func TestBuildReadPlanCustomUsesMediaHandlerBody(t *testing.T) {
	handler := MediaHandler{
		Schema:        "public",
		Name:          "widgets_plain",
		TargetSchema:  "public",
		TargetName:    "widgets",
		MediaSchema:   "public",
		MediaTypeName: "text/plain",
	}
	plan := BuildReadPlanCustom(`select "id","name" from "public"."widgets"`, "", Preferences{}, RangeSpec{}, 0, handler)
	for _, want := range []string{
		`"public"."widgets_plain"(_postgrest_t::"public"."widgets") AS body`,
		`FROM ( SELECT * FROM pgrst_source ) _postgrest_t`,
	} {
		if !strings.Contains(plan, want) {
			t.Fatalf("plan missing %q in %s", want, plan)
		}
	}
	if strings.Contains(plan, `json_agg(_postgrest_t)`) {
		t.Fatalf("custom plan used json aggregate: %s", plan)
	}
}

func TestBuildScalarRPCPlanUsesPgrstScalarAlias(t *testing.T) {
	plan := BuildScalarRPCPlan(`"public"."welcome"`, "welcome", nil)
	for _, want := range []string{
		`"welcome"."pgrst_scalar" AS body`,
		`FROM "public"."welcome"() WITH ORDINALITY AS "welcome"("pgrst_scalar", ordinality)`,
		`(SELECT null AS "pgrst_scalar") AS _pgrst_scalar_disambiguate`,
	} {
		if !strings.Contains(plan, want) {
			t.Fatalf("plan missing %q in %s", want, plan)
		}
	}
}

func TestBuildReadWithAggregateSelect(t *testing.T) {
	q := url.Values{}
	q.Set("select", "total:amount.sum()::text,project_id,count()")
	q.Set("order", "project_id.desc")
	query, err := BuildRead("public", "invoices", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`(sum("amount"))::text as "total"`,
		`"project_id"`,
		`count(*) as "count"`,
		`group by "project_id"`,
		`order by "project_id" desc`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}

	q.Set("select", "jsonb_col->>key::integer.sum()")
	q.Del("order")
	query, err = BuildRead("public", "trash_details", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `sum((to_jsonb("jsonb_col")->>'key')::integer) as "sum"`) {
		t.Fatalf("json path aggregate SQL = %s", query.SQL)
	}
}

func TestBuildReadWithPostgRESTCountAggregateForms(t *testing.T) {
	for _, tc := range []struct {
		selectParam string
		want        string
	}{
		{selectParam: "cnt:count()", want: `count(*) as "cnt"`},
		{selectParam: "count", want: `count(*) as "count"`},
	} {
		t.Run(tc.selectParam, func(t *testing.T) {
			q := url.Values{}
			q.Set("select", tc.selectParam)
			query, err := BuildRead("public", "entities", q, http.Header{}, http.MethodGet, Preferences{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(query.SQL, tc.want) {
				t.Fatalf("SQL missing %q in %s", tc.want, query.SQL)
			}
		})
	}
}

func TestBuildReadWithUpstreamFilterEdges(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("id", "eq(any).{3,4,5}")
	q.Set("body", "ilike(all).{%plan%,%greatness%}")
	q.Set("arr", "isdistinct.{1,2}")
	q.Set("not.or", "(status.eq.closed,and(priority.gt.10,priority.lt.20))")
	query, err := BuildRead("public", "articles", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`("id" = $`,
		`or "id" = $`,
		`("body" ilike $`,
		`and "body" ilike $`,
		`"arr" is distinct from $`,
		`not ("status" = $`,
		`("priority" > $`,
		`and "priority" < $`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if len(query.Args) != 9 {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestBuildReadWithUpstreamLogicParserEdges(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("and", "(id.eq.1,id.neq.2))")
	query, err := BuildRead("public", "entities", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `("id" = $1 and "id" <> $2)`) {
		t.Fatalf("SQL missing lenient logic expression: %s", query.SQL)
	}
	if !reflect.DeepEqual(query.Args, []any{"1", "2"}) {
		t.Fatalf("args = %#v", query.Args)
	}

	q = url.Values{}
	q.Set("or", "()")
	_, err = BuildRead("public", "entities", q, http.Header{}, http.MethodGet, Preferences{})
	var pgErr *Error
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected PostgREST parse error, got %#v", err)
	}
	if pgErr.Code != "PGRST100" ||
		pgErr.Message != `"failed to parse logic tree (())" (line 1, column 4)` ||
		pgErr.Details != `unexpected ")" expecting field name (* or [a..z0..9_$]), negation operator (not) or logic operator (and, or)` {
		t.Fatalf("empty logic err = %#v", pgErr)
	}
}

func TestBuildReadWithPostgRESTRangeOperatorNames(t *testing.T) {
	tests := []struct {
		filter string
		want   string
	}{
		{filter: "nxr.[4,7]", want: `"range" &< $1`},
		{filter: "nxl.[4,7]", want: `"range" &> $1`},
	}
	for _, tc := range tests {
		t.Run(tc.filter, func(t *testing.T) {
			q := url.Values{}
			q.Set("range", tc.filter)
			query, err := BuildRead("public", "ranges", q, http.Header{}, http.MethodGet, Preferences{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(query.SQL, tc.want) {
				t.Fatalf("SQL missing %q in %s", tc.want, query.SQL)
			}
		})
	}
}

func TestBuildReadWithPostgRESTFilterEdgeSemantics(t *testing.T) {
	q := url.Values{}
	q.Set("done", "is.FAlSe")
	q.Set("id", "in.()")
	query, err := BuildRead("public", "chores", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"done" is false`,
		`false`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}

	q = url.Values{}
	q.Set("id", "in.( ,3,4)")
	query, err = BuildRead("public", "chores", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	if len(query.Args) != 3 || query.Args[0] != "" || query.Args[1] != "3" || query.Args[2] != "4" {
		t.Fatalf("args = %#v", query.Args)
	}

	q = url.Values{}
	q.Set("name", `in.(\`)
	_, err = BuildRead("public", "w_or_wo_comma_names", q, http.Header{}, http.MethodGet, Preferences{})
	if err == nil {
		t.Fatal("expected malformed in list to fail")
	}
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Message != `"failed to parse filter (in.(\)" (line 1, column 6)` {
		t.Fatalf("malformed in err = %#v", err)
	}
}

func TestBuildReadRejectsEmbeddedSelect(t *testing.T) {
	q := url.Values{"select": []string{"id,owner(name)"}}
	_, err := BuildRead("public", "widgets", q, http.Header{}, http.MethodGet, Preferences{})
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST108" || pgErr.Message != "'owner' is not an embedded resource in this request" {
		t.Fatalf("embedded select err = %#v", err)
	}
}

func TestBuildReadSupportsIsNotNullFilter(t *testing.T) {
	q := url.Values{"a": []string{"is.NoT_NuLl"}, "b": []string{"not.is.not_null"}}
	query, err := BuildRead("public", "no_pk", q, http.Header{}, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatalf("BuildRead err = %#v", err)
	}
	if !strings.Contains(query.SQL, `"a" is not null`) {
		t.Fatalf("SQL missing is not null: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `not ("b" is not null)`) {
		t.Fatalf("SQL missing negated is not null: %s", query.SQL)
	}
}

func TestBuildReadRejectsEmbeddedFilterWithPGRST108(t *testing.T) {
	q := url.Values{"select": []string{"id"}, "owner.name": []string{"eq.acme"}}
	_, err := BuildRead("public", "widgets", q, http.Header{}, http.MethodGet, Preferences{})
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST108" || pgErr.Message != "'owner' is not an embedded resource in this request" {
		t.Fatalf("embedded filter err = %#v", err)
	}
}

func TestValidateRPCPostQueryFiltersUsesNativeFilterParseError(t *testing.T) {
	err := ValidateRPCPostQueryFilters(url.Values{"name": []string{"John"}})
	var pgErr *Error
	if !errors.As(err, &pgErr) {
		t.Fatalf("err = %#v", err)
	}
	if pgErr.Code != "PGRST100" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %#v", pgErr)
	}
	if pgErr.Message != `"failed to parse filter (John)" (line 1, column 1)` {
		t.Fatalf("message = %q", pgErr.Message)
	}
}

func TestBuildInsertWithMergeUpsert(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,name")
	q.Set("on_conflict", "id")
	prefs := Preferences{ReturnRepresentation: true, Resolution: "merge-duplicates"}
	query, err := BuildInsert("public", "widgets", []map[string]any{{"id": 1, "name": "demo"}}, q, prefs)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`insert into "public"."widgets" ("id","name") values ($1,$2)`,
		`on conflict ("id") do update set "name" = excluded."name"`,
		`returning "id","name"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildInsertWithMergeUpsertOnlyPrimaryKeyColumns(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("on_conflict", "id")
	prefs := Preferences{ReturnRepresentation: true, Resolution: "merge-duplicates"}
	query, err := BuildInsert("public", "only_pk", []map[string]any{{"id": 1}}, q, prefs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `on conflict ("id") do update set "id" = excluded."id"`) {
		t.Fatalf("sql = %s", query.SQL)
	}
	if strings.Contains(query.SQL, "do nothing") {
		t.Fatalf("only-pk merge must return conflicting rows: %s", query.SQL)
	}
}

func TestBuildUpdateWithColumnsMissingNull(t *testing.T) {
	q := url.Values{}
	q.Set("columns", "name,field_with_sep")
	q.Set("select", "id,name,field_with_sep")
	q.Set("id", "eq.3")
	query, err := BuildUpdate("public", "widgets", map[string]any{"name": "Tres"}, q, Preferences{ReturnRepresentation: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`update "public"."widgets" set "name" = $1,"field_with_sep" = $2 where "id" = $3 returning "id","name","field_with_sep"`,
		`select coalesce(json_agg(row_to_json(_postgrest_mutation)), '[]'::json), count(*) from _postgrest_mutation`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if len(query.Args) != 3 || query.Args[0] != "Tres" || query.Args[1] != nil || query.Args[2] != "3" {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestBuildUpdateWithMissingDefault(t *testing.T) {
	q := url.Values{}
	q.Set("columns", "name,field_with_sep")
	q.Set("select", "id,name,field_with_sep")
	q.Set("id", "eq.3")
	query, err := BuildUpdate("public", "widgets", map[string]any{"name": "Tres"}, q, Preferences{ReturnRepresentation: true, Missing: "default"})
	if err != nil {
		t.Fatal(err)
	}
	want := `update "public"."widgets" set "name" = $1,"field_with_sep" = default where "id" = $2 returning "id","name","field_with_sep"`
	if !strings.Contains(query.SQL, want) {
		t.Fatalf("sql missing %q in %s", want, query.SQL)
	}
	if len(query.Args) != 2 || query.Args[0] != "Tres" || query.Args[1] != "3" {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestBuildRPCSeparatesArgumentsFromFilters(t *testing.T) {
	q := url.Values{}
	q.Set("term", "abc")
	q.Set("id", "eq.1")
	q.Set("select", "id")
	query, err := BuildRPC("public", "search_widgets", q, http.Header{}, http.MethodGet, nil, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `select * from "public"."search_widgets"("term" => $1)`) {
		t.Fatalf("rpc source not built correctly: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `"id" = $2`) {
		t.Fatalf("rpc filter not built correctly: %s", query.SQL)
	}
	if len(query.Args) != 2 || query.Args[0] != "abc" || query.Args[1] != "1" {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestBuildRPCRepeatedArgumentSemantics(t *testing.T) {
	q := url.Values{"name": []string{"ignored", "world"}}
	query, err := BuildRPC("public", "sayhello", q, http.Header{}, http.MethodGet, nil, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."sayhello"("name" => $1)`) {
		t.Fatalf("rpc source not built correctly: %s", query.SQL)
	}
	if len(query.Args) != 1 || query.Args[0] != "world" {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestBuildRPCSplitsRepeatedArgumentAndResultFilters(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "get_projects_below",
		ReturnsSet: true,
		Params:     []RoutineParam{{Name: "id", Type: "integer", Required: true}},
	}}
	q := url.Values{"id": []string{"5", "gt.2"}, "select": []string{"id"}}
	query, err := BuildRPCWithPayload("public", "get_projects_below", q, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."get_projects_below"("id" => $1)`) {
		t.Fatalf("rpc source not built correctly: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `"id" > $2`) {
		t.Fatalf("rpc filter not built correctly: %s", query.SQL)
	}
	if len(query.Args) != 2 || query.Args[0] != "5" || query.Args[1] != "2" {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestBuildRPCVariadicRepeatedArguments(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "variadic_param",
		ReturnType: "text",
		Params:     []RoutineParam{{Name: "v", Type: "text[]", Variadic: true}},
	}}
	q := url.Values{"v": []string{"hi", "there"}}
	query, err := BuildRPCWithPayload("public", "variadic_param", q, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."variadic_param"(VARIADIC "v" => $1::text[])`) {
		t.Fatalf("variadic rpc source not built correctly: %s", query.SQL)
	}
	if len(query.Args) != 1 || !reflect.DeepEqual(query.Args[0], []string{"hi", "there"}) {
		t.Fatalf("args = %#v", query.Args)
	}

	query, err = BuildRPCWithPayload("public", "variadic_param", url.Values{}, http.Header{}, http.MethodPost, NamedRPCPayload(map[string]any{
		"v": []string{"from", "form"},
	}), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."variadic_param"(VARIADIC "v" => $1::text[])`) {
		t.Fatalf("form variadic rpc source not built correctly: %s", query.SQL)
	}
	if len(query.Args) != 1 || !reflect.DeepEqual(query.Args[0], []string{"from", "form"}) {
		t.Fatalf("form args = %#v", query.Args)
	}

	query, err = BuildRPCWithPayload("public", "variadic_param", url.Values{}, http.Header{}, http.MethodPost, NamedRPCPayload(map[string]any{
		"v": "hi",
	}), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(query.Args) != 1 || !reflect.DeepEqual(query.Args[0], []string{"hi"}) {
		t.Fatalf("single form arg = %#v", query.Args)
	}
}

func TestBuildRPCCastsAndNormalizesStructuredNamedArguments(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "varied_arguments",
		ReturnType: "json",
		Params: []RoutineParam{
			{Name: "arr", Type: "text[]", Required: true},
			{Name: "json", Type: "json", Required: false},
			{Name: "jsonb", Type: "jsonb", Required: false},
		},
	}}
	query, err := BuildRPCWithPayload("public", "varied_arguments", url.Values{}, http.Header{}, http.MethodPost, NamedRPCPayload(map[string]any{
		"arr":   []any{"a", "b", "c"},
		"json":  map[string]any{"some key": "some value"},
		"jsonb": map[string]any{"another key": []any{float64(1), float64(2), "3"}},
	}), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"arr" => $1`,
		`"json" => $2`,
		`"jsonb" => $3`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if len(query.Args) != 3 {
		t.Fatalf("args = %#v", query.Args)
	}
	if query.Args[0] != `{"a","b","c"}` {
		t.Fatalf("array arg = %#v", query.Args[0])
	}
	if query.Args[1] != `{"some key":"some value"}` {
		t.Fatalf("json arg = %#v", query.Args[1])
	}
	if query.Args[2] != `{"another key":[1,2,"3"]}` {
		t.Fatalf("jsonb arg = %#v", query.Args[2])
	}
}

func TestBuildRPCSingleOutParamWrapsObject(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "single_out_param",
		ReturnType: "integer",
		Params:     []RoutineParam{{Name: "num", Type: "integer", Required: true}},
		OutParams:  []RoutineParam{{Name: "num_plus_one", Type: "integer"}},
	}}
	query, err := BuildRPCWithPayload("public", "single_out_param", url.Values{"num": []string{"5"}}, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	want := `select json_build_object('num_plus_one', "public"."single_out_param"("num" => $1))::json`
	if query.SQL != want {
		t.Fatalf("sql = %s", query.SQL)
	}
}

func TestBuildRPCSetReturningOutParamsUsesRowObjects(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "single_column_table_return",
		ReturnsSet: true,
		ReturnType: "record",
		OutParams:  []RoutineParam{{Name: "a", Type: "text"}},
	}}
	query, err := BuildRPCWithPayload("public", "single_column_table_return", url.Values{}, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, ` as "single_column_table_return"`) {
		t.Fatalf("set-returning table output should not use scalar aggregation: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `from (select * from "public"."single_column_table_return"()) as _postgrest_source`) {
		t.Fatalf("table-return source sql = %s", query.SQL)
	}
}

func TestBuildRPCUsesSingleUnnamedRawPayload(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema: "public",
		Name:   "echo_json",
		Params: []RoutineParam{{Type: "jsonb", Required: true}},
	}}
	query, err := BuildRPCWithPayload(
		"public",
		"echo_json",
		url.Values{},
		http.Header{},
		http.MethodPost,
		RawRPCPayload("application/json", []byte(`{"A":1}`), map[string]any{"A": 1}),
		Preferences{},
		cache,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."echo_json"($1::jsonb)`) {
		t.Fatalf("raw json rpc sql = %s", query.SQL)
	}
	if len(query.Args) != 1 || query.Args[0] != `{"A":1}` {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestBuildRPCScalarSetAggregatesValues(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "overloaded",
		ReturnsSet: true,
		ReturnType: "integer",
	}}
	query, err := BuildRPCWithPayload("public", "overloaded", url.Values{}, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `json_agg(_postgrest_page."overloaded")`) {
		t.Fatalf("scalar set rpc should aggregate scalar values: %s", query.SQL)
	}
	if strings.Contains(query.SQL, "row_to_json") {
		t.Fatalf("scalar set rpc should not use row_to_json: %s", query.SQL)
	}
}

func TestBuildRPCFallsBackToNamedArgsWithoutUnnamedRawMatch(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema: "public",
		Name:   "named_json",
		Params: []RoutineParam{{Name: "data", Type: "json", Required: true}},
	}}
	query, err := BuildRPCWithPayload(
		"public",
		"named_json",
		url.Values{},
		http.Header{},
		http.MethodPost,
		RawRPCPayload("application/json", []byte(`{"data":{"A":1}}`), map[string]any{"data": map[string]any{"A": 1}}),
		Preferences{},
		cache,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."named_json"("data" => $1)`) {
		t.Fatalf("named json rpc sql = %s", query.SQL)
	}
}

func TestBuildRPCRawPayloadCastsByMediaType(t *testing.T) {
	tests := []struct {
		name      string
		mediaType string
		paramType string
		raw       []byte
		cast      string
		arg       any
	}{
		{name: "text", mediaType: "text/plain", paramType: "text", raw: []byte("hello"), cast: "text", arg: "hello"},
		{name: "xml", mediaType: "text/xml", paramType: "xml", raw: []byte("<note>hello</note>"), cast: "xml", arg: "<note>hello</note>"},
		{name: "bytea", mediaType: "application/octet-stream", paramType: "bytea", raw: []byte{0, 1, 2, 255}, cast: "bytea", arg: []byte{0, 1, 2, 255}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cache := NewSchemaCache("public")
			cache.Routines = []Routine{{
				Schema: "public",
				Name:   "echo_raw",
				Params: []RoutineParam{{Type: tc.paramType, Required: true}},
			}}
			query, err := BuildRPCWithPayload(
				"public",
				"echo_raw",
				url.Values{},
				http.Header{},
				http.MethodPost,
				RawRPCPayload(tc.mediaType, tc.raw, nil),
				Preferences{},
				cache,
			)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(query.SQL, `"public"."echo_raw"($1::`+tc.cast+`)`) {
				t.Fatalf("raw rpc sql = %s", query.SQL)
			}
			if len(query.Args) != 1 || !reflect.DeepEqual(query.Args[0], tc.arg) {
				t.Fatalf("args = %#v", query.Args)
			}
		})
	}
}

func TestBuildRPCOverloadPrefersNamedThenRawFallback(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{
		{Schema: "public", Name: "overloaded", ReturnType: "json", Params: []RoutineParam{{Type: "json", Required: true}}},
		{Schema: "public", Name: "overloaded", ReturnType: "integer"},
		{Schema: "public", Name: "overloaded", ReturnType: "integer", Params: []RoutineParam{{Name: "x", Type: "integer", Required: true}, {Name: "y", Type: "integer", Required: true}}},
	}
	tests := []struct {
		name string
		body RPCPayload
		want string
	}{
		{
			name: "empty json object uses no arg overload",
			body: RawRPCPayload("application/json", []byte(`{}`), map[string]any{}),
			want: `"public"."overloaded"()`,
		},
		{
			name: "named json object uses named overload",
			body: RawRPCPayload("application/json", []byte(`{"x":1,"y":2}`), map[string]any{"x": 1, "y": 2}),
			want: `"public"."overloaded"("x" => $1,"y" => $2)`,
		},
		{
			name: "unknown json object falls back to single unnamed json",
			body: RawRPCPayload("application/json", []byte(`{"A":1}`), map[string]any{"A": 1}),
			want: `"public"."overloaded"($1::json)`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			query, err := BuildRPCWithPayload("public", "overloaded", url.Values{}, http.Header{}, http.MethodPost, tc.body, Preferences{}, cache)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(query.SQL, tc.want) {
				t.Fatalf("sql missing %q in %s", tc.want, query.SQL)
			}
		})
	}
}

func TestBuildRPCAmbiguousRawJSONOverloadsUsePGRST203(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{
		{Schema: "public", Name: "overloaded", ReturnType: "json", Params: []RoutineParam{{Type: "json", Required: true}}},
		{Schema: "public", Name: "overloaded", ReturnType: "jsonb", Params: []RoutineParam{{Type: "jsonb", Required: true}}},
	}
	_, err := BuildRPCWithPayload(
		"public",
		"overloaded",
		url.Values{},
		http.Header{},
		http.MethodPost,
		RawRPCPayload("application/json", []byte(`{"A":1}`), map[string]any{"A": 1}),
		Preferences{},
		cache,
	)
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST203" || pgErr.Status != http.StatusMultipleChoices {
		t.Fatalf("err = %#v", err)
	}
	if !strings.Contains(pgErr.Message, `public.overloaded( => json)`) || !strings.Contains(pgErr.Message, `public.overloaded( => jsonb)`) {
		t.Fatalf("message = %s", pgErr.Message)
	}
}

func TestBuildRPCRoutineTableOIDCollisionStillCallsRoutine(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Tables[cacheKey("public", "collision_test_table")] = Table{OID: 42, Schema: "public", Name: "collision_test_table"}
	cache.Routines = []Routine{{
		OID:        42,
		Schema:     "public",
		Name:       "collision_test_func",
		ReturnType: "integer",
		Params:     []RoutineParam{{Name: "id", Type: "integer", Required: true}},
	}}
	query, err := BuildRPCWithPayload(
		"public",
		"collision_test_func",
		url.Values{"id": []string{"1"}},
		http.Header{},
		http.MethodGet,
		NamedRPCPayload(nil),
		Preferences{},
		cache,
	)
	if err != nil {
		t.Fatalf("BuildRPCWithPayload err = %#v", err)
	}
	if !strings.Contains(query.SQL, `"public"."collision_test_func"("id" => $1)`) {
		t.Fatalf("SQL = %s", query.SQL)
	}
}

func TestBuildRPCDuplicateRoutineOIDDefinitionsAreDeduped(t *testing.T) {
	cache := NewSchemaCache("public")
	routine := Routine{
		OID:        42,
		Schema:     "public",
		Name:       "collision_test_func",
		ReturnType: "integer",
		Params:     []RoutineParam{{Name: "id", Type: "integer", Required: true}},
	}
	cache.Routines = []Routine{routine, routine}
	query, err := BuildRPCWithPayload(
		"public",
		"collision_test_func",
		url.Values{"id": []string{"1"}},
		http.Header{},
		http.MethodGet,
		NamedRPCPayload(nil),
		Preferences{},
		cache,
	)
	if err != nil {
		t.Fatalf("BuildRPCWithPayload err = %#v", err)
	}
	if !strings.Contains(query.SQL, `"public"."collision_test_func"("id" => $1)`) {
		t.Fatalf("SQL = %s", query.SQL)
	}
}

func TestBuildRPCAmbiguousCandidatesUseNativeStableOrder(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{
		{Schema: "public", Name: "overloaded_same_args", ReturnType: "text", Params: []RoutineParam{{Name: "arg", Type: "text", Required: false}, {Name: "num", Type: "integer", Required: false}}},
		{Schema: "public", Name: "overloaded_same_args", ReturnType: "xml", Params: []RoutineParam{{Name: "arg", Type: "xml", Required: false}}},
		{Schema: "public", Name: "overloaded_same_args", ReturnType: "integer", Params: []RoutineParam{{Name: "arg", Type: "integer", Required: false}}},
	}
	_, err := BuildRPCWithPayload(
		"public",
		"overloaded_same_args",
		url.Values{"arg": []string{"value"}},
		http.Header{},
		http.MethodGet,
		NamedRPCPayload(nil),
		Preferences{},
		cache,
	)
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST203" {
		t.Fatalf("err = %#v", err)
	}
	want := "Could not choose the best candidate function between: public.overloaded_same_args(arg => integer), public.overloaded_same_args(arg => xml), public.overloaded_same_args(arg => text, num => integer)"
	if pgErr.Message != want {
		t.Fatalf("message = %s", pgErr.Message)
	}
}

func TestBuildRPCNoMatchingSignatureUsesPostgREST202(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "sayhello",
		ReturnType: "text",
		Params:     []RoutineParam{{Name: "name", Type: "text", Required: true}},
	}}
	_, err := BuildRPCWithPayload("public", "sayhello", url.Values{"nam": []string{"Peter"}}, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	var pgErr *Error
	if !errors.As(err, &pgErr) {
		t.Fatalf("err = %#v", err)
	}
	if pgErr.Code != "PGRST202" || pgErr.Status != http.StatusNotFound {
		t.Fatalf("err = %#v", pgErr)
	}
	if pgErr.Message != "Could not find the function public.sayhello(nam) in the schema cache" {
		t.Fatalf("message = %q", pgErr.Message)
	}
	if pgErr.Details != "Searched for the function public.sayhello with parameter nam, but no matches were found in the schema cache." {
		t.Fatalf("details = %#v", pgErr.Details)
	}
	if pgErr.Hint != "Perhaps you meant to call the function public.sayhello(name)" {
		t.Fatalf("hint = %#v", pgErr.Hint)
	}
}

func TestBuildRPCRawPayloadNotFoundUsesPostgREST202(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "unnamed_int_param",
		ReturnType: "integer",
		Params:     []RoutineParam{{Type: "integer", Required: true}},
	}, {
		Schema:     "public",
		Name:       "unnamed_text_param",
		ReturnType: "text",
		Params:     []RoutineParam{{Type: "text", Required: true}},
	}}
	_, err := BuildRPCWithPayload("public", "unnamed_int_param", url.Values{}, http.Header{}, http.MethodPost, RawRPCPayload("application/json", []byte(`{"x":1,"y":2}`), map[string]any{"x": float64(1), "y": float64(2)}), Preferences{}, cache)
	var pgErr *Error
	if !errors.As(err, &pgErr) {
		t.Fatalf("err = %#v", err)
	}
	if pgErr.Code != "PGRST202" || pgErr.Status != http.StatusNotFound {
		t.Fatalf("err = %#v", pgErr)
	}
	if pgErr.Message != "Could not find the function public.unnamed_int_param(x, y) in the schema cache" {
		t.Fatalf("message = %q", pgErr.Message)
	}
	if pgErr.Details != "Searched for the function public.unnamed_int_param with parameters x, y or with a single unnamed json/jsonb parameter, but no matches were found in the schema cache." {
		t.Fatalf("details = %#v", pgErr.Details)
	}
	if pgErr.Hint != "Perhaps you meant to call the function public.unnamed_text_param" {
		t.Fatalf("hint = %#v", pgErr.Hint)
	}
}

func TestBuildRPCNamedJSONRawObjectNotFoundDoesNotUseSimilarUnnamedHint(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "named_json_param",
		ReturnType: "json",
		Params:     []RoutineParam{{Name: "data", Type: "json", Required: true}},
	}, {
		Schema:     "public",
		Name:       "unnamed_json_param",
		ReturnType: "json",
		Params:     []RoutineParam{{Type: "json", Required: true}},
	}}
	_, err := BuildRPCWithPayload("public", "named_json_param", url.Values{}, http.Header{}, http.MethodPost, RawRPCPayload("application/json", []byte(`{"A":1,"B":2,"C":3}`), map[string]any{"A": float64(1), "B": float64(2), "C": float64(3)}), Preferences{}, cache)
	var pgErr *Error
	if !errors.As(err, &pgErr) {
		t.Fatalf("err = %#v", err)
	}
	if pgErr.Code != "PGRST202" || pgErr.Status != http.StatusNotFound {
		t.Fatalf("err = %#v", pgErr)
	}
	if pgErr.Message != "Could not find the function public.named_json_param(A, B, C) in the schema cache" {
		t.Fatalf("message = %q", pgErr.Message)
	}
	if pgErr.Hint != nil {
		t.Fatalf("hint = %#v", pgErr.Hint)
	}
}

func TestBuildRPCUnknownFunctionHintsFunctionishName(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{{
		Schema:     "public",
		Name:       "collision_test_func",
		ReturnType: "integer",
		Params:     []RoutineParam{{Name: "id", Type: "integer", Required: true}},
	}, {
		Schema:     "public",
		Name:       "quotedFunction",
		ReturnType: "json",
		Params:     []RoutineParam{{Name: "user", Type: "text", Required: true}},
	}}
	_, err := BuildRPCWithPayload("public", "fakefunc", url.Values{}, http.Header{}, http.MethodPost, RawRPCPayload("application/json", []byte(`{}`), map[string]any{}), Preferences{}, cache)
	var pgErr *Error
	if !errors.As(err, &pgErr) {
		t.Fatalf("err = %#v", err)
	}
	if pgErr.Code != "PGRST202" || pgErr.Status != http.StatusNotFound {
		t.Fatalf("err = %#v", pgErr)
	}
	if pgErr.Hint != "Perhaps you meant to call the function public.quotedFunction" {
		t.Fatalf("hint = %#v", pgErr.Hint)
	}
}

func TestBuildRPCMatchesDefaultParameters(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Routines = []Routine{
		{Schema: "public", Name: "overloaded_default", ReturnType: "text", Params: []RoutineParam{{Name: "opt_param", Type: "text", Required: false}}},
		{Schema: "public", Name: "overloaded_default", ReturnType: "jsonb", Params: []RoutineParam{{Name: "must_param", Type: "integer", Required: true}}},
		{Schema: "public", Name: "overloaded_default", ReturnType: "text", Params: []RoutineParam{{Name: "a", Type: "integer", Required: true}, {Name: "opt_param", Type: "text", Required: false}}},
		{Schema: "public", Name: "overloaded_default", ReturnType: "jsonb", Params: []RoutineParam{{Name: "a", Type: "integer", Required: true}, {Name: "must_param", Type: "integer", Required: true}}},
	}
	tests := []struct {
		name string
		body RPCPayload
		want string
	}{
		{
			name: "all default parameter omitted",
			body: RawRPCPayload("application/json", []byte(`{}`), map[string]any{}),
			want: `"public"."overloaded_default"()`,
		},
		{
			name: "one required with trailing default omitted",
			body: RawRPCPayload("application/json", []byte(`{"a":4}`), map[string]any{"a": 4}),
			want: `"public"."overloaded_default"("a" => $1)`,
		},
		{
			name: "single required parameter",
			body: RawRPCPayload("application/json", []byte(`{"must_param":1}`), map[string]any{"must_param": 1}),
			want: `"public"."overloaded_default"("must_param" => $1)`,
		},
		{
			name: "all required parameters",
			body: RawRPCPayload("application/json", []byte(`{"a":2,"must_param":4}`), map[string]any{"a": 2, "must_param": 4}),
			want: `"public"."overloaded_default"("a" => $1,"must_param" => $2)`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			query, err := BuildRPCWithPayload("public", "overloaded_default", url.Values{}, http.Header{}, http.MethodPost, tc.body, Preferences{}, cache)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(query.SQL, tc.want) {
				t.Fatalf("sql missing %q in %s", tc.want, query.SQL)
			}
		})
	}
}

func TestRangeHeader(t *testing.T) {
	h := http.Header{"Range": []string{"items=5-9"}}
	query, err := BuildRead("public", "widgets", nil, h, http.MethodGet, Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	if !query.Range.Requested || query.Range.Offset != 5 || query.Range.Limit == nil || *query.Range.Limit != 5 {
		t.Fatalf("range = %#v", query.Range)
	}
	if !strings.Contains(query.SQL, "limit 5 offset 5") {
		t.Fatalf("range not applied in sql: %s", query.SQL)
	}
}
