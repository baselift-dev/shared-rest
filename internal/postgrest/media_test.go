package postgrest

import (
	"net/http"
	"strings"
	"testing"
)

func TestNegotiateCSVAndSingularJSON(t *testing.T) {
	format, err := Negotiate(http.Header{"Accept": []string{"text/csv"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.CSV || format.ContentType != "text/csv; charset=utf-8" {
		t.Fatalf("csv format = %#v", format)
	}
	format, err = Negotiate(http.Header{"Accept": []string{"application/vnd.pgrst.object+json;nulls=stripped"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.Singular || !format.StripNulls {
		t.Fatalf("singular format = %#v", format)
	}
}

func TestNegotiatePlan(t *testing.T) {
	format, err := Negotiate(http.Header{"Accept": []string{`application/vnd.pgrst.plan+json; for="text/csv"; options=analyze|verbose`}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.Plan || format.PlanFormat != "json" || format.PlanFor != "text/csv" {
		t.Fatalf("plan format = %#v", format)
	}
	if strings.Join(format.PlanOptions, ",") != "analyze,verbose" {
		t.Fatalf("plan options = %#v", format.PlanOptions)
	}
	if format.ContentType != `application/vnd.pgrst.plan+json; for="text/csv"; options=analyze|verbose; charset=utf-8` {
		t.Fatalf("plan content-type = %q", format.ContentType)
	}

	format, err = Negotiate(http.Header{"Accept": []string{`application/vnd.pgrst.plan`}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.Plan || format.PlanFormat != "text" || format.MediaType != "application/vnd.pgrst.plan+text" {
		t.Fatalf("plan alias format = %#v", format)
	}
	if format.ContentType != `application/vnd.pgrst.plan+text; for="application/json"; charset=utf-8` {
		t.Fatalf("plan alias content-type = %q", format.ContentType)
	}

	format, err = Negotiate(http.Header{"Accept": []string{`application/vnd.pgrst.plan+json; for="application/vnd.pgrst.object"; options=verbose`}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if format.PlanFor != "application/vnd.pgrst.object+json" {
		t.Fatalf("plan for = %q", format.PlanFor)
	}
	if format.ContentType != `application/vnd.pgrst.plan+json; for="application/vnd.pgrst.object+json"; options=verbose; charset=utf-8` {
		t.Fatalf("plan object content-type = %q", format.ContentType)
	}
}

func TestNegotiateCustomMediaType(t *testing.T) {
	geo, err := Negotiate(http.Header{"Accept": []string{"application/geo+json"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !geo.GeoJSON || geo.Custom || geo.ContentType != "application/geo+json; charset=utf-8" {
		t.Fatalf("geojson format = %#v", geo)
	}

	format, err := Negotiate(http.Header{"Accept": []string{"text/plain"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.Custom || format.MediaType != "text/plain" || format.ContentType != "text/plain; charset=utf-8" {
		t.Fatalf("custom format = %#v", format)
	}
	if _, err := Negotiate(http.Header{"Accept": []string{"text/plain"}}, true); err == nil {
		t.Fatal("root endpoint should not accept custom media")
	}
}

func TestNegotiateFallsBackPastUnknownCustomMedia(t *testing.T) {
	format, err := Negotiate(http.Header{"Accept": []string{"text/unknowntype, */*"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if format.Custom || format.MediaType != "application/json" {
		t.Fatalf("wildcard fallback format = %#v", format)
	}
	format, err = Negotiate(http.Header{"Accept": []string{"text/unknowntype, text/csv"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.CSV || format.Custom {
		t.Fatalf("csv fallback format = %#v", format)
	}
}

func TestNegotiateSkipsQZeroAndParsesQuotedParams(t *testing.T) {
	format, err := Negotiate(http.Header{"Accept": []string{`text/csv; q=0, application/vnd.pgrst.plan+json; for="application/json;text/csv"; options=wal`}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.Plan || format.PlanFor != "application/json;text/csv" || strings.Join(format.PlanOptions, ",") != "wal" {
		t.Fatalf("format = %#v", format)
	}

	format, err = Negotiate(http.Header{"Accept": []string{"application/vnd.pgrst.array;nulls=stripped"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !format.StripNulls {
		t.Fatalf("array stripped format = %#v", format)
	}

	if _, err := Negotiate(http.Header{"Accept": []string{"text/csv; q=0"}}, false); err == nil {
		t.Fatal("q=0 only accept should be rejected")
	}
}

func TestFormatCSVAndSingular(t *testing.T) {
	raw := []byte(`[{"id":1,"name":"alpha"},{"id":2,"name":"beta"}]`)
	csvBody, err := FormatBody(raw, ResponseFormat{CSV: true}, "id,name")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(csvBody); got != "id,name\n1,alpha\n2,beta" {
		t.Fatalf("csv = %q", got)
	}
	csvBody, err = FormatBody([]byte(`[{"k":"xyyx","extra":"u"},{"k":"xYYx","extra":"v"}]`), ResponseFormat{CSV: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(csvBody); got != "k,extra\nxyyx,u\nxYYx,v" {
		t.Fatalf("csv preserves json column order = %q", got)
	}
	single, err := FormatBody([]byte(`[{"id":1,"name":null}]`), ResponseFormat{Singular: true, StripNulls: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(single); got != `{"id":1}` {
		t.Fatalf("single = %s", got)
	}
	directObject, err := FormatBody([]byte(`{"id":1,"name":null}`), ResponseFormat{Singular: true, StripNulls: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(directObject); got != `{"id":1}` {
		t.Fatalf("direct object single = %s", got)
	}
	if _, err := FormatBody(raw, ResponseFormat{Singular: true}, ""); err == nil {
		t.Fatal("multiple rows should not coerce to singular object")
	}
}

func TestFormatPGOutfuncJSONKeySpacingIsIdempotent(t *testing.T) {
	format := ResponseFormat{Custom: true, MediaType: "pg/outfunc"}
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "adds native json key spacing",
			raw:  `(1,"{""id"":1}")` + "\n",
			want: `(1,"{""id"": 1}")` + "\n",
		},
		{
			name: "preserves native json key spacing",
			raw:  `(1,"{""id"": 1}")` + "\n",
			want: `(1,"{""id"": 1}")` + "\n",
		},
		{
			name: "collapses duplicate json key spacing",
			raw:  `(1,"{""id"":  1}")` + "\n",
			want: `(1,"{""id"": 1}")` + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := FormatBody([]byte(tc.raw), format, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := string(body); got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatGeoJSON(t *testing.T) {
	raw := []byte(`[{"id":1,"address":"1369 Cambridge St","shop_geom":{"type":"Point","crs":{"type":"name"},"coordinates":[-71.10044,42.373695]}}]`)
	body, err := FormatBody(raw, ResponseFormat{GeoJSON: true, GeoJSONGeometryColumn: "shop_geom"}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	for _, want := range []string{`"type":"FeatureCollection"`, `"type":"Feature"`, `"geometry":{"coordinates":[-71.10044,42.373695],"type":"Point"}`, `"properties":{"address":"1369 Cambridge St","id":1}`} {
		if !strings.Contains(got, want) {
			t.Fatalf("geojson missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, `"shop_geom"`) || strings.Contains(got, `"crs"`) {
		t.Fatalf("geojson should omit geometry property and root crs: %s", got)
	}

	polygonRaw := []byte(`[{"id":1,"range_area":{"type":"Polygon","coordinates":[[[-71.10045254230499,42.37387083326593],[-71.10045254230499,42.37387083326593]]]}}]`)
	polygon, err := FormatBody(polygonRaw, ResponseFormat{GeoJSON: true, GeoJSONGeometryColumn: "range_area"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(polygon); !strings.Contains(got, `[-71.100452542,42.373870833]`) || strings.Contains(got, `30499`) {
		t.Fatalf("geojson coordinates should be rounded to 9 decimal places: %s", got)
	}

	empty, err := FormatBody([]byte(`[]`), ResponseFormat{GeoJSON: true, GeoJSONGeometryColumn: "shop_geom"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(empty); got != `{"features":[],"type":"FeatureCollection"}` {
		t.Fatalf("empty geojson = %s", got)
	}

	if _, err := FormatBody(raw, ResponseFormat{GeoJSON: true}, ""); err == nil {
		t.Fatal("missing geometry column should fail")
	}

	single, err := FormatBody([]byte(`{"id":1,"shop_geom":{"type":"Point","coordinates":[1,2]}}`), ResponseFormat{GeoJSON: true, GeoJSONGeometryColumn: "shop_geom"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(single), `"features":[{"geometry":{"coordinates":[1,2],"type":"Point"},"properties":{"id":1},"type":"Feature"}]`) {
		t.Fatalf("single-row geojson = %s", single)
	}
}
