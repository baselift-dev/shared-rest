package postgrest

import "testing"

func TestLocationHeaderFromPrimaryKey(t *testing.T) {
	table := Table{PrimaryKey: []string{"id"}}
	got, ok, err := LocationHeader("projects", table, []byte(`[{"id":11,"name":"New Project"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !ok || got != "/projects?id=eq.11" {
		t.Fatalf("location = %q ok=%v", got, ok)
	}
}

func TestLocationHeaderCompositeAndNullPrimaryKey(t *testing.T) {
	table := Table{PrimaryKey: []string{"pk1", "pk2", "sponsor_id"}}
	got, ok, err := LocationHeader("with_multiple_pks", table, []byte(`[{"pk1":1,"pk2":"hello world","sponsor_id":null}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !ok || got != "/with_multiple_pks?pk1=eq.1&pk2=eq.hello+world&sponsor_id=is.null" {
		t.Fatalf("location = %q ok=%v", got, ok)
	}
}

func TestLocationHeaderAbsentForNoPKMultipleRowsOrMissingPK(t *testing.T) {
	cases := []struct {
		name  string
		table Table
		raw   []byte
	}{
		{name: "no pk", table: Table{}, raw: []byte(`[{"id":1}]`)},
		{name: "multiple rows", table: Table{PrimaryKey: []string{"id"}}, raw: []byte(`[{"id":1},{"id":2}]`)},
		{name: "missing pk", table: Table{PrimaryKey: []string{"id"}}, raw: []byte(`[{"name":"x"}]`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := LocationHeader("projects", tc.table, tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if ok || got != "" {
				t.Fatalf("location = %q ok=%v", got, ok)
			}
		})
	}
}
