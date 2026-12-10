package postgrest

import (
	"net/url"
	"strings"
	"testing"
)

// supabase-js sends every array insert/upsert as ?columns="a","b": the quoted identifiers must
// resolve to the plain column names, both against the schema cache and in the generated SQL.
func TestColumnsParamQuotedIdentifiers(t *testing.T) {
	cases := map[string][]string{
		`title,project_id`:       {"title", "project_id"},
		`"title","project_id"`:   {"title", "project_id"},
		` "title" , project_id `: {"title", "project_id"},
		`"Mixed Case","a""b"`:    {"Mixed Case", `a"b`},
	}
	for raw, want := range cases {
		got, err := ColumnsParam(raw)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("%q: got %q, want %q", raw, got, want)
		}
	}
	for _, raw := range []string{`"title`, `title"`, `"ti"tle"`, `,`, ``} {
		if _, err := ColumnsParam(raw); err == nil {
			t.Fatalf("%q: expected an error", raw)
		}
	}
}

func TestBuildInsertWithCacheAcceptsQuotedColumnsParam(t *testing.T) {
	q := url.Values{}
	q.Set("columns", `"title","project_id"`)
	q.Set("select", "title")
	rows := []map[string]any{{"title": "a", "project_id": float64(1)}, {"title": "b"}}
	query, err := BuildInsertWithCache("public", "tasks", rows, q, Preferences{ReturnRepresentation: true, Missing: "default"}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `("title","project_id")`) {
		t.Fatalf("columns not applied: %s", query.SQL)
	}
	// Unquoted and quoted spellings must produce the same statement.
	q.Set("columns", `title,project_id`)
	plain, err := BuildInsertWithCache("public", "tasks", rows, q, Preferences{ReturnRepresentation: true, Missing: "default"}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if plain.SQL != query.SQL {
		t.Fatalf("quoted and plain columns differ:\n%s\n%s", query.SQL, plain.SQL)
	}
	// A quoted name that is not a column is still reported through the schema cache.
	q.Set("columns", `"nope"`)
	if _, err := BuildInsertWithCache("public", "tasks", rows, q, Preferences{ReturnRepresentation: true}, testCache()); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("expected a schema-cache error for an unknown quoted column, got %v", err)
	}
}

func TestBuildUpdateWithCacheAcceptsQuotedColumnsParam(t *testing.T) {
	q := url.Values{}
	q.Set("columns", `"title"`)
	q.Set("id", "eq.1")
	query, err := BuildUpdateWithCache("public", "tasks", map[string]any{"title": "x", "project_id": float64(2)}, q, Preferences{ReturnRepresentation: true}, testCache())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query.SQL, `"title"`) || strings.Contains(query.SQL, `"project_id" =`) {
		t.Fatalf("update should set only title: %s", query.SQL)
	}
}
