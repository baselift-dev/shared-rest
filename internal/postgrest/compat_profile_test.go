package postgrest

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/verdent/shared-rest/internal/compat"
)

func TestV12ProfileResourceAndSchemaCacheErrors(t *testing.T) {
	if _, err := ParseResourceForProfile("/first/second/third", compat.V15); err == nil {
		t.Fatal("expected v15 invalid path error")
	} else {
		var pgErr *Error
		if !errors.As(err, &pgErr) || pgErr.Code != "PGRST125" || pgErr.RawBody != nil {
			t.Fatalf("v15 invalid path err = %#v", err)
		}
	}
	if _, err := ParseResourceForProfile("/first/second/third", compat.V12); err == nil {
		t.Fatal("expected v12 invalid path error")
	} else {
		var pgErr *Error
		if !errors.As(err, &pgErr) || string(pgErr.RawBody) != "{}" || pgErr.Code != "" {
			t.Fatalf("v12 invalid path err = %#v", err)
		}
	}

	cache := NewSchemaCache("test")
	cache.LegacyTables["test.child"] = Table{Schema: "test", Name: "child"}
	if _, ok := cache.Table("test", "child"); ok {
		t.Fatal("v15 must hide partition child tables")
	}
	var pgErr *Error
	if err := cache.TableNotFound("test", "missing"); !errors.As(err, &pgErr) || pgErr.Code != "PGRST205" {
		t.Fatalf("v15 missing table err = %#v", err)
	}
	cache.SetCompatProfile(compat.V12)
	if _, ok := cache.Table("test", "child"); !ok {
		t.Fatal("v12 must expose partition child tables")
	}
	if err := cache.TableNotFound("test", "missing"); !errors.As(err, &pgErr) || pgErr.Code != "42P01" || pgErr.Message != `relation "test.missing" does not exist` {
		t.Fatalf("v12 missing table err = %#v", err)
	}
	cache.Tables["test.parent"] = Table{Schema: "test", Name: "parent"}
	cache.Relationships["test.parent"] = []Relationship{{SourceSchema: "test", SourceTable: "parent", TargetSchema: "test", TargetTable: "child"}}
	if _, err := cache.FindRelationship("test", "parent", "child"); !errors.As(err, &pgErr) || pgErr.Code != "PGRST200" {
		t.Fatalf("v12 partition target relationship err = %#v", err)
	}
	cache.Relationships["test.child"] = []Relationship{{SourceSchema: "test", SourceTable: "child", TargetSchema: "test", TargetTable: "parent"}}
	if _, err := cache.FindRelationship("test", "child", "parent"); !errors.As(err, &pgErr) || pgErr.Code != "PGRST200" {
		t.Fatalf("v12 partition source relationship err = %#v", err)
	}
	cache.LegacyTables["test.parent_2025"] = Table{Schema: "test", Name: "parent_2025"}
	cache.Relationships["test.parent_2025"] = []Relationship{{SourceSchema: "test", SourceTable: "parent_2025", TargetSchema: "test", TargetTable: "parent"}}
	if _, err := cache.FindRelationship("test", "parent_2025", "parent"); !errors.As(err, &pgErr) || pgErr.Hint != "Perhaps you meant 'parent' instead of 'parent_2025'." {
		t.Fatalf("v12 partition source hint err = %#v", err)
	}
	cache.LegacyTables["test.parent_default"] = Table{Schema: "test", Name: "parent_default"}
	if _, err := cache.FindRelationship("test", "parent_default", "other"); !errors.As(err, &pgErr) || pgErr.Hint != "Perhaps you meant 'other' instead of 'parent_default'." {
		t.Fatalf("v12 default partition source hint err = %#v", err)
	}
}

func TestV12ProfileFilterSemantics(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.SetCompatProfile(compat.V12)
	cache.Tables["public.documents"] = Table{
		Schema:  "public",
		Name:    "documents",
		Columns: []Column{{Name: "id", Type: "integer"}, {Name: "payload", Type: "jsonb"}},
	}
	q := url.Values{"payload": []string{"fts(simple).term"}}
	query, err := BuildReadWithCache("public", "documents", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, "to_tsvector") || !strings.Contains(query.SQL, `"payload" @@ to_tsquery`) {
		t.Fatalf("v12 FTS SQL = %s", query.SQL)
	}

	q = url.Values{"id": []string{"is.not_null"}}
	_, err = BuildReadWithCache("public", "documents", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST100" || pgErr.Details != `unexpected "o" expecting null or trilean value (unknown, true, false)` {
		t.Fatalf("v12 is.not_null err = %#v", err)
	}
}

