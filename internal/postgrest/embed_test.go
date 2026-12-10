package postgrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func testCache() *SchemaCache {
	cache := NewSchemaCache("public")
	cache.Tables["public.projects"] = Table{
		Schema:     "public",
		Name:       "projects",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "name", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.tasks"] = Table{
		Schema:     "public",
		Name:       "tasks",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "project_id", Type: "integer"},
			{Name: "title", Type: "text"},
			{Name: "search_vector", Type: "tsvector", UDTName: "tsvector"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.tags"] = Table{
		Schema:     "public",
		Name:       "tags",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "name", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.task_tags"] = Table{
		Schema:     "public",
		Name:       "task_tags",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []Column{
			{Name: "task_id", Type: "integer"},
			{Name: "tag_id", Type: "integer"},
		},
		PrimaryKey: []string{"task_id", "tag_id"},
	}
	cache.Tables["public.only_pk"] = Table{
		Schema:     "public",
		Name:       "only_pk",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []Column{
			{Name: "id", Type: "integer"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Relationships["public.projects"] = []Relationship{{
		Constraint:    "tasks_project_id_fkey",
		SourceSchema:  "public",
		SourceTable:   "projects",
		TargetSchema:  "public",
		TargetTable:   "tasks",
		SourceColumns: []string{"id"},
		TargetColumns: []string{"project_id"},
		ToOne:         false,
	}}
	cache.Relationships["public.tasks"] = []Relationship{
		{
			Constraint:    "tasks_project_id_fkey",
			SourceSchema:  "public",
			SourceTable:   "tasks",
			TargetSchema:  "public",
			TargetTable:   "projects",
			SourceColumns: []string{"project_id"},
			TargetColumns: []string{"id"},
			ToOne:         true,
		},
		{
			Constraint:    "tasks_tags_m2m",
			SourceSchema:  "public",
			SourceTable:   "tasks",
			TargetSchema:  "public",
			TargetTable:   "tags",
			SourceColumns: []string{"id"},
			TargetColumns: []string{"id"},
			ToOne:         false,
			Junction: &Junction{
				Schema:        "public",
				Table:         "task_tags",
				SourceColumns: []string{"id"},
				TargetColumns: []string{"id"},
				SourceFKCols:  []string{"task_id"},
				TargetFKCols:  []string{"tag_id"},
			},
		},
	}
	cache.Routines = []Routine{{
		Schema:           "public",
		Name:             "search_tasks",
		Volatility:       "stable",
		ReturnsSet:       true,
		ReturnType:       "tasks",
		ReturnTypeSchema: "public",
		Params:           []RoutineParam{{Name: "term", Type: "text", Required: true}},
	}}
	cache.MediaHandlers["public.tasks|text/plain"] = MediaHandler{
		Schema:        "public",
		Name:          "tasks_plain",
		TargetSchema:  "public",
		TargetName:    "tasks",
		MediaType:     "text/plain",
		ResolvedType:  "text/plain",
		MediaSchema:   "public",
		MediaTypeName: "text/plain",
	}
	cache.MediaHandlers["public.welcome|text/plain"] = MediaHandler{
		Schema:        "public",
		Name:          "text/plain",
		TargetSchema:  "public",
		TargetName:    "welcome",
		MediaType:     "text/plain",
		ResolvedType:  "text/plain",
		MediaSchema:   "public",
		MediaTypeName: "text/plain",
		Scalar:        true,
	}
	cache.MediaHandlers["*.*|application/vnd.any"] = MediaHandler{
		Schema:        "public",
		Name:          "any_media",
		TargetSchema:  "pg_catalog",
		TargetName:    "anyelement",
		MediaType:     "application/vnd.any",
		ResolvedType:  "application/vnd.any",
		MediaSchema:   "public",
		MediaTypeName: "application/vnd.any",
		AnyElement:    true,
	}
	return cache
}

func dataRepresentationTestCache() *SchemaCache {
	cache := testCache()
	cache.Tables["public.datarep_todos"] = Table{
		Schema:     "public",
		Name:       "datarep_todos",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "label_color", Type: "integer", NominalType: "color", UDTSchema: "public", UDTName: "color"},
			{Name: "due_at", Type: "timestamp with time zone", NominalType: "isodate", UDTSchema: "public", UDTName: "isodate"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.datarep_next_two_todos"] = Table{
		Schema: "public",
		Name:   "datarep_next_two_todos",
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "first_item_id", Type: "integer"},
			{Name: "name", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Relationships["public.datarep_next_two_todos"] = []Relationship{{
		Constraint:    "datarep_next_two_todos_first_item_id_fkey",
		SourceSchema:  "public",
		SourceTable:   "datarep_next_two_todos",
		TargetSchema:  "public",
		TargetTable:   "datarep_todos",
		SourceColumns: []string{"first_item_id"},
		TargetColumns: []string{"id"},
		ToOne:         true,
	}}
	cache.Representations[representationKey("color", "json")] = DataRepresentation{SourceType: "color", TargetType: "json", Function: `"json"`}
	cache.Representations[representationKey("text", "color")] = DataRepresentation{SourceType: "text", TargetType: "color", Function: "color"}
	cache.Representations[representationKey("isodate", "json")] = DataRepresentation{SourceType: "isodate", TargetType: "json", Function: `"json"`}
	return cache
}

func TestBuildReadWithDataRepresentations(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,clr:label_color::text")
	q.Set("label_color", "in.(000100,01E240)")
	query, err := BuildReadWithCache("public", "datarep_todos", q, http.Header{}, http.MethodGet, Preferences{}, dataRepresentationTestCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`("json"("label_color"))::text as "clr"`,
		`"label_color" in (color($1),color($2))`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadStarExpandsDataRepresentations(t *testing.T) {
	q := url.Values{}
	q.Set("select", "*")
	query, err := BuildReadWithCache("public", "datarep_todos", q, http.Header{}, http.MethodGet, Preferences{}, dataRepresentationTestCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"id","json"("label_color") as "label_color","json"("due_at") as "due_at"`,
		`from (select * from "public"."datarep_todos") as _postgrest_source`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildEmbeddedReadWithDataRepresentations(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,datarep_todos(label_color,due_at)")
	q.Set("datarep_todos.label_color", "neq.000100")
	query, err := BuildReadWithCache("public", "datarep_next_two_todos", q, http.Header{}, http.MethodGet, Preferences{}, dataRepresentationTestCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"json"(_rel_1_datarep_todos."label_color") as "label_color"`,
		`"json"(_rel_1_datarep_todos."due_at") as "due_at"`,
		`_rel_1_datarep_todos."label_color" <> color($1)`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithToManyEmbedding(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,name,tasks(id,title)")
	q.Set("tasks.order", "id.desc")
	q.Set("tasks.limit", "5")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`left join lateral`,
		`json_agg(_embed_0_tasks)`,
		`from "public"."tasks" as _rel_1_tasks`,
		`_rel_1_tasks."project_id" = _root."id"`,
		`order by _rel_1_tasks."id" desc`,
		`limit 5`,
		`as "tasks"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithLegacyEmbeddedCountSelect(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,tasks(count)'")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`count(*) as "count"`,
		`as "tasks"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithToManyEmbeddingMaxRows(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,name,tasks(id,title)")
	q.Set("tasks.order", "id.desc")
	query, err := BuildReadWithCacheMaxRows("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`order by _rel_1_tasks."id" desc limit 1`,
		`from "public"."tasks" as _rel_1_tasks`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}

	q.Set("tasks.limit", "5")
	query, err = BuildReadWithCacheMaxRows("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `limit 2`) || strings.Contains(query.SQL, `limit 5`) {
		t.Fatalf("embedded max rows did not cap explicit child limit: %s", query.SQL)
	}

	q.Set("tasks.limit", "1")
	query, err = BuildReadWithCacheMaxRows("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `limit 1`) || strings.Contains(query.SQL, `limit 2`) {
		t.Fatalf("embedded max rows should preserve lower explicit limit: %s", query.SQL)
	}
}

func TestBuildReadWithToManyEmbeddingAndInnerJoin(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,name,tasks!inner(id,title)")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`inner join lateral`,
		`true as "_exists"`,
		`having count(*) > 0`,
		`on _embed_0_tasks."_exists"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithEmptyEmbedding(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,name,tasks()")
	q.Set("tasks", "is.null")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`select coalesce(json_agg(_postgrest_page), '[]'::json) from (select _root."id",_root."name"`,
		`left join lateral`,
		`select 1 from "public"."tasks" as _rel_1_tasks where _rel_1_tasks."project_id" = _root."id"`,
		`_embed_0_tasks."_exists" is not true`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if strings.Contains(query.PageSQL, ` as "tasks"`) {
		t.Fatalf("empty embed should not be selected: %s", query.PageSQL)
	}
}

func TestBuildReadWithEmptySpreadEmbedding(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,...tasks()")
	q.Set("tasks", "not.is.null")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`left join lateral`,
		`select exists(select 1 from "public"."tasks" as _rel_1_tasks where _rel_1_tasks."project_id" = _root."id" limit 1) as "_exists"`,
		`_spread_0_tasks."_exists" is true`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if strings.Contains(query.PageSQL, ` as "tasks"`) {
		t.Fatalf("empty spread should not be selected: %s", query.PageSQL)
	}
}

func TestBuildReadWithEmbedNullFilters(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,name,tasks(id,title)")
	q.Set("tasks", "is.null")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{Count: "exact"}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`left join lateral`,
		`_embed_0_tasks."_exists" is not true`,
		`count(*) > 0 as "_exists"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if !strings.Contains(query.CountSQL, `where not (exists(select 1 from "public"."tasks" as _rel_1_tasks where _rel_1_tasks."project_id" = _root."id"))`) {
		t.Fatalf("count sql missing native-style anti-exists in %s", query.CountSQL)
	}
	if strings.Contains(query.SQL, `_root."tasks"`) || strings.Contains(query.CountSQL, `_root."tasks"`) {
		t.Fatalf("embedded null filter was treated as a root column: sql=%s count=%s", query.SQL, query.CountSQL)
	}

	q.Set("tasks", "not.is.null")
	query, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{Count: "exact"}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`select count(*) from (select 1 from "public"."projects" as _root where exists(select 1 from "public"."tasks" as _rel_1_tasks where _rel_1_tasks."project_id" = _root."id"))`,
	} {
		if !strings.Contains(query.CountSQL, want) {
			t.Fatalf("count sql missing %q in %s", want, query.CountSQL)
		}
	}
	if !strings.Contains(query.ExplainSQL, `explain (format json) select 1 from "public"."projects" as _root where exists(select 1 from "public"."tasks" as _rel_1_tasks where _rel_1_tasks."project_id" = _root."id")`) {
		t.Fatalf("explain sql = %s", query.ExplainSQL)
	}
	if strings.Contains(query.ExplainSQL, " order by ") {
		t.Fatalf("explain count should ignore range/order: %s", query.ExplainSQL)
	}
}

func TestBuildReadWithSpreadNullFilters(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,...tasks(title)")
	q.Set("tasks", "not.is.null")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`coalesce(json_agg(_spread_0_tasks_rows."title"), '[]'::json) as "title"`,
		`count(*) > 0 as "_exists"`,
		`_spread_0_tasks."_exists" is true`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithNestedEmbeddedLogicAndJSONPath(t *testing.T) {
	cache := testCache()
	cache.Tables["public.tasks"] = Table{
		Schema:     "public",
		Name:       "tasks",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "project_id", Type: "integer"},
			{Name: "title", Type: "text"},
			{Name: "metadata", Type: "jsonb"},
		},
		PrimaryKey: []string{"id"},
	}
	q := url.Values{}
	q.Set("select", "id,tasks(id,metadata->>status,tags(id,name))")
	q.Set("tasks.or", "(metadata->>status.eq.open,title.ilike.*ship*)")
	q.Set("tasks.tags.not.or", "(name.eq.archived,name.eq.internal)")
	q.Set("tasks.tags.order", "name.desc")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`_rel_1_tasks."metadata"->>'status' as "status"`,
		`(_rel_1_tasks."metadata"->>'status' = $1 or _rel_1_tasks."title" ilike $2)`,
		`not (_rel_2_tags."name" = $3 or _rel_2_tags."name" = $4)`,
		`order by _rel_2_tags."name" desc`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithEmbeddedAggregate(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,tasks(count(),id.max())")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`count(*) as "count"`,
		`max(_rel_1_tasks."id") as "max"`,
		`json_agg(_embed_0_tasks)`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithToOneEmbeddingAndInnerJoin(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,title,projects!inner(id,name)")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`inner join lateral`,
		`row_to_json`,
		`from "public"."projects" as _rel_1_projects`,
		`_rel_1_projects."id" = _root."project_id"`,
		`as "projects"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithManyToManyEmbedding(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,tags(id,name)")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`join "public"."task_tags" as _jn_1_task_tags`,
		`_rel_1_tags."id" = _jn_1_task_tags."tag_id"`,
		`_jn_1_task_tags."task_id" = _root."id"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithComputedRelationship(t *testing.T) {
	cache := testCache()
	cache.Relationships["public.projects"] = append(cache.Relationships["public.projects"], Relationship{
		Constraint:     "project_task_summary",
		SourceSchema:   "public",
		SourceTable:    "projects",
		TargetSchema:   "public",
		TargetTable:    "tasks",
		ToOne:          false,
		Computed:       true,
		FunctionSchema: "public",
		FunctionName:   "project_task_summary",
	})
	q := url.Values{}
	q.Set("select", "id,project_task_summary(id,title)")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."project_task_summary"((_root.*)::"public"."projects") as _rel_1_project_task_summary`) {
		t.Fatalf("computed relationship not planned: %s", query.SQL)
	}

	q.Set("select", "id,tasks(id,title)")
	query, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `from "public"."tasks" as _rel_1_tasks`) {
		t.Fatalf("ordinary relationship should still target table: %s", query.SQL)
	}
}

func TestBuildReadWithComputedRelationshipToOne(t *testing.T) {
	cache := testCache()
	cache.Relationships["public.projects"] = append(cache.Relationships["public.projects"], Relationship{
		Constraint:     "project_primary_task",
		SourceSchema:   "public",
		SourceTable:    "projects",
		TargetSchema:   "public",
		TargetTable:    "tasks",
		ToOne:          true,
		Computed:       true,
		FunctionSchema: "public",
		FunctionName:   "project_primary_task",
	})
	q := url.Values{}
	q.Set("select", "id,project_primary_task(id,title)")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"public"."project_primary_task"((_root.*)::"public"."projects") as _rel_1_project_primary_task`) {
		t.Fatalf("computed relationship not planned: %s", query.SQL)
	}
	if strings.Contains(query.SQL, "json_agg(row_to_json(_embed_1_project_primary_task_page))") {
		t.Fatalf("to-one computed relationship should not aggregate as an array: %s", query.SQL)
	}
}

func TestSchemaCacheErrorsUsePostgRESTCodes(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	_, err := BuildReadWithCache("public", "missing", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST205" || pgErr.Status != http.StatusNotFound {
		t.Fatalf("missing table err = %#v", err)
	}

	_, err = BuildReadWithCache("public", "projectx", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Hint != "Perhaps you meant the table 'public.projects'" {
		t.Fatalf("similar table hint err = %#v", err)
	}

	_, err = BuildReadWithCache("public", "projecxx", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Hint != "Perhaps you meant the table 'public.projects'" {
		t.Fatalf("threshold table hint err = %#v", err)
	}

	_, err = BuildReadWithCache("public", "projxxxx", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Hint != nil {
		t.Fatalf("distant table hint err = %#v", err)
	}

	q.Set("select", "id,missing(id)")
	_, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST200" {
		t.Fatalf("missing relationship err = %#v", err)
	}

	cache := testCache()
	cache.Relationships["public.projects"] = append(cache.Relationships["public.projects"], cache.Relationships["public.projects"][0])
	q.Set("select", "id,tasks(id)")
	_, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST201" || pgErr.Status != http.StatusMultipleChoices {
		t.Fatalf("ambiguous relationship err = %#v", err)
	}
}

func TestBuildReadWithCacheQualifiesNoEmbedMissingColumns(t *testing.T) {
	cache := testCache()

	_, err := BuildReadWithCache("public", "tasks", url.Values{"select": []string{"id,banana"}}, http.Header{}, http.MethodGet, Preferences{}, cache)
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "42703" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("missing select err = %#v", err)
	}
	if pgErr.Message != "column tasks.banana does not exist" {
		t.Fatalf("message = %q", pgErr.Message)
	}

	_, err = BuildReadWithCache("public", "tasks", url.Values{"select": []string{"id"}, "always_false": []string{"is.false"}}, http.Header{}, http.MethodGet, Preferences{}, cache)
	if !errors.As(err, &pgErr) || pgErr.Code != "42703" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("missing filter err = %#v", err)
	}
	if pgErr.Message != "column tasks.always_false does not exist" {
		t.Fatalf("message = %q", pgErr.Message)
	}
}

func TestFindRelationshipReportsAmbiguousDirectTargetAndJunction(t *testing.T) {
	cache := testCache()
	cache.Relationships["public.projects"] = append(cache.Relationships["public.projects"], Relationship{
		Constraint:    "project_task_links_project_id_fkey_project_task_links_task_id_fkey",
		SourceSchema:  "public",
		SourceTable:   "projects",
		TargetSchema:  "public",
		TargetTable:   "tasks",
		SourceColumns: []string{"id"},
		TargetColumns: []string{"id"},
		ToOne:         false,
		Junction: &Junction{
			Schema:           "public",
			Table:            "project_task_links",
			SourceConstraint: "project_task_links_project_id_fkey",
			TargetConstraint: "project_task_links_task_id_fkey",
			SourceColumns:    []string{"id"},
			TargetColumns:    []string{"id"},
			SourceFKCols:     []string{"project_id"},
			TargetFKCols:     []string{"task_id"},
		},
	})

	_, err := cache.FindRelationship("public", "projects", "tasks")
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST201" || pgErr.Status != http.StatusMultipleChoices {
		t.Fatalf("expected ambiguous relationship error, got %#v", err)
	}
	if !strings.Contains(fmt.Sprint(pgErr.Hint), "'tasks!project_task_links'") {
		t.Fatalf("unexpected hint = %#v", pgErr.Hint)
	}
}

func TestFindRelationshipSkipsHiddenTargetsAndHintsVisibleParent(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Tables["public.car_models"] = Table{Schema: "public", Name: "car_models"}
	cache.Tables["public.car_model_sales"] = Table{Schema: "public", Name: "car_model_sales"}
	cache.Relationships["public.car_models"] = []Relationship{
		{
			Constraint:    "car_model_sales_car_model_fkey",
			SourceSchema:  "public",
			SourceTable:   "car_models",
			TargetSchema:  "public",
			TargetTable:   "car_model_sales",
			SourceColumns: []string{"name", "year"},
			TargetColumns: []string{"car_model_name", "car_model_year"},
		},
		{
			Constraint:    "car_model_sales_202101_car_model_fkey",
			SourceSchema:  "public",
			SourceTable:   "car_models",
			TargetSchema:  "public",
			TargetTable:   "car_model_sales_202101",
			SourceColumns: []string{"name", "year"},
			TargetColumns: []string{"car_model_name", "car_model_year"},
		},
	}

	_, err := cache.FindRelationship("public", "car_models", "car_model_sales_202101")
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST200" {
		t.Fatalf("expected PGRST200, got %#v", err)
	}
	if pgErr.Hint != "Perhaps you meant 'car_model_sales' instead of 'car_model_sales_202101'." {
		t.Fatalf("hint = %#v", pgErr.Hint)
	}
}

func TestBuildPutWithCache(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,title")
	q.Set("id", "eq.10")
	query, err := BuildPutWithCache("public", "tasks", map[string]any{"id": float64(10), "project_id": float64(1), "title": "updated"}, q, Preferences{ReturnRepresentation: true}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`insert into "public"."tasks" ("id","project_id","title") SELECT pgrst_body."id" as "id", pgrst_body."project_id" as "project_id", pgrst_body."title" as "title"`,
		`json_to_recordset`,
		`on conflict ("id") do update set "project_id" = excluded."project_id","title" = excluded."title"`,
		`set_config('pgrst.inserted'`,
		`returning "id", "title"`,
		`select _root."id",_root."title" from _postgrest_mutation as _root`,
		`select count(*) from "public"."tasks" where "id" = $1`,
	} {
		if !strings.Contains(query.SQL+"\n"+query.ExistsSQL, want) {
			t.Fatalf("query missing %q in sql=%s exists=%s", want, query.SQL, query.ExistsSQL)
		}
	}
	if len(query.ExistsArgs) != 1 || query.ExistsArgs[0] != "10" {
		t.Fatalf("exists args = %#v", query.ExistsArgs)
	}
}

func TestBuildPutWithCacheOnlyPrimaryKeyTable(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("id", "eq.10")
	query, err := BuildPutWithCache("public", "only_pk", map[string]any{"id": float64(10)}, q, Preferences{ReturnRepresentation: true}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `on conflict ("id") do update set "id" = excluded."id"`) ||
		!strings.Contains(query.SQL, `set_config('pgrst.inserted'`) ||
		!strings.Contains(query.SQL, `returning "id"`) {
		t.Fatalf("only-pk put sql = %s", query.SQL)
	}
}

func TestBuildInsertWithCacheDefaultsUpsertConflictToPrimaryKey(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	query, err := BuildInsertWithCache("public", "only_pk", []map[string]any{{"id": float64(1)}, {"id": float64(2)}}, q, Preferences{ReturnRepresentation: true, Resolution: "merge-duplicates"}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `on conflict ("id") do update set "id" = excluded."id"`) ||
		!strings.Contains(query.SQL, `set_config('pgrst.inserted'`) ||
		!strings.Contains(query.SQL, `returning "id"`) {
		t.Fatalf("only-pk insert sql = %s", query.SQL)
	}
}

func TestBuildPutWithCacheUsesPostgRESTCodes(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("id", "eq.10")
	q.Set("limit", "1")
	_, err := BuildPutWithCache("public", "tasks", map[string]any{"id": float64(10)}, q, Preferences{}, testCache())
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST114" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("limit err = %#v", err)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("project_id", "eq.1")
	_, err = BuildPutWithCache("public", "tasks", map[string]any{"id": float64(10), "project_id": float64(1)}, q, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST105" || pgErr.Status != http.StatusMethodNotAllowed {
		t.Fatalf("invalid filter err = %#v", err)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("id", "neq.10")
	_, err = BuildPutWithCache("public", "tasks", map[string]any{"id": float64(10)}, q, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST105" || pgErr.Status != http.StatusMethodNotAllowed {
		t.Fatalf("non-eq filter err = %#v", err)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("id", "eq.10")
	_, err = BuildPutWithCache("public", "tasks", map[string]any{"id": float64(11)}, q, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST115" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("pk mismatch err = %#v", err)
	}
}

func TestEmbeddedReferencesUsePGRST108(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("tasks.id", "eq.10")
	_, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST108" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("embedded filter err = %#v", err)
	}
	if pgErr.Message != "'tasks' is not an embedded resource in this request" {
		t.Fatalf("message = %q", pgErr.Message)
	}
	if pgErr.Hint != "Verify that 'tasks' is included in the 'select' query parameter." {
		t.Fatalf("hint = %#v", pgErr.Hint)
	}

	q = url.Values{}
	q.Set("select", "id,tasks(id)")
	q.Set("tasks.tags.name", "eq.go")
	_, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST108" || pgErr.Message != "'tags' is not an embedded resource in this request" {
		t.Fatalf("nested embedded filter err = %#v", err)
	}

	q = url.Values{}
	q.Set("select", "id,tasks(id)")
	q.Set("tasks.order", "tags(name).asc")
	_, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST108" || pgErr.Message != "'tags' is not an embedded resource in this request" {
		t.Fatalf("embedded order err = %#v", err)
	}
}

func TestBuildReadWithCacheFTSRespectsTSVectorColumns(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("search_vector", "fts(english).build")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, "to_tsvector") {
		t.Fatalf("tsvector column should not be wrapped: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `"search_vector" @@ to_tsquery($1::regconfig, $2)`) {
		t.Fatalf("tsvector fts SQL = %s", query.SQL)
	}
	if len(query.Args) != 2 || query.Args[0] != "english" || query.Args[1] != "build" {
		t.Fatalf("args = %#v", query.Args)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("title", "plfts(english).build")
	query, err = BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `to_tsvector($1::regconfig, "title") @@ plainto_tsquery($1::regconfig, $2)`) {
		t.Fatalf("text fts SQL = %s", query.SQL)
	}
}

func TestBuildReadWithCacheFTSRespectsDomainAndJSONColumns(t *testing.T) {
	cache := testCache()
	cache.Tables["public.documents"] = Table{
		Schema: "public",
		Name:   "documents",
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "search_domain", Type: "USER-DEFINED", UDTName: "tsvector_not_empty", BaseSchema: "pg_catalog", BaseType: "tsvector"},
			{Name: "payload", Type: "jsonb", UDTName: "jsonb"},
		},
	}

	q := url.Values{}
	q.Set("select", "id")
	q.Set("search_domain", "fts(simple).term")
	query, err := BuildReadWithCache("public", "documents", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, "to_tsvector") {
		t.Fatalf("domain tsvector column should not be wrapped: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `"search_domain" @@ to_tsquery($1::regconfig, $2)`) {
		t.Fatalf("domain tsvector fts SQL = %s", query.SQL)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("payload", "fts(simple).term")
	query, err = BuildReadWithCache("public", "documents", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `to_tsvector($1::regconfig, "payload") @@ to_tsquery($1::regconfig, $2)`) {
		t.Fatalf("json fts SQL = %s", query.SQL)
	}
}

func TestBuildReadWithCacheJSONPathUsesNativeJSONOperators(t *testing.T) {
	cache := testCache()
	cache.Tables["public.documents"] = Table{
		Schema: "public",
		Name:   "documents",
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "payload_json", Type: "json", UDTName: "json"},
			{Name: "payload_jsonb", Type: "jsonb", UDTName: "jsonb"},
		},
	}
	q := url.Values{}
	q.Set("select", "payload_json->>contractId,payload_jsonb->>contractId")
	q.Set("payload_json->>contractId", "eq.acme")
	q.Set("payload_jsonb->>contractId", "eq.acme")
	q.Set("or", "(payload_json->>contractId.eq.acme,payload_jsonb->>contractId.eq.acme)")
	q.Set("order", "payload_json->>contractId.desc,payload_jsonb->>contractId.asc")
	query, err := BuildReadWithCache("public", "documents", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"payload_json"->>'contractId' as "contractId"`,
		`"payload_jsonb"->>'contractId' as "contractId"`,
		`"payload_json"->>'contractId' = $`,
		`"payload_jsonb"->>'contractId' = $`,
		`("payload_json"->>'contractId' = $`,
		`or "payload_jsonb"->>'contractId' = $`,
		`order by "payload_json"->>'contractId' desc,"payload_jsonb"->>'contractId' asc`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if strings.Contains(query.SQL, "to_jsonb(\"payload_json") || strings.Contains(query.SQL, "to_jsonb(\"payload_jsonb") {
		t.Fatalf("json/jsonb path should not be wrapped: %s", query.SQL)
	}
}

func TestBuildReadWithCacheFTSResolverCoversLogicRPCEmbedsAndMutations(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id")
	q.Set("or", "(search_vector.fts(english).build,title.plfts(english).release)")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"search_vector" @@ to_tsquery($1::regconfig, $2)`) {
		t.Fatalf("logic tsvector fts SQL = %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `to_tsvector($3::regconfig, "title") @@ plainto_tsquery($3::regconfig, $4)`) {
		t.Fatalf("logic text fts SQL = %s", query.SQL)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("term", "release")
	q.Set("search_vector", "fts(english).release")
	query, err = BuildRPCWithCache("public", "search_tasks", q, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, "to_tsvector") {
		t.Fatalf("rpc tsvector column should not be wrapped: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `"search_vector" @@ to_tsquery($2::regconfig, $3)`) {
		t.Fatalf("rpc tsvector fts SQL = %s", query.SQL)
	}
	if len(query.Args) != 3 || query.Args[0] != "release" || query.Args[1] != "english" || query.Args[2] != "release" {
		t.Fatalf("rpc args = %#v", query.Args)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("term", "release")
	q.Set("search_vector", "fts(english).release")
	query, err = BuildRPCWithPayload("public", "search_tasks", q, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, "to_tsvector") {
		t.Fatalf("rpc payload tsvector column should not be wrapped: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `"search_vector" @@ to_tsquery($2::regconfig, $3)`) {
		t.Fatalf("rpc payload tsvector fts SQL = %s", query.SQL)
	}

	q = url.Values{}
	q.Set("select", "id,tasks(id)")
	q.Set("tasks.search_vector", "fts(english).build")
	query, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, "to_tsvector") {
		t.Fatalf("embedded tsvector column should not be wrapped: %s", query.SQL)
	}
	if !strings.Contains(query.SQL, `_rel_1_tasks."search_vector" @@ to_tsquery($1::regconfig, $2)`) {
		t.Fatalf("embedded tsvector fts SQL = %s", query.SQL)
	}

	q = url.Values{}
	q.Set("select", "id")
	q.Set("search_vector", "fts(english).build")
	mutation, err := BuildUpdateWithCache("public", "tasks", map[string]any{"title": "Build"}, q, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mutation.SQL, "to_tsvector") {
		t.Fatalf("mutation tsvector column should not be wrapped: %s", mutation.SQL)
	}
	if !strings.Contains(mutation.SQL, `"search_vector" @@ to_tsquery($2::regconfig, $3)`) {
		t.Fatalf("mutation tsvector fts SQL = %s", mutation.SQL)
	}
}

func TestBuildRPCWithCacheSupportsSingleCompositeReturn(t *testing.T) {
	cache := testCache()
	cache.Routines = append(cache.Routines, Routine{
		Schema:           "public",
		Name:             "single_task",
		Volatility:       "stable",
		ReturnsSet:       false,
		ReturnType:       "tasks",
		ReturnTypeSchema: "public",
		Params:           []RoutineParam{{Name: "id", Type: "integer", Required: true}},
	})
	q := url.Values{}
	q.Set("id", "1")
	q.Set("select", "id,projects(id)")
	query, err := BuildRPCWithCache("public", "single_task", q, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !query.SingleRow {
		t.Fatalf("single composite RPC should be marked SingleRow")
	}
	for _, want := range []string{
		`select ("public"."single_task"("id" => $1)).*`,
		`from (select ("public"."single_task"("id" => $1)).*) as _root`,
		`left join lateral`,
		`from "public"."projects" as _rel_1_projects`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("single composite RPC SQL missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildRPCWithCacheSetReturningTableDefaultSelectUsesRecordAggregate(t *testing.T) {
	q := url.Values{}
	q.Set("term", "release")
	query, err := BuildRPCWithCache("public", "search_tasks", q, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !query.RecordAggregate {
		t.Fatalf("set-returning table RPC without explicit select should use record aggregate")
	}
	if !strings.Contains(query.SQL, `json_agg(_postgrest_page)`) {
		t.Fatalf("record aggregate missing from SQL: %s", query.SQL)
	}
	if strings.Contains(query.SQL, `row_to_json(_postgrest_page)`) {
		t.Fatalf("set-returning table RPC default select should not use row_to_json: %s", query.SQL)
	}

	capped := ApplyMaxRows(query, 1)
	if !strings.Contains(capped.SQL, `json_agg(_postgrest_page)`) {
		t.Fatalf("record aggregate not preserved by max rows: %s", capped.SQL)
	}
}

func TestBuildReadWithCacheComputedFieldsInSelectFilterAndOrder(t *testing.T) {
	cache := testCache()
	cache.Routines = append(cache.Routines,
		Routine{Schema: "public", Name: "always_true", ReturnType: "bool", Params: []RoutineParam{{Type: `"public"."tasks"`, Required: true}}},
		Routine{Schema: "public", Name: "anti_id", ReturnType: "bigint", Params: []RoutineParam{{Type: `"public"."tasks"`, Required: true}}},
	)
	q := url.Values{}
	q.Set("select", "id,always_true")
	q.Set("always_true", "eq.true")
	q.Set("order", "anti_id.desc")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"public"."always_true"((_postgrest_source.*)::"public"."tasks") as "always_true"`,
		`"public"."always_true"((_postgrest_source.*)::"public"."tasks") = $1`,
		`order by "public"."anti_id"((_postgrest_source.*)::"public"."tasks") desc`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("computed field SQL missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithCacheComputedFieldOverloadUsesCompositeCast(t *testing.T) {
	cache := testCache()
	cache.Routines = append(cache.Routines,
		Routine{Schema: "public", Name: "computed_overload", ReturnType: "bool", Params: []RoutineParam{{Type: `"public"."tasks"`, Required: true}}},
		Routine{Schema: "public", Name: "computed_overload", ReturnType: "bool", Params: []RoutineParam{{Type: `"public"."projects"`, Required: true}}},
	)
	q := url.Values{}
	q.Set("select", "id,computed_overload")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	want := `"public"."computed_overload"((_postgrest_source.*)::"public"."tasks") as "computed_overload"`
	if !strings.Contains(query.SQL, want) {
		t.Fatalf("computed overload SQL missing %q in %s", want, query.SQL)
	}
}

func TestBuildReadSupportsToOneRelatedOrder(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,projects(name)")
	q.Set("order", "projects(name).desc.nullslast,id.asc")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`order by (select _order_0_projects."name" from "public"."projects" as _order_0_projects where _order_0_projects."id" = _root."project_id" limit 1) desc nulls last,_root."id" asc`,
		`_rel_1_projects."id" = _root."project_id"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}

	q = url.Values{}
	q.Set("select", "id,project:projects(name)")
	q.Set("order", "project(name).asc")
	query, err = BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `order by (select _order_0_project."name" from "public"."projects" as _order_0_project where _order_0_project."id" = _root."project_id" limit 1) asc`) {
		t.Fatalf("alias related order SQL = %s", query.SQL)
	}
}

func TestBuildReadSupportsNestedToOneRelatedOrder(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,tasks(id,projects(name))")
	q.Set("tasks.order", "projects(name).desc")
	query, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `order by (select _order_1_projects."name" from "public"."projects" as _order_1_projects where _order_1_projects."id" = _rel_1_tasks."project_id" limit 1) desc`) {
		t.Fatalf("nested related order SQL = %s", query.SQL)
	}
}

func TestBuildReadWithAliasedDuplicateEmbedKeepsFiltersSeparate(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Tables["public.places"] = Table{
		Schema: "public",
		Name:   "places",
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "name", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.visits"] = Table{
		Schema: "public",
		Name:   "visits",
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "place_id", Type: "integer"},
			{Name: "start_time", Type: "timestamp without time zone"},
			{Name: "visit_type", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Relationships["public.places"] = []Relationship{{
		Constraint:    "visits_place_id_fkey",
		SourceSchema:  "public",
		SourceTable:   "places",
		TargetSchema:  "public",
		TargetTable:   "visits",
		SourceColumns: []string{"id"},
		TargetColumns: []string{"place_id"},
		ToOne:         false,
	}}

	q := url.Values{}
	q.Set("select", "name,visits(id,start_time,visit_type),work_visits:visits(id,start_time,visit_type)")
	q.Set("id", "eq.1")
	q.Set("visits.visit_type", "neq.work")
	q.Set("visits.start_time", "gt.20250101 00:00")
	q.Set("work_visits.visit_type", "eq.work")
	q.Set("work_visits.start_time", "gt.20250101 00:00")
	query, err := BuildReadWithCache("public", "places", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`_rel_1_visits."visit_type" <>`,
		`_rel_1_work_visits."visit_type" =`,
		`_rel_1_work_visits."start_time" >`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
	if strings.Contains(query.SQL, `_rel_1_work_visits."visit_type" <>`) {
		t.Fatalf("aliased embed inherited unaliased visit filter: %s", query.SQL)
	}
}

func TestBuildReadWithViewToOneEmbedAddsStableOrderTieBreaker(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.Tables["public.projects_count_grouped_by"] = Table{
		Schema: "public",
		Name:   "projects_count_grouped_by",
		Type:   "view",
		Columns: []Column{
			{Name: "client_id", Type: "integer"},
			{Name: "number_of_projects", Type: "bigint"},
		},
	}
	cache.Tables["public.clients"] = Table{
		Schema: "public",
		Name:   "clients",
		Columns: []Column{
			{Name: "id", Type: "integer"},
			{Name: "name", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Relationships["public.projects_count_grouped_by"] = []Relationship{{
		Constraint:    "projects_count_grouped_by_client_id_fkey",
		SourceSchema:  "public",
		SourceTable:   "projects_count_grouped_by",
		TargetSchema:  "public",
		TargetTable:   "clients",
		SourceColumns: []string{"client_id"},
		TargetColumns: []string{"id"},
		ToOne:         true,
	}}

	q := url.Values{}
	q.Set("select", "number_of_projects,client:clients(name)")
	q.Set("order", "number_of_projects")
	query, err := BuildReadWithCache("public", "projects_count_grouped_by", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	want := `order by _root."number_of_projects" asc,_root."client_id" asc`
	if !strings.Contains(query.PageSQL, want) {
		t.Fatalf("page sql missing %q in %s", want, query.PageSQL)
	}
}

func TestBuildReadRejectsToManyRelatedOrder(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,tasks(id)")
	q.Set("order", "tasks(id).asc")
	_, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST118" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("to-many related order err = %#v", err)
	}
	if pgErr.Message != "A related order on 'tasks' is not possible" {
		t.Fatalf("message = %q", pgErr.Message)
	}
	if pgErr.Details != "'projects' and 'tasks' do not form a many-to-one or one-to-one relationship" {
		t.Fatalf("details = %#v", pgErr.Details)
	}
}

func TestBuildReadWithSpreadRelationships(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,...projects(project_name:name)")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`left join lateral`,
		`from "public"."projects" as _rel_1_projects`,
		`_rel_1_projects."id" = _root."project_id"`,
		`_spread_0_projects."project_name" as "project_name"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}

	q = url.Values{}
	q.Set("select", "id,...tasks!inner(title)")
	q.Set("tasks.order", "id.asc")
	query, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`inner join lateral`,
		`from "public"."tasks" as _rel_1_tasks`,
		`_rel_1_tasks."project_id" = _root."id"`,
		`coalesce(json_agg(_spread_0_tasks_rows."title"), '[]'::json) as "title"`,
		`_spread_0_tasks."title" as "title"`,
		`order by _rel_1_tasks."id" asc`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}

	q = url.Values{}
	q.Set("select", "id,...tasks(title,...projects(project_name:name)))")
	query, err = BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`_spread_1_projects."project_name"`,
		`coalesce(json_agg(_spread_0_tasks_rows."project_name"), '[]'::json) as "project_name"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithToOneSpreadAggregates(t *testing.T) {
	q := url.Values{}
	q.Set("select", "task_count:id.count(),...projects(project_name:name,project_count:id.count())")
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`count(_root."id") as "task_count"`,
		`_rel_1_projects."name" as "project_name"`,
		`_rel_1_projects."id" as "project_count"`,
		`_spread_0_projects."project_name" as "project_name"`,
		`count(_spread_0_projects."project_count") as "project_count"`,
		`group by _spread_0_projects."project_name"`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}

func TestBuildReadWithToManySpreadAggregates(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,...tasks(task_count:id.count(),max_id:id.max())")
	_, err := BuildReadWithCache("public", "projects", q, http.Header{}, http.MethodGet, Preferences{}, testCache())
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST127" || pgErr.Status != http.StatusBadRequest {
		t.Fatalf("to-many spread aggregate err = %#v", err)
	}
	if pgErr.Details != "Aggregates are not implemented for one-to-many or many-to-many spreads." {
		t.Fatalf("details = %#v", pgErr.Details)
	}
}

func TestMediaHandlerLookupAndSQL(t *testing.T) {
	cache := testCache()
	handler, ok := cache.FindMediaHandler("public", "tasks", "text/plain")
	if !ok {
		t.Fatal("expected text/plain media handler")
	}
	q := url.Values{}
	query, err := BuildReadWithCache("public", "tasks", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	sql := BuildMediaHandlerRead(query.PageSQL, handler)
	for _, want := range []string{
		`"public"."tasks_plain"(_postgrest_t::"public"."tasks")`,
		`''::"public"."text/plain"`,
		`from (select * from (select * from "public"."tasks") as _postgrest_source) as _postgrest_t`,
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("custom media sql missing %q in %s", want, sql)
		}
	}

	anyHandler, ok := cache.FindMediaHandler("public", "projects", "application/vnd.any")
	if !ok {
		t.Fatal("expected anyelement media handler")
	}
	anySQL := BuildMediaHandlerRead(query.PageSQL, anyHandler)
	if strings.Contains(anySQL, "::\"public\".\"projects\"") || !strings.Contains(anySQL, `"public"."any_media"(_postgrest_t)`) {
		t.Fatalf("anyelement custom media sql = %s", anySQL)
	}
}

func TestCustomScalarRPCSQL(t *testing.T) {
	handler, ok := testCache().FindMediaHandler("public", "welcome", "text/plain")
	if !ok {
		t.Fatal("expected scalar media handler")
	}
	query, err := BuildRPCCustomScalar("public", "welcome", url.Values{"name": []string{"Ada"}}, http.MethodGet, NamedRPCPayload(nil), handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `select coalesce("public"."welcome"("name" => $1), ''::"public"."text/plain")`) {
		t.Fatalf("custom scalar sql = %s", query.SQL)
	}
	if len(query.Args) != 1 || query.Args[0] != "Ada" {
		t.Fatalf("args = %#v", query.Args)
	}
}

func TestOpenAPIIncludesTablesColumnsRelationshipsAndRPC(t *testing.T) {
	raw, err := testCache().OpenAPIJSON("public")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	paths := spec["paths"].(map[string]any)
	if paths["/projects"] == nil || paths["/rpc/search_tasks"] == nil {
		t.Fatalf("paths missing from %#v", paths)
	}
	if spec["swagger"] != "2.0" || spec["basePath"] != "/" {
		t.Fatalf("swagger metadata = %#v", spec)
	}
	consumes := spec["consumes"].([]any)
	if !slices.ContainsFunc(consumes, func(v any) bool { return v == "text/csv" }) ||
		!slices.ContainsFunc(consumes, func(v any) bool { return v == "application/vnd.pgrst.object+json" }) {
		t.Fatalf("postgrest media types missing from consumes: %#v", consumes)
	}
	definitions := spec["definitions"].(map[string]any)
	task := definitions["tasks"].(map[string]any)
	props := task["properties"].(map[string]any)
	id := props["id"].(map[string]any)
	if id["format"] != "int32" || !strings.Contains(id["description"].(string), "This is a Primary Key.<pk/>") {
		t.Fatalf("primary key metadata missing: %#v", id)
	}
	projectID := props["project_id"].(map[string]any)
	if projectID["format"] != "int32" || !strings.Contains(projectID["description"].(string), "This is a Foreign Key to `projects.id`") {
		t.Fatalf("foreign key description missing: %#v", projectID)
	}
	if task["description"] != nil {
		t.Fatalf("empty table description should be omitted: %#v", task)
	}
	required := task["required"].([]any)
	if !slices.ContainsFunc(required, func(v any) bool { return v == "project_id" }) {
		t.Fatalf("required should include non-null default-free columns: %#v", required)
	}
}

func TestOpenAPITitleOnlySchemaDescriptionUsesEmptyDescription(t *testing.T) {
	cache := testCache()
	cache.SchemaDescription = "standard public schema"
	raw, err := cache.OpenAPIJSON("public")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	info := spec["info"].(map[string]any)
	if info["title"] != "standard public schema" || info["description"] != "" {
		t.Fatalf("info = %#v", info)
	}
	if spec["externalDocs"].(map[string]any)["url"] != "https://postgrest.org/en/latest/references/api.html" {
		t.Fatalf("externalDocs = %#v", spec["externalDocs"])
	}
	params := spec["parameters"].(map[string]any)
	prefer := params["preferParams"].(map[string]any)
	if _, exists := prefer["enum"]; exists {
		t.Fatalf("preferParams = %#v", prefer)
	}
}

func TestOpenAPIOptionsAddSecurityAndProxyServer(t *testing.T) {
	raw, err := testCache().OpenAPIJSONWithOptions("public", OpenAPIOptions{
		SecurityActive: true,
		ServerProxyURI: "https://api.example.test/rest/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if spec["host"] != "api.example.test:443" {
		t.Fatalf("host = %#v", spec["host"])
	}
	schemes := spec["schemes"].([]any)
	if len(schemes) != 1 || schemes[0] != "https" {
		t.Fatalf("schemes = %#v", schemes)
	}
	if spec["basePath"] != "/rest/v1" {
		t.Fatalf("basePath = %#v", spec["basePath"])
	}
	if _, ok := spec["securityDefinitions"].(map[string]any)["JWT"]; !ok {
		t.Fatalf("security definitions = %#v", spec["securityDefinitions"])
	}
}

func TestParseRoutineSettingsExtractsIsolationLevel(t *testing.T) {
	settings, isolation := parseRoutineSettings([]string{
		"statement_timeout=250ms",
		"default_transaction_isolation=serializable",
	})
	if isolation != "serializable" {
		t.Fatalf("isolation = %q", isolation)
	}
	if settings["statement_timeout"] != "250ms" || settings["default_transaction_isolation"] != "serializable" {
		t.Fatalf("settings = %#v", settings)
	}
}

func TestBuildInsertWithEmbeddedRepresentationMaxRows(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,tasks(id,title)")
	query, err := BuildInsertWithCacheMaxRows("public", "projects", []map[string]any{{"id": 1, "name": "demo"}}, q, Preferences{ReturnRepresentation: true}, testCache(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `from "public"."tasks" as _rel_1_tasks`) || !strings.Contains(query.SQL, `limit 1`) {
		t.Fatalf("embedded mutation representation should be capped: %s", query.SQL)
	}
}

func TestBuildInsertWithEmbeddedRepresentation(t *testing.T) {
	q := url.Values{}
	q.Set("select", "id,projects(id,name)")
	query, err := BuildInsertWithCache("public", "tasks", []map[string]any{{"id": 1, "project_id": 2, "title": "demo"}}, q, Preferences{ReturnRepresentation: true}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`with _postgrest_mutation as (insert into "public"."tasks"`,
		`returning *)`,
		`left join lateral`,
		`from "public"."projects" as _rel_1_projects`,
		`_rel_1_projects."id" = _root."project_id"`,
		`select coalesce(json_agg(row_to_json(_postgrest_result)), '[]'::json), count(*)`,
	} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("sql missing %q in %s", want, query.SQL)
		}
	}
}