func TestCompatibilityProfileOpenAPIMetadata(t *testing.T) {
	cache := testCache()
	v15Raw, err := cache.OpenAPIJSON("public")
	if err != nil {
		t.Fatal(err)
	}
	cache.SetCompatProfile(compat.V12)
	v12Raw, err := cache.OpenAPIJSON("public")
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"v15": v15Raw, "v12": v12Raw} {
		var spec map[string]any
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		info := spec["info"].(map[string]any)
		docs := spec["externalDocs"].(map[string]any)
		id := spec["definitions"].(map[string]any)["projects"].(map[string]any)["properties"].(map[string]any)["id"].(map[string]any)
		prefer := spec["parameters"].(map[string]any)["preferParams"].(map[string]any)
		if name == "v15" {
			if info["version"] != "15 (pre-release)" || docs["url"] != "https://postgrest.org/en/latest/references/api.html" || id["format"] != "int32" || prefer["enum"] != nil {
				t.Fatalf("v15 OpenAPI metadata = %#v %#v %#v %#v", info, docs, id, prefer)
			}
			continue
		}
		if info["version"] != "12.2.3" || docs["url"] != "https://postgrest.org/en/v12/references/api.html" || id["format"] != "integer" {
			t.Fatalf("v12 OpenAPI metadata = %#v %#v %#v", info, docs, id)
		}
		enum := prefer["enum"].([]any)
		if len(enum) != 1 || enum[0] != "params=single-object" {
			t.Fatalf("v12 preferParams = %#v", prefer)
		}
	}
}

func TestV12ProfileRPCEdgeSemantics(t *testing.T) {
	cache := testCache()
	cache.SetCompatProfile(compat.V12)
	cache.Routines = append(cache.Routines, Routine{
		Schema: "public", Name: "named_json_param", ReturnType: "json",
		Params: []RoutineParam{{Name: "data", Type: "json", Required: true}},
	})
	_, err := BuildRPCWithPayload("public", "named_json_param", url.Values{}, http.Header{}, http.MethodPost, RawRPCPayload("application/json", []byte(`{"A":1}`), map[string]any{"A": 1}), Preferences{}, cache)
	var pgErr *Error
	if !errors.As(err, &pgErr) || pgErr.Code != "42883" || pgErr.Message != "function public.named_json_param() does not exist" {
		t.Fatalf("v12 named json err = %#v", err)
	}

	cache.Tables["public.collision_test_table"] = Table{OID: 42, Schema: "public", Name: "collision_test_table"}
	cache.Routines = append(cache.Routines, Routine{
		OID: 42, Schema: "public", Name: "collision_test_func", ReturnType: "integer",
		Params: []RoutineParam{{Name: "id", Type: "integer", Required: true}},
	})
	_, err = BuildRPCWithPayload("public", "collision_test_func", url.Values{"id": []string{"1"}}, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if !errors.As(err, &pgErr) || pgErr.Code != "PGRST203" {
		t.Fatalf("v12 OID collision err = %#v", err)
	}

	q := url.Values{"term": []string{"open"}, "select": []string{"id"}, "project_id": []string{"eq.1"}}
	_, err = BuildRPCWithCache("public", "search_tasks", q, http.Header{}, http.MethodGet, NamedRPCPayload(nil), Preferences{}, cache)
	if !errors.As(err, &pgErr) || pgErr.Code != "42703" || pgErr.Message != "column tasks.project_id does not exist" {
		t.Fatalf("v12 RPC selected filter err = %#v", err)
	}
}

func TestV12ProfileDuplicateAliasReproducesStableLegacyRouting(t *testing.T) {
	cache := NewSchemaCache("public")
	cache.SetCompatProfile(compat.V12)
	cache.Tables["public.places"] = Table{Schema: "public", Name: "places", Columns: []Column{{Name: "id", Type: "integer"}}}
	cache.Tables["public.visits"] = Table{Schema: "public", Name: "visits", Columns: []Column{{Name: "id", Type: "integer"}, {Name: "place_id", Type: "integer"}, {Name: "visit_type", Type: "text"}}}
	cache.Relationships["public.places"] = []Relationship{{
		Constraint: "visits_place_id_fkey", SourceSchema: "public", SourceTable: "places", TargetSchema: "public", TargetTable: "visits",
		SourceColumns: []string{"id"}, TargetColumns: []string{"place_id"},
	}}
	q := url.Values{
		"select":                 []string{"id,visits(id),work_visits:visits(id)"},
		"visits.visit_type":      []string{"neq.work"},
		"work_visits.visit_type": []string{"eq.work"},
	}
	query, err := BuildReadWithCache("public", "places", q, http.Header{}, http.MethodGet, Preferences{}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query.SQL, `_rel_1_visits."visit_type"`) {
		t.Fatalf("v12 unaliased duplicate should remain unfiltered: %s", query.SQL)
	}
	for _, want := range []string{`_rel_1_work_visits."visit_type" <>`, `_rel_1_work_visits."visit_type" =`} {
		if !strings.Contains(query.SQL, want) {
			t.Fatalf("v12 aliased duplicate missing %q: %s", want, query.SQL)
		}
	}
}
