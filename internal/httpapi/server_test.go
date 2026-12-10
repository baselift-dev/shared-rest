package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/verdent/shared-rest/internal/auth"
	"github.com/verdent/shared-rest/internal/compat"
	"github.com/verdent/shared-rest/internal/config"
	"github.com/verdent/shared-rest/internal/db"
	"github.com/verdent/shared-rest/internal/multiproject"
	"github.com/verdent/shared-rest/internal/postgrest"
)

type fakeRunner struct {
	project       multiproject.Project
	session       db.Session
	schemaTxCalls int
	queries       []string
	queryArgs     [][]any
	readJSON      []byte
	planRows      []string
	explainJSON   []byte
	countValue    *int64
	gucHeaders    *string
	gucStatus     *string
	timezones     map[string]bool
	affected      int64
	insertedCount *int64
}

type metricsFakeRunner struct {
	*fakeRunner
	value db.RunnerMetrics
}

func (f *metricsFakeRunner) Metrics() db.RunnerMetrics { return f.value }

func (f *fakeRunner) WithTx(ctx context.Context, project multiproject.Project, session db.Session, readOnly bool, fn func(context.Context, db.Tx) error) error {
	f.project = project
	f.session = session
	return fn(ctx, &fakeTx{runner: f})
}

func (f *fakeRunner) WithSchemaTx(ctx context.Context, project multiproject.Project, fn func(context.Context, db.Tx) error) error {
	f.project = project
	f.schemaTxCalls++
	return fn(ctx, &fakeTx{runner: f})
}

func (f *fakeRunner) Close() {}

func (f *fakeRunner) PoolCount() int { return 7 }

type fakeTx struct {
	runner *fakeRunner
}

func (f *fakeTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	f.runner.queries = append(f.runner.queries, sql)
	f.runner.queryArgs = append(f.runner.queryArgs, append([]any(nil), arguments...))
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (f *fakeTx) Query(ctx context.Context, sql string, args ...any) (db.Rows, error) {
	f.runner.queries = append(f.runner.queries, sql)
	f.runner.queryArgs = append(f.runner.queryArgs, append([]any(nil), args...))
	if len(f.runner.planRows) == 0 {
		f.runner.planRows = []string{`[{"Plan":{"Node Type":"Result"}}]`}
	}
	return &fakeRows{values: append([]string(nil), f.runner.planRows...)}, nil
}

func (f *fakeTx) QueryRow(ctx context.Context, sql string, args ...any) db.Row {
	f.runner.queries = append(f.runner.queries, sql)
	f.runner.queryArgs = append(f.runner.queryArgs, append([]any(nil), args...))
	switch {
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "select coalesce") && strings.Contains(sql, "current_setting('pgrst.inserted'"):
		inserted := int64(1)
		if f.runner.insertedCount != nil {
			inserted = *f.runner.insertedCount
		}
		return fakeRow{values: []any{inserted}}
	case strings.Contains(sql, "current_setting('response.headers'") && strings.Contains(sql, "current_setting('response.status'"):
		var headers any
		if f.runner.gucHeaders != nil {
			headers = *f.runner.gucHeaders
		}
		var status any
		if f.runner.gucStatus != nil {
			status = *f.runner.gucStatus
		}
		return fakeRow{values: []any{headers, status}}
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "explain (format json)"):
		if f.runner.explainJSON == nil {
			f.runner.explainJSON = []byte(`[{"Plan":{"Plan Rows":24}}]`)
		}
		return fakeRow{values: []any{f.runner.explainJSON}}
	case strings.Contains(sql, "pg_timezone_names"):
		return fakeRow{values: []any{f.runner.timezones[args[0].(string)]}}
	case strings.Contains(sql, "widgets_plain"):
		if f.runner.readJSON == nil {
			f.runner.readJSON = []byte("1:widget")
		}
		return fakeRow{values: []any{f.runner.readJSON, f.runner.affected}}
	case strings.Contains(sql, "with _postgrest_page as"):
		if f.runner.readJSON == nil {
			f.runner.readJSON = []byte(`[{"id":1}]`)
		}
		affected := f.runner.affected
		if f.runner.countValue != nil {
			affected = *f.runner.countValue
		}
		return fakeRow{values: []any{f.runner.readJSON, affected}}
	case strings.Contains(sql, "_postgrest_mutation"):
		if f.runner.readJSON == nil {
			f.runner.readJSON = []byte(`[{"id":1}]`)
		}
		return fakeRow{values: []any{f.runner.readJSON, f.runner.affected}}
	case strings.HasPrefix(sql, "select coalesce(json_agg(_postgrest_page), '[]'::json), count(*) from ("):
		if f.runner.readJSON == nil {
			f.runner.readJSON = []byte(`[{"id":1}]`)
		}
		return fakeRow{values: []any{f.runner.readJSON, countJSONRows(f.runner.readJSON)}}
	case strings.Contains(sql, "count(*)"):
		if f.runner.countValue != nil {
			return fakeRow{values: []any{*f.runner.countValue}}
		}
		return fakeRow{values: []any{int64(42)}}
	default:
		if f.runner.readJSON == nil {
			f.runner.readJSON = []byte(`[{"id":1}]`)
		}
		return fakeRow{values: []any{f.runner.readJSON}}
	}
}

type fakeRow struct {
	values []any
}

func (r fakeRow) Scan(dest ...any) error {
	for i := range dest {
		switch d := dest[i].(type) {
		case *int64:
			*d = r.values[i].(int64)
		case *[]byte:
			*d = append((*d)[:0], r.values[i].([]byte)...)
		case *bool:
			*d = r.values[i].(bool)
		case *sql.NullString:
			if r.values[i] == nil {
				*d = sql.NullString{}
			} else {
				*d = sql.NullString{String: r.values[i].(string), Valid: true}
			}
		default:
			panic("unsupported scan destination")
		}
	}
	return nil
}

type fakeRows struct {
	values []string
	idx    int
}

func (r *fakeRows) Close() {}

func (r *fakeRows) Next() bool {
	return r.idx < len(r.values)
}

func (r *fakeRows) Scan(dest ...any) error {
	for _, d := range dest {
		switch out := d.(type) {
		case *string:
			*out = r.values[r.idx]
		default:
			panic("unsupported rows scan destination")
		}
	}
	r.idx++
	return nil
}

func (r *fakeRows) Err() error { return nil }

func assertPGRSTError(t *testing.T, body, code, message string) {
	t.Helper()
	var got struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("invalid error body %q: %v", body, err)
	}
	if got.Code != code || got.Message != message {
		t.Fatalf("error body = %#v, want code=%s message=%q", got, code, message)
	}
}

func assertServerTimingMetrics(t *testing.T, header string, metrics ...string) {
	t.Helper()
	if header == "" {
		t.Fatal("Server-Timing header is empty")
	}
	for _, metric := range metrics {
		if !strings.Contains(header, metric+";dur=") {
			t.Fatalf("Server-Timing missing %q metric: %q", metric, header)
		}
	}
}

func testServer(t *testing.T, runner *fakeRunner) *Server {
	t.Helper()
	cfg := config.Config{
		ListenAddr:              ":0",
		ProjectRefHeader:        "X-Supabase-Project-Ref",
		PublicPathPrefix:        "/p/",
		DBHost:                  "shared-pgbouncer",
		DBPort:                  "6432",
		DBUser:                  "authenticator",
		DBPassword:              "pw",
		DBSSLMode:               "disable",
		DBNameTemplate:          "tenant_{project_ref}",
		JWTMasterSecret:         "master",
		AllowedDBRoles:          map[string]bool{"anon": true, "authenticated": true, "service_role": true},
		DefaultDBRole:           "anon",
		AuthRequired:            true,
		Schemas:                 []string{"public"},
		OpenAPIMode:             "follow-privileges",
		DBRootSpec:              "",
		RequestTimeout:          time.Second,
		MaxBodyBytes:            1024 * 1024,
		DBMaxRows:               1000,
		DBTimezoneEnabled:       true,
		DBAggregatesEnabled:     true,
		DBPlanEnabled:           true,
		PoolMaxConns:            1,
		CORSAllowedOrigins:      []string{"*"},
		CORSAllowedHeaders:      []string{"authorization"},
		CORSExposeHeaders:       []string{"content-range"},
		ServerReadHeaderTimeout: time.Second,
		ServerIdleTimeout:       time.Second,
	}
	registry, err := multiproject.NewRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cfg, registry, runner)
	srv.now = func() time.Time { return time.Unix(1000, 0) }
	srv.schemaLoader = func(ctx context.Context, tx db.Tx, schemas, extraSearchPath []string) (*postgrest.SchemaCache, error) {
		return fakeSchemaCache(), nil
	}
	return srv
}

func fakeSchemaCache() *postgrest.SchemaCache {
	cache := postgrest.NewSchemaCache("public")
	cache.Tables["public.widgets"] = postgrest.Table{
		Schema:     "public",
		Name:       "widgets",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []postgrest.Column{
			{Name: "id", Type: "integer"},
			{Name: "owner_id", Type: "integer"},
			{Name: "name", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.owners"] = postgrest.Table{
		Schema:     "public",
		Name:       "owners",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []postgrest.Column{
			{Name: "id", Type: "integer"},
			{Name: "name", Type: "text"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.shops"] = postgrest.Table{
		Schema:     "public",
		Name:       "shops",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []postgrest.Column{
			{Name: "id", Type: "integer"},
			{Name: "address", Type: "text"},
			{Name: "shop_geom", Type: "USER-DEFINED", UDTSchema: "extensions", UDTName: "geometry"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.only_pk"] = postgrest.Table{
		Schema:     "public",
		Name:       "only_pk",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []postgrest.Column{
			{Name: "id", Type: "integer"},
		},
		PrimaryKey: []string{"id"},
	}
	cache.Tables["public.no_pk_view"] = postgrest.Table{
		Schema:     "public",
		Name:       "no_pk_view",
		Insertable: true,
		Updatable:  true,
		Deletable:  true,
		Columns: []postgrest.Column{
			{Name: "id", Type: "integer"},
		},
	}
	cache.Tables["public.read_only_view"] = postgrest.Table{
		Schema: "public",
		Name:   "read_only_view",
		Columns: []postgrest.Column{
			{Name: "id", Type: "integer"},
		},
	}
	cache.Relationships["public.widgets"] = []postgrest.Relationship{{
		Constraint:    "widgets_owner_id_fkey",
		SourceSchema:  "public",
		SourceTable:   "widgets",
		TargetSchema:  "public",
		TargetTable:   "owners",
		SourceColumns: []string{"owner_id"},
		TargetColumns: []string{"id"},
		ToOne:         true,
	}}
	cache.Relationships["public.owners"] = []postgrest.Relationship{{
		Constraint:    "widgets_owner_id_fkey",
		SourceSchema:  "public",
		SourceTable:   "owners",
		TargetSchema:  "public",
		TargetTable:   "widgets",
		SourceColumns: []string{"id"},
		TargetColumns: []string{"owner_id"},
		ToOne:         false,
	}}
	cache.MediaHandlers["public.widgets|text/plain"] = postgrest.MediaHandler{
		Schema:        "public",
		Name:          "widgets_plain",
		TargetSchema:  "public",
		TargetName:    "widgets",
		MediaType:     "text/plain",
		ResolvedType:  "text/plain",
		MediaSchema:   "public",
		MediaTypeName: "text/plain",
	}
	cache.MediaHandlers["public.welcome|text/plain"] = postgrest.MediaHandler{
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
	cache.MediaHandlers["public.echo_plain|text/plain"] = postgrest.MediaHandler{
		Schema:        "public",
		Name:          "text/plain",
		TargetSchema:  "public",
		TargetName:    "echo_plain",
		MediaType:     "text/plain",
		ResolvedType:  "text/plain",
		MediaSchema:   "public",
		MediaTypeName: "text/plain",
		Scalar:        true,
	}
	cache.MediaHandlers["public.echo_xml|text/xml"] = postgrest.MediaHandler{
		Schema:        "public",
		Name:          "text/xml",
		TargetSchema:  "public",
		TargetName:    "echo_xml",
		MediaType:     "text/xml",
		ResolvedType:  "text/xml",
		MediaSchema:   "public",
		MediaTypeName: "text/xml",
		Scalar:        true,
	}
	cache.MediaHandlers["public.echo_bytes|application/octet-stream"] = postgrest.MediaHandler{
		Schema:        "public",
		Name:          "application/octet-stream",
		TargetSchema:  "public",
		TargetName:    "echo_bytes",
		MediaType:     "application/octet-stream",
		ResolvedType:  "application/octet-stream",
		MediaSchema:   "public",
		MediaTypeName: "application/octet-stream",
		Scalar:        true,
	}
	cache.Routines = []postgrest.Routine{{
		Schema:           "public",
		Name:             "list_widgets",
		Volatility:       "stable",
		ReturnsSet:       true,
		ReturnType:       "widgets",
		ReturnTypeSchema: "public",
		Params:           []postgrest.RoutineParam{{Name: "owner_id", Type: "integer", Required: false}},
	}, {
		Schema:     "public",
		Name:       "reset_widgets",
		Volatility: "volatile",
	}, {
		Schema:     "public",
		Name:       "root",
		Volatility: "stable",
		ReturnType: "application/openapi+json",
	}, {
		Schema:     "public",
		Name:       "echo_json",
		Volatility: "volatile",
		ReturnType: "json",
		Params:     []postgrest.RoutineParam{{Type: "json", Required: true}},
	}, {
		Schema:     "public",
		Name:       "echo_plain",
		Volatility: "volatile",
		ReturnType: "text/plain",
		Params:     []postgrest.RoutineParam{{Type: "text", Required: true}},
	}, {
		Schema:     "public",
		Name:       "echo_xml",
		Volatility: "volatile",
		ReturnType: "text/xml",
		Params:     []postgrest.RoutineParam{{Type: "xml", Required: true}},
	}, {
		Schema:     "public",
		Name:       "echo_bytes",
		Volatility: "volatile",
		ReturnType: "application/octet-stream",
		Params:     []postgrest.RoutineParam{{Type: "bytea", Required: true}},
	}, {
		Schema:     "public",
		Name:       "sayhello",
		Volatility: "stable",
		ReturnType: "text",
		Params:     []postgrest.RoutineParam{{Name: "name", Type: "text", Required: true}},
	}, {
		Schema:     "public",
		Name:       "welcome",
		Volatility: "stable",
		ReturnType: "text/plain",
	}, {
		Schema:           "public",
		Name:             "ret_void",
		Volatility:       "volatile",
		ReturnType:       "void",
		ReturnTypeSchema: "pg_catalog",
	}, {
		Schema:     "public",
		Name:       "runtime_tuned",
		Volatility: "stable",
		ReturnType: "text",
		FunctionSettings: map[string]string{
			"statement_timeout":             "250ms",
			"default_transaction_isolation": "serializable",
		},
		IsolationLevel: "serializable",
	}}
	return cache
}

func TestHealthReadyLiveAndDrain(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	for _, path := range []string{"/health", "/ready", "/live"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || rr.Body.String() != "ok\n" {
			t.Fatalf("%s status=%d body=%q", path, rr.Code, rr.Body.String())
		}
	}

	srv.Drain()
	for _, path := range []string{"/health", "/ready"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable || rr.Body.String() != "draining\n" {
			t.Fatalf("%s during drain status=%d body=%q", path, rr.Code, rr.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/live", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Body.String() != "ok\n" {
		t.Fatalf("/live during drain status=%d body=%q", rr.Code, rr.Body.String())
	}
}

func TestHEADResponsesDoNotWriteBody(t *testing.T) {
	count := int64(2)
	runner := &fakeRunner{countValue: &count}
	srv := testServer(t, runner)
	tests := []struct {
		name             string
		path             string
		authed           bool
		status           int
		wantContentRange string
		wantContentType  string
	}{
		{name: "health", path: "/health", status: http.StatusOK},
		{name: "relation", path: "/p/demo/rest/v1/widgets?select=id", authed: true, status: http.StatusOK, wantContentRange: "0-1/*", wantContentType: "application/json; charset=utf-8"},
		{name: "auth error", path: "/p/demo/rest/v1/widgets?select=id", status: http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var req *http.Request
			if tc.authed {
				req = authedRequest(t, http.MethodHead, tc.path, nil)
			} else {
				req = httptest.NewRequest(http.MethodHead, tc.path, nil)
			}
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != tc.status {
				t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
			}
			if rr.Body.Len() != 0 {
				t.Fatalf("HEAD response body = %q", rr.Body.String())
			}
			if tc.wantContentRange != "" && rr.Header().Get("Content-Range") != tc.wantContentRange {
				t.Fatalf("Content-Range = %q, want %q", rr.Header().Get("Content-Range"), tc.wantContentRange)
			}
			if tc.wantContentType != "" && rr.Header().Get("Content-Type") != tc.wantContentType {
				t.Fatalf("Content-Type = %q, want %q", rr.Header().Get("Content-Type"), tc.wantContentType)
			}
		})
	}
}

func TestRequestIDIsEchoedOnResponses(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.ServerTraceHeader = "X-Request-Id"
	tests := []struct {
		name string
		path string
		id   string
	}{
		{name: "root", path: "/p/demo/rest/v1/", id: "1"},
		{name: "relation", path: "/p/demo/rest/v1/widgets?select=id", id: "2"},
		{name: "rpc", path: "/p/demo/rest/v1/rpc/list_widgets?select=id", id: "3"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := authedRequest(t, http.MethodHead, tc.path, nil)
			req.Header.Set("X-Request-Id", tc.id)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("X-Request-Id"); got != tc.id {
				t.Fatalf("X-Request-Id = %q, want %q", got, tc.id)
			}
		})
	}
}

func TestUnsupportedRPCMethodsUsePostgRESTCode(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	for _, method := range []string{http.MethodDelete, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			req := authedRequest(t, method, "/p/demo/rest/v1/rpc/sayhello", nil)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
			}
			assertPGRSTError(t, rr.Body.String(), "PGRST101", "Cannot use the "+method+" method on RPC")
		})
	}
}

func TestServerTimingHeaderWhenEnabled(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.ServerTimingEnabled = true

	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id&limit=1", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%q", rr.Code, rr.Body.String())
	}
	assertServerTimingMetrics(t, rr.Header().Get("Server-Timing"), "jwt", "parse", "plan", "transaction", "response")

	req = httptest.NewRequest(http.MethodOptions, "/p/demo/rest/v1/widgets", nil)
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("OPTIONS status = %d body=%q", rr.Code, rr.Body.String())
	}
	header := rr.Header().Get("Server-Timing")
	assertServerTimingMetrics(t, header, "jwt", "parse", "response")
	if strings.Contains(header, "plan;dur=") || strings.Contains(header, "transaction;dur=") {
		t.Fatalf("OPTIONS Server-Timing should not include plan/transaction metrics: %q", header)
	}
}

func TestGeoJSONRelationOutput(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`[{"id":1,"address":"1369 Cambridge St","shop_geom":{"type":"Point","crs":{"type":"name"},"coordinates":[-71.10044,42.373695]}}]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/shops?select=id,address,shop_geom", nil)
	req.Header.Set("Accept", "application/geo+json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "application/geo+json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	body := rr.Body.String()
	for _, want := range []string{`"type":"FeatureCollection"`, `"type":"Feature"`, `"geometry":{"coordinates":[-71.10044,42.373695],"type":"Point"}`, `"properties":{"address":"1369 Cambridge St","id":1}`} {
		if !strings.Contains(body, want) {
			t.Fatalf("geojson missing %s in %s", want, body)
		}
	}
	if strings.Contains(body, `"shop_geom"`) || strings.Contains(body, `"crs"`) {
		t.Fatalf("geojson should omit geometry property and root crs: %s", body)
	}
}

func TestGeoJSONRequiresGeometryColumn(t *testing.T) {
	tests := []struct {
		name string
		path string
	}{
		{name: "relation without geometry", path: "/p/demo/rest/v1/widgets?select=id"},
		{name: "select excludes geometry", path: "/p/demo/rest/v1/shops?select=id,address"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := testServer(t, &fakeRunner{})
			req := authedRequest(t, http.MethodGet, tc.path, nil)
			req.Header.Set("Accept", "application/geo+json")
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
			}
			assertPGRSTError(t, rr.Body.String(), "22023", "geometry column is missing")
		})
	}
}

func TestResponseGUCOverridesHeadersAndStatus(t *testing.T) {
	headers := `[{"X-Test":"one"},{"X-Test":"two"},{"Content-Type":"application/custom+json"}]`
	status := "202"
	srv := testServer(t, &fakeRunner{gucHeaders: &headers, gucStatus: &status})
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "application/custom+json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rr.Header().Values("X-Test"); len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("X-Test = %#v", got)
	}
}

func TestResponseGUCInvalidHeaders(t *testing.T) {
	headers := `[{"X-Test":1}]`
	srv := testServer(t, &fakeRunner{gucHeaders: &headers})
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST111" {
		t.Fatalf("Proxy-Status = %q", got)
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST111", "response.headers guc must be a JSON array composed of objects with a single key and a string value")
}

func TestResponseGUCInvalidStatus(t *testing.T) {
	status := "not-a-status"
	srv := testServer(t, &fakeRunner{gucStatus: &status})
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST112" {
		t.Fatalf("Proxy-Status = %q", got)
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST112", "response.status guc must be a valid status code")
}

func TestRequestCookiesGUCUsesRealCookieValues(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "cookievalue"})
	req.AddCookie(&http.Cookie{Name: "other", Value: "anothervalue"})
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := runner.session.CookiesJSON; got != `{"other":"anothervalue","session":"cookievalue"}` {
		t.Fatalf("cookies json = %s", got)
	}
	if !strings.Contains(runner.session.HeadersJSON, `"cookie":"[redacted]"`) {
		t.Fatalf("cookie header should remain redacted: %s", runner.session.HeadersJSON)
	}
}

func TestRequestHeadersGUCIncludesAuthorization(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	authHeader := req.Header.Get("Authorization")
	req.Header.Set("Apikey", "visible-key")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(runner.session.HeadersJSON, `"authorization":"`+authHeader+`"`) {
		t.Fatalf("authorization header missing from request.headers: %s", runner.session.HeadersJSON)
	}
	if !strings.Contains(runner.session.HeadersJSON, `"apikey":"visible-key"`) {
		t.Fatalf("apikey header missing from request.headers: %s", runner.session.HeadersJSON)
	}
}

func TestDBErrorMapsPTRaise(t *testing.T) {
	err := dbError(&pgconn.PgError{
		Code:    "PT402",
		Message: "Payment Required",
		Detail:  "Quota exceeded",
		Hint:    "Upgrade your plan",
	})
	var pe *postgrest.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T", err)
	}
	if pe.Status != http.StatusPaymentRequired || pe.Code != "PT402" || pe.Message != "Payment Required" || pe.Details != "Quota exceeded" || pe.Hint != "Upgrade your plan" {
		t.Fatalf("error = %#v", pe)
	}
}

func TestDBErrorMapsInvalidPTRaiseToInternalServerError(t *testing.T) {
	err := dbError(&pgconn.PgError{
		Code:    "PT40A",
		Message: "Wrong",
	})
	var pe *postgrest.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T", err)
	}
	if pe.Status != http.StatusInternalServerError || pe.Code != "PT40A" || pe.Message != "Wrong" {
		t.Fatalf("error = %#v", pe)
	}
}

func TestDBErrorMapsPGRSTRaise(t *testing.T) {
	err := dbError(&pgconn.PgError{
		Code:    "PGRST",
		Message: `{"code":"123","message":"ABC","details":"DEF","hint":"XYZ"}`,
		Detail:  `{"status":332,"headers":{"X-Header":"str"}}`,
	})
	var pe *postgrest.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T", err)
	}
	if pe.Status != 332 || pe.Code != "123" || pe.Message != "ABC" || pe.Details != "DEF" || pe.Hint != "XYZ" {
		t.Fatalf("error = %#v", pe)
	}
	if len(pe.Headers) != 1 || pe.Headers[0].Name != "X-Header" || pe.Headers[0].Value != "str" {
		t.Fatalf("headers = %#v", pe.Headers)
	}
	rr := httptest.NewRecorder()
	writePGRSTError(rr, pe)
	if got := rr.Header().Get("X-Header"); got != "str" {
		t.Fatalf("X-Header = %q", got)
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=123" {
		t.Fatalf("Proxy-Status = %q", got)
	}
}

func TestWritePGRSTErrorClearsStalePreferenceApplied(t *testing.T) {
	rr := httptest.NewRecorder()
	rr.Header().Set("Preference-Applied", "return=representation, tx=rollback")
	writePGRSTError(rr, &postgrest.Error{
		Status:  http.StatusConflict,
		Code:    "23503",
		Message: "violates foreign key constraint",
	})
	if got := rr.Header().Get("Preference-Applied"); got != "" {
		t.Fatalf("Preference-Applied = %q", got)
	}
}

func TestDBErrorMapsInvalidPGRSTRaise(t *testing.T) {
	err := dbError(&pgconn.PgError{Code: "PGRST", Message: `INVALID`, Detail: `{"status":400,"headers":{}}`})
	var pe *postgrest.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T", err)
	}
	if pe.Status != http.StatusInternalServerError || pe.Code != "PGRST121" {
		t.Fatalf("error = %#v", pe)
	}
	if pe.Message != `Could not parse JSON in the "RAISE SQLSTATE 'PGRST'" error` {
		t.Fatalf("message = %q", pe.Message)
	}
}

func TestDBErrorMapsPostgreSQLErrors(t *testing.T) {
	tests := []struct {
		name    string
		code    string
		message string
		status  int
	}{
		{name: "connection failure", code: "08006", message: "connection failure", status: http.StatusServiceUnavailable},
		{name: "invalid grantor", code: "0L000", message: "invalid grantor", status: http.StatusForbidden},
		{name: "foreign key violation", code: "23503", message: "violates foreign key constraint", status: http.StatusConflict},
		{name: "unique violation", code: "23505", message: "duplicate key value violates unique constraint", status: http.StatusConflict},
		{name: "read only transaction", code: "25006", message: "cannot execute INSERT in a read-only transaction", status: http.StatusMethodNotAllowed},
		{name: "where clause cardinality", code: "21000", message: "UPDATE requires a WHERE clause", status: http.StatusBadRequest},
		{name: "cardinality violation", code: "21000", message: "more than one row returned by a subquery used as an expression", status: http.StatusInternalServerError},
		{name: "missing role", code: "22023", message: `role "missing" does not exist`, status: http.StatusUnauthorized},
		{name: "transaction state", code: "25P02", message: "current transaction is aborted", status: http.StatusInternalServerError},
		{name: "invalid auth spec", code: "28000", message: "invalid authorization specification", status: http.StatusForbidden},
		{name: "program limit", code: "54000", message: "program limit exceeded", status: http.StatusInternalServerError},
		{name: "too many connections", code: "53300", message: "too many connections", status: http.StatusServiceUnavailable},
		{name: "query canceled", code: "57014", message: "canceling statement due to statement timeout", status: http.StatusInternalServerError},
		{name: "admin shutdown", code: "57P01", message: "terminating connection due to administrator command", status: http.StatusServiceUnavailable},
		{name: "raise exception", code: "P0001", message: "application exception", status: http.StatusBadRequest},
		{name: "plpgsql internal", code: "P0002", message: "no data found", status: http.StatusInternalServerError},
		{name: "undefined function", code: "42883", message: "function missing(integer) does not exist", status: http.StatusNotFound},
		{name: "xmlagg special case", code: "42883", message: "function xmlagg(text) does not exist", status: http.StatusNotAcceptable},
		{name: "undefined table", code: "42P01", message: "relation missing does not exist", status: http.StatusNotFound},
		{name: "infinite recursion", code: "42P17", message: "infinite recursion detected in policy", status: http.StatusInternalServerError},
		{name: "insufficient privilege", code: "42501", message: "permission denied for table widgets", status: http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := dbError(&pgconn.PgError{
				Code:    tc.code,
				Message: tc.message,
				Detail:  "postgres detail",
				Hint:    "postgres hint",
			})
			var pe *postgrest.Error
			if !errors.As(err, &pe) {
				t.Fatalf("error type = %T", err)
			}
			if pe.Status != tc.status || pe.Code != tc.code || pe.Message != tc.message {
				t.Fatalf("error = %#v, want status=%d code=%s message=%q", pe, tc.status, tc.code, tc.message)
			}
			if pe.Details != "postgres detail" || pe.Hint != "postgres hint" {
				t.Fatalf("detail/hint = %#v/%#v", pe.Details, pe.Hint)
			}

			rr := httptest.NewRecorder()
			writePGRSTError(rr, pe)
			if rr.Code != tc.status {
				t.Fatalf("response status = %d", rr.Code)
			}
			if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error="+tc.code {
				t.Fatalf("Proxy-Status = %q", got)
			}
		})
	}
}

func TestDBAvailabilityErrorMapsTo503WithRetryAfter(t *testing.T) {
	err := dbError(&db.AvailabilityError{
		Code:       "PGRST_GO_POOL_TIMEOUT",
		Message:    "tenant database pool acquire timed out",
		RetryAfter: 1500 * time.Millisecond,
	})
	var pe *postgrest.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T", err)
	}
	if pe.Status != http.StatusServiceUnavailable || pe.Code != "PGRST_GO_POOL_TIMEOUT" {
		t.Fatalf("error = %#v", pe)
	}
	rr := httptest.NewRecorder()
	writePGRSTError(rr, pe)
	if got := rr.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q", got)
	}

	rr = httptest.NewRecorder()
	(&Server{}).writeError(rr, &db.AvailabilityError{
		Code:       "PGRST_GO_POOL_QUEUE_FULL",
		Message:    "tenant database pool queue is full",
		RetryAfter: time.Second,
	})
	if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != "1" {
		t.Fatalf("central availability response = status:%d headers:%v body:%s", rr.Code, rr.Header(), rr.Body.String())
	}
}

func TestProjectResolveErrorsFailClosedAtRoutingBoundary(t *testing.T) {
	tests := []struct {
		kind   error
		status int
		code   string
	}{
		{kind: multiproject.ErrProjectNotFound, status: http.StatusNotFound, code: "PGRST_GO_PROJECT_NOT_FOUND"},
		{kind: multiproject.ErrProjectInactive, status: http.StatusForbidden, code: "PGRST_GO_PROJECT_INACTIVE"},
	}
	for _, tc := range tests {
		err := projectResolveRequestError(&multiproject.ProjectResolveError{Ref: "demo", Kind: tc.kind})
		var api apiError
		if !errors.As(err, &api) || api.status != tc.status || api.code != tc.code {
			t.Fatalf("mapped error = %#v", err)
		}
	}
}

func TestDBErrorMapsAnonymousInsufficientPrivilege(t *testing.T) {
	err := dbErrorWithAuth(&pgconn.PgError{
		Code:    "42501",
		Message: "permission denied for table private_notes",
	}, false)
	var pe *postgrest.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error type = %T", err)
	}
	if pe.Status != http.StatusUnauthorized || pe.Code != "42501" {
		t.Fatalf("error = %#v", pe)
	}
}

func TestMetricsExposeRequestCounters(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.runner = &metricsFakeRunner{fakeRunner: runner, value: db.RunnerMetrics{
		ActivePoolLeases:        3,
		PoolConnectionsTotal:    4,
		PoolConnectionsAcquired: 2,
		PoolConnectionsIdle:     2,
		AcquireTotal:            9,
		ReadRetriesTotal:        1,
	}}
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("health status = %d", rr.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/p/demo/rest/v1/widgets", nil)
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d", rr.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("metrics status = %d body=%s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	for _, want := range []string{
		"shared_rest_tenant_pools 7",
		"shared_rest_http_requests_total 2",
		`shared_rest_http_requests_by_status_total{code="200"} 1`,
		`shared_rest_http_requests_by_status_total{code="401"} 1`,
		"shared_rest_http_in_flight 1",
		"shared_rest_http_response_bytes_total ",
		"shared_rest_db_pool_active_leases 3",
		`shared_rest_db_pool_connections{state="acquired"} 2`,
		"shared_rest_db_pool_acquire_duration_seconds_count 9",
		"shared_rest_db_read_retries_total 1",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q in:\n%s", want, body)
		}
	}
}

func TestGETRelationUsesProjectScopedSession(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := httptest.NewRequest(http.MethodGet, "/p/demo/rest/v1/widgets?select=id&id=eq.1&limit=1", nil)
	req.Header.Set("Authorization", "Bearer "+mintHTTPTestJWT(t, auth.DeriveSharedJWTSecret("master", "demo"), map[string]any{
		"role": "authenticated",
		"exp":  time.Unix(2000, 0).Unix(),
	}))
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if runner.project.Ref != "demo" || runner.session.ProjectRef != "demo" || runner.session.Role != "authenticated" || !runner.session.Authenticated {
		t.Fatalf("project/session = %#v %#v", runner.project, runner.session)
	}
	if !strings.Contains(strings.Join(runner.queries, "\n"), `from (select * from "public"."widgets")`) {
		t.Fatalf("queries = %#v", runner.queries)
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/*" {
		t.Fatalf("content-range = %q", got)
	}
}

func TestCountNoneIsAcceptedInStrictHandling(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id&limit=1", nil)
	req.Header.Set("Prefer", "handling=strict, count=none")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/*" {
		t.Fatalf("content-range = %q", got)
	}
	if got := rr.Header().Get("Preference-Applied"); got != "handling=strict" {
		t.Fatalf("preference-applied = %q", got)
	}
	queries := strings.Join(runner.queries, "\n")
	if strings.Contains(queries, "select count(*)") || strings.Contains(queries, "explain (format json)") {
		t.Fatalf("count=none should not run count planning queries: %s", queries)
	}
}

func TestSchemaCacheKeyIncludesProjectDSN(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.SchemaCacheTTL = time.Hour
	loads := 0
	srv.schemaLoader = func(ctx context.Context, tx db.Tx, schemas, extraSearchPath []string) (*postgrest.SchemaCache, error) {
		loads++
		return fakeSchemaCache(), nil
	}
	tx := &fakeTx{runner: &fakeRunner{}}
	project := multiproject.Project{
		Ref:     "demo",
		DSN:     "postgres://old.example/tenant_demo",
		Schemas: []string{"public"},
	}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if loads != 1 {
		t.Fatalf("same DSN should reuse schema cache, loads=%d", loads)
	}
	project.DSN = "postgres://new.example/tenant_demo"
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if loads != 2 {
		t.Fatalf("changed DSN should reload schema cache, loads=%d", loads)
	}
	project.CompatProfile = compat.V12
	if cache, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	} else if cache.CompatProfile != compat.V12 {
		t.Fatalf("cache compatibility profile = %q", cache.CompatProfile)
	}
	if loads != 3 {
		t.Fatalf("changed compatibility profile should reload schema cache, loads=%d", loads)
	}
}

func TestWritePGRSTErrorSupportsV12RawEnvelope(t *testing.T) {
	rr := httptest.NewRecorder()
	writePGRSTError(rr, &postgrest.Error{Status: http.StatusNotFound, RawBody: []byte("{}")})
	if rr.Code != http.StatusNotFound || rr.Body.String() != "{}" {
		t.Fatalf("response = status:%d body:%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "" {
		t.Fatalf("Proxy-Status = %q", got)
	}
}

func TestSchemaCachePassesExtraSearchPathToLoader(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.DBExtraSearchPath = []string{"public", "extensions"}
	var gotSchemas []string
	var gotExtra []string
	srv.schemaLoader = func(ctx context.Context, tx db.Tx, schemas, extraSearchPath []string) (*postgrest.SchemaCache, error) {
		gotSchemas = append([]string{}, schemas...)
		gotExtra = append([]string{}, extraSearchPath...)
		return fakeSchemaCache(), nil
	}
	project := multiproject.Project{Ref: "demo", DSN: "postgres://example/tenant_demo", Schemas: []string{"api"}}
	if _, err := srv.schemaCache(context.Background(), &fakeTx{runner: &fakeRunner{}}, project); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotSchemas, []string{"api"}) {
		t.Fatalf("schemas = %#v", gotSchemas)
	}
	if !reflect.DeepEqual(gotExtra, []string{"public", "extensions"}) {
		t.Fatalf("extra search path = %#v", gotExtra)
	}
}

func TestSchemaCacheReloadEndpointClearsCachedEntries(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.SchemaCacheTTL = time.Hour
	srv.cfg.SchemaCacheReloadToken = "reload-secret"
	loads := 0
	srv.schemaLoader = func(ctx context.Context, tx db.Tx, schemas, extraSearchPath []string) (*postgrest.SchemaCache, error) {
		loads++
		return fakeSchemaCache(), nil
	}
	tx := &fakeTx{runner: &fakeRunner{}}
	project := multiproject.Project{Ref: "demo", DSN: "postgres://example/tenant_demo", Schemas: []string{"public"}}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if loads != 1 {
		t.Fatalf("loads before reload = %d", loads)
	}

	req := httptest.NewRequest(http.MethodPost, "/-/reload", nil)
	req.Header.Set("X-Shared-Rest-Reload-Token", "reload-secret")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("reload status = %d body=%s", rr.Code, rr.Body.String())
	}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if loads != 2 {
		t.Fatalf("loads after reload = %d", loads)
	}
}

func TestReloadSchemaCacheClearsCachedEntries(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.SchemaCacheTTL = time.Hour
	loads := 0
	srv.schemaLoader = func(ctx context.Context, tx db.Tx, schemas, extraSearchPath []string) (*postgrest.SchemaCache, error) {
		loads++
		return fakeSchemaCache(), nil
	}
	tx := &fakeTx{runner: &fakeRunner{}}
	project := multiproject.Project{Ref: "demo", DSN: "postgres://example/tenant_demo", Schemas: []string{"public"}}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if loads != 1 {
		t.Fatalf("loads before reload = %d", loads)
	}
	if cleared := srv.ReloadSchemaCache(); cleared != 1 {
		t.Fatalf("cleared = %d", cleared)
	}
	if _, err := srv.schemaCache(context.Background(), tx, project); err != nil {
		t.Fatal(err)
	}
	if loads != 2 {
		t.Fatalf("loads after reload = %d", loads)
	}
}

func TestSchemaCacheReloadEndpointRequiresTokenAndCanBeDisabled(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	req := httptest.NewRequest(http.MethodPost, "/-/reload", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("disabled status = %d body=%s", rr.Code, rr.Body.String())
	}

	srv.cfg.SchemaCacheReloadToken = "reload-secret"
	req = httptest.NewRequest(http.MethodPost, "/-/reload", nil)
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestSchemaReloadListenerDSNUsesExplicitDSNOrDefaultProject(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.DBChannelEnabled = true
	srv.cfg.DBChannel = "pgrst"
	srv.cfg.DBChannelDSN = "postgres://listener.example/control"
	registry, err := multiproject.NewRegistry(srv.cfg)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := srv.schemaReloadListenerDSN(registry)
	if err != nil {
		t.Fatal(err)
	}
	if dsn != "postgres://listener.example/control" {
		t.Fatalf("dsn = %q", dsn)
	}

	srv.cfg.DBChannelDSN = ""
	srv.cfg.DefaultProjectRef = "demo"
	registry, err = multiproject.NewRegistry(srv.cfg)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err = srv.schemaReloadListenerDSN(registry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dsn, "/tenant_demo?") {
		t.Fatalf("default project dsn = %q", dsn)
	}

	srv.cfg.DefaultProjectRef = ""
	if _, err := srv.schemaReloadListenerDSN(registry); err == nil {
		t.Fatal("expected missing listener dsn/default project error")
	}
}

func TestSchemaReloadPayloadActionMatchesPostgREST(t *testing.T) {
	tests := []struct {
		payload string
		want    schemaReloadPayload
	}{
		{payload: "", want: schemaReloadPayloadReloadSchema},
		{payload: "reload schema", want: schemaReloadPayloadReloadSchema},
		{payload: "reload config", want: schemaReloadPayloadReloadConfig},
		{payload: "anything else", want: schemaReloadPayloadIgnore},
		{payload: " reload schema ", want: schemaReloadPayloadIgnore},
	}
	for _, tc := range tests {
		t.Run(tc.payload, func(t *testing.T) {
			if got := schemaReloadPayloadAction(tc.payload); got != tc.want {
				t.Fatalf("schemaReloadPayloadAction(%q) = %v want %v", tc.payload, got, tc.want)
			}
		})
	}
}

func TestRelationReadSetsContentLocation(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?owner_id=eq.2&id=eq.1&select=id", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Location"); got != "/widgets?id=eq.1&owner_id=eq.2&select=id" {
		t.Fatalf("content-location = %q", got)
	}
}

func TestGETRangeOutOfBoundsUsesPGRST103(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`[]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id&offset=100", nil)
	req.Header.Set("Prefer", "count=exact")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "*/42" {
		t.Fatalf("content-range = %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "PGRST103" || body["message"] != "Requested range not satisfiable" {
		t.Fatalf("body = %#v", body)
	}
	if body["details"] != "An offset of 100 was requested, but there are only 42 rows." {
		t.Fatalf("details = %#v", body["details"])
	}
	if strings.HasSuffix(rr.Body.String(), "\n") {
		t.Fatalf("body should not include trailing newline: %q", rr.Body.String())
	}
}

func TestPGRSTErrorWriterMatchesUpstreamRangeBodyLength(t *testing.T) {
	rr := httptest.NewRecorder()
	writePGRSTError(rr, &postgrest.Error{
		Status:  http.StatusRequestedRangeNotSatisfiable,
		Code:    "PGRST103",
		Message: "Requested range not satisfiable",
		Details: "An offset of 1 was requested, but there are only 0 rows.",
	})
	if rr.Body.Len() != 144 {
		t.Fatalf("body length = %d body=%q", rr.Body.Len(), rr.Body.String())
	}
	if strings.HasSuffix(rr.Body.String(), "\n") {
		t.Fatalf("body should not include trailing newline: %q", rr.Body.String())
	}
}

func TestRelationReadWithoutCountPreferenceKeepsUnknownTotal(t *testing.T) {
	count := int64(42)
	runner := &fakeRunner{countValue: &count}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id&limit=1&offset=1", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "1-1/*" {
		t.Fatalf("Content-Range = %q", got)
	}
	if queries := strings.Join(runner.queries, "\n"); strings.Contains(queries, "select count(*)") {
		t.Fatalf("request without count preference should not run exact count: %s", queries)
	}
}

func TestPlannedCountUsesExplainRows(t *testing.T) {
	runner := &fakeRunner{explainJSON: []byte(`[{"Plan":{"Plan Rows":24}}]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "count=planned")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/24" {
		t.Fatalf("content-range = %q", got)
	}
	queries := strings.Join(runner.queries, "\n")
	if !strings.Contains(queries, "explain (format json)") {
		t.Fatalf("explain query not run: %s", queries)
	}
	if strings.Contains(queries, "select count(*)") {
		t.Fatalf("planned count should not run exact count: %s", queries)
	}
}

func TestEstimatedCountUsesExactBelowMaxRows(t *testing.T) {
	runner := &fakeRunner{explainJSON: []byte(`[{"Plan":{"Plan Rows":100}}]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "count=estimated")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/42" {
		t.Fatalf("content-range = %q", got)
	}
	if queries := strings.Join(runner.queries, "\n"); strings.Contains(queries, "explain (format json)") {
		t.Fatalf("estimated count below DB_MAX_ROWS should not explain: %s", queries)
	}
}

func TestEstimatedCountUsesMaxExactAndPlannedAboveMaxRows(t *testing.T) {
	runner := &fakeRunner{explainJSON: []byte(`[{"Plan":{"Plan Rows":100}}]`)}
	srv := testServer(t, runner)
	srv.cfg.DBMaxRows = 1
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "count=estimated")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/100" {
		t.Fatalf("content-range = %q", got)
	}
}

func TestDBMaxRowsCapsRelationReadResults(t *testing.T) {
	total := int64(3)
	runner := &fakeRunner{countValue: &total}
	srv := testServer(t, runner)
	srv.cfg.DBMaxRows = 1
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "count=exact")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/3" {
		t.Fatalf("content-range = %q", got)
	}
	queries := strings.Join(runner.queries, "\n")
	if !strings.Contains(queries, "as _postgrest_max_rows limit 1") {
		t.Fatalf("max rows limit not applied: %s", queries)
	}
}

func TestStrictInvalidPreferenceUsesPGRST122(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "anything, handling=strict")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "PGRST122" || body["details"] != "Invalid preferences: anything" {
		t.Fatalf("body = %#v", body)
	}
}

func TestStrictInvalidMaxAffectedUsesPGRST122(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "handling=strict, max-affected=abc")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST122" {
		t.Fatalf("proxy-status = %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "PGRST122" || body["details"] != "Invalid preferences: max-affected=abc" {
		t.Fatalf("body = %#v", body)
	}
}

func TestRPCMaxAffectedStrictUsesUpstreamErrors(t *testing.T) {
	count := int64(15)
	runner := &fakeRunner{countValue: &count}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/list_widgets", nil)
	req.Header.Set("Prefer", "handling=strict, max-affected=10")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST124" {
		t.Fatalf("proxy-status = %q", got)
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST124", "Query result exceeds max-affected preference constraint")
	if !strings.Contains(rr.Body.String(), "The query affects 15 rows") {
		t.Fatalf("body = %s", rr.Body.String())
	}
	if queries := strings.Join(runner.queries, "\n"); !strings.Contains(queries, "with _postgrest_page as") {
		t.Fatalf("rpc max-affected should use single aggregate count query: %s", queries)
	}
}

func TestRPCMaxAffectedStrictUsesUncappedCountWithDBMaxRows(t *testing.T) {
	count := int64(15)
	runner := &fakeRunner{countValue: &count}
	srv := testServer(t, runner)
	srv.cfg.DBMaxRows = 1
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/list_widgets", nil)
	req.Header.Set("Prefer", "handling=strict, max-affected=10")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST124", "Query result exceeds max-affected preference constraint")
	if !strings.Contains(rr.Body.String(), "The query affects 15 rows") {
		t.Fatalf("body = %s", rr.Body.String())
	}
	queries := strings.Join(runner.queries, "\n")
	if !strings.Contains(queries, "_postgrest_limited") {
		t.Fatalf("rpc max-affected with DB_MAX_ROWS should count uncapped rows while limiting response sql: %s", queries)
	}
}

func TestRPCMaxAffectedStrictAllowsSetReturningUnderLimit(t *testing.T) {
	count := int64(2)
	runner := &fakeRunner{countValue: &count, readJSON: []byte(`[{"id":1},{"id":2}]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/list_widgets", nil)
	req.Header.Set("Prefer", "handling=strict, max-affected=20")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Body.String(); got != `[{"id":1},{"id":2}]` {
		t.Fatalf("body = %q", got)
	}
	if got := rr.Header().Get("Preference-Applied"); got != "handling=strict, max-affected=20" {
		t.Fatalf("preference-applied = %q", got)
	}
}

func TestRPCMaxAffectedStrictRejectsScalarWithoutExecuting(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/reset_widgets", nil)
	req.Header.Set("Prefer", "handling=strict, max-affected=20")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST128" {
		t.Fatalf("proxy-status = %q", got)
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST128", "Function must return SETOF or TABLE when max-affected preference is used with handling=strict")
	if queries := strings.Join(runner.queries, "\n"); strings.Contains(queries, `"public"."reset_widgets"(`) {
		t.Fatalf("scalar rpc should not execute under strict max-affected: %s", queries)
	}
}

func TestTimezonePreferenceIsValidatedAndApplied(t *testing.T) {
	runner := &fakeRunner{timezones: map[string]bool{"America/Los_Angeles": true}}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "handling=strict, timezone=America/Los_Angeles")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "handling=strict, timezone=America/Los_Angeles" {
		t.Fatalf("preference-applied = %q", got)
	}
	if runner.session.Timezone != "America/Los_Angeles" {
		t.Fatalf("session timezone = %q", runner.session.Timezone)
	}
}

func TestPreferenceAppliedFiltersReadOnlyUnsupportedPreferences(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "resolution=merge-duplicates, missing=default, return=representation, count=exact, handling=strict, max-affected=10")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "count=exact, handling=strict" {
		t.Fatalf("preference-applied = %q", got)
	}
}

func TestInvalidTimezonePreferenceUsesStrictPGRST122(t *testing.T) {
	runner := &fakeRunner{timezones: map[string]bool{"UTC": true}}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "handling=strict, timezone=Invalid/Timezone")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST122" {
		t.Fatalf("proxy-status = %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "PGRST122" || body["details"] != "Invalid preferences: timezone=Invalid/Timezone" {
		t.Fatalf("body = %#v", body)
	}
}

func TestInvalidTimezonePreferenceIsIgnoredWithLenientHandling(t *testing.T) {
	runner := &fakeRunner{timezones: map[string]bool{"UTC": true}}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "handling=lenient, timezone=Invalid/Timezone")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "handling=lenient" {
		t.Fatalf("preference-applied = %q", got)
	}
	if runner.session.Timezone != "" {
		t.Fatalf("session timezone = %q", runner.session.Timezone)
	}
}

func TestTimezonePreferenceDisabledUsesStrictPGRST122(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.DBTimezoneEnabled = false
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "handling=strict, timezone=America/Los_Angeles")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "PGRST122" || body["details"] != "Invalid preferences: timezone=America/Los_Angeles" {
		t.Fatalf("body = %#v", body)
	}
}

func TestEmbeddedFilterWithoutSelectedResourceUsesPGRST108(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id&owners.id=eq.1", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("X-Supabase-Rest-Requires-Dedicated"); got != "" {
		t.Fatalf("dedicated header = %q", got)
	}
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "PGRST108" || body["message"] != "'owners' is not an embedded resource in this request" {
		t.Fatalf("body = %#v", body)
	}
}

func TestLenientMaxAffectedDoesNotConstrainMutation(t *testing.T) {
	runner := &fakeRunner{affected: 2}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets", strings.NewReader(`{"id":1}`))
	req.Header.Set("Prefer", "handling=lenient, max-affected=0")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "handling=lenient" {
		t.Fatalf("preference-applied = %q", got)
	}
}

func TestAPIResponsesIncludePostgRESTVaryHeader(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Vary"); got != "Accept, Prefer, Range" {
		t.Fatalf("vary = %q", got)
	}
}

func TestCORSVaryOriginIsMergedWithPostgRESTVary(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Origin", "https://example.com")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Vary"); got != "Origin, Accept, Prefer, Range" {
		t.Fatalf("vary = %q", got)
	}
	if got := rr.Header().Get("Access-Control-Allow-Methods"); got != "GET, POST, PATCH, PUT, DELETE, OPTIONS, HEAD" {
		t.Fatalf("allow-methods = %q", got)
	}
	if got := rr.Header().Get("Access-Control-Max-Age"); got != "86400" {
		t.Fatalf("max-age = %q", got)
	}
}

func TestCORSPreflightMatchesPostgRESTHeaderMatrix(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	srv.cfg.CORSAllowedHeaders = []string{"Authorization"}
	req := httptest.NewRequest(http.MethodOptions, "/p/demo/rest/v1/", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "Foo,Bar")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("allow-origin = %q", got)
	}
	if got := rr.Header().Get("Access-Control-Allow-Headers"); got != "Authorization, Foo, Bar, Accept, Accept-Language, Content-Language" {
		t.Fatalf("allow-headers = %q", got)
	}
	if got := rr.Header().Get("Access-Control-Allow-Methods"); got != "GET, POST, PATCH, PUT, DELETE, OPTIONS, HEAD" {
		t.Fatalf("allow-methods = %q", got)
	}
}

func TestCORSOptionsWithoutOriginStillAllowsWildcard(t *testing.T) {
	srv := testServer(t, &fakeRunner{})
	req := httptest.NewRequest(http.MethodOptions, "/p/demo/rest/v1/widgets", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("allow-origin = %q", got)
	}
	if strings.Contains(rr.Header().Get("Vary"), "Origin") {
		t.Fatalf("unexpected Origin vary without Origin request header: %q", rr.Header().Get("Vary"))
	}
}

func TestOptionsRelationAllowsPUT(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := httptest.NewRequest(http.MethodOptions, "/p/demo/rest/v1/widgets", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Allow"); got != "OPTIONS,GET,HEAD,POST,PUT,PATCH,DELETE" {
		t.Fatalf("allow = %q", got)
	}
	if got := rr.Header().Get("Content-Length"); got != "0" {
		t.Fatalf("content-length = %q", got)
	}
}

func TestOptionsRelationWithoutPrimaryKeyOmitsPUT(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := httptest.NewRequest(http.MethodOptions, "/p/demo/rest/v1/no_pk_view", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Allow"); got != "OPTIONS,GET,HEAD,POST,PATCH,DELETE" {
		t.Fatalf("allow = %q", got)
	}
}

func TestOptionsReadOnlyRelationAllowsReadOnly(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := httptest.NewRequest(http.MethodOptions, "/p/demo/rest/v1/read_only_view", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Allow"); got != "OPTIONS,GET,HEAD" {
		t.Fatalf("allow = %q", got)
	}
}

func TestOptionsRPCAllowReflectsVolatility(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "/p/demo/rest/v1/rpc/list_widgets", want: "OPTIONS,GET,HEAD,POST"},
		{path: "/p/demo/rest/v1/rpc/reset_widgets", want: "OPTIONS,POST"},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			req := httptest.NewRequest(http.MethodOptions, tc.path, nil)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("Allow"); got != tc.want {
				t.Fatalf("allow = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOptionsRootSpecUsesRoutineAllow(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.DBRootSpec = "root"
	req := httptest.NewRequest(http.MethodOptions, "/p/demo/rest/v1/", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Allow"); got != "OPTIONS,GET,HEAD,POST" {
		t.Fatalf("allow = %q", got)
	}
}

func TestOptionsUnknownRelationAndRoutineReturnSchemaCacheErrors(t *testing.T) {
	tests := []struct {
		path    string
		code    string
		message string
	}{
		{
			path:    "/p/demo/rest/v1/missing",
			code:    "PGRST205",
			message: "Could not find the table 'public.missing' in the schema cache",
		},
		{
			path:    "/p/demo/rest/v1/rpc/missing",
			code:    "PGRST202",
			message: "Could not find the function public.missing in the schema cache",
		},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			req := httptest.NewRequest(http.MethodOptions, tc.path, nil)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusNotFound {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			assertPGRSTError(t, rr.Body.String(), tc.code, tc.message)
		})
	}
}

func TestTransactionPreferenceIsKnownButNotApplied(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "handling=strict, tx=rollback")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "handling=strict" {
		t.Fatalf("preference-applied = %q", got)
	}
	if runner.session.Rollback {
		t.Fatal("transaction should commit when override is disabled and rollback-all is false")
	}
}

func TestTransactionPreferenceCanRollbackWhenOverrideAllowed(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.DBTxAllowOverride = true
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "handling=strict, tx=rollback")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "tx=rollback, handling=strict" {
		t.Fatalf("preference-applied = %q", got)
	}
	if !runner.session.Rollback {
		t.Fatal("transaction should rollback when override is allowed")
	}
}

func TestTransactionCommitPreferenceOverridesRollbackAll(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.DBTxRollbackAll = true
	srv.cfg.DBTxAllowOverride = true
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "tx=commit")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "tx=commit" {
		t.Fatalf("preference-applied = %q", got)
	}
	if runner.session.Rollback {
		t.Fatal("transaction should commit when tx=commit overrides rollback-all")
	}
}

func TestRollbackAllForcesRollbackWhenOverrideDisabled(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.DBTxRollbackAll = true
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Prefer", "tx=commit")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "" {
		t.Fatalf("preference-applied = %q", got)
	}
	if !runner.session.Rollback {
		t.Fatal("transaction should rollback when rollback-all is forced")
	}
}

func TestAggregatesDisabledRejectsTopLevelSelect(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.DBAggregatesEnabled = false
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id.count()", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST123", "Use of aggregate functions is not allowed")
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST123" {
		t.Fatalf("proxy-status = %q", got)
	}
	if len(runner.queries) != 0 {
		t.Fatalf("aggregate rejection should not run database queries: %#v", runner.queries)
	}
}

func TestAggregatesDisabledRejectsEmbeddedAndSpreadSelects(t *testing.T) {
	tests := []string{
		"/p/demo/rest/v1/widgets?select=id,owners(id.count())",
		"/p/demo/rest/v1/widgets?select=id,...owners(id.count())",
		"/p/demo/rest/v1/rpc/list_widgets?select=id.count()",
	}
	for _, path := range tests {
		t.Run(path, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			srv.cfg.DBAggregatesEnabled = false
			req := authedRequest(t, http.MethodGet, path, nil)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			assertPGRSTError(t, rr.Body.String(), "PGRST123", "Use of aggregate functions is not allowed")
			if len(runner.queries) != 0 {
				t.Fatalf("aggregate rejection should not run database queries: %#v", runner.queries)
			}
		})
	}
}

func TestEmbeddedSelectUsesLateralJoin(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id,owners(name)", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, "join lateral") || !strings.Contains(sql, `as "owners"`) {
		t.Fatalf("embedded query not generated: %s", sql)
	}
}

func TestPostMutationDefaultMinimalAndRepresentation(t *testing.T) {
	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets", strings.NewReader(`{"id":1}`))
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated || rr.Body.Len() != 0 {
		t.Fatalf("minimal status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "*/*" {
		t.Fatalf("minimal content-range = %q", got)
	}
	if got := rr.Header().Get("Content-Type"); got != "" {
		t.Fatalf("minimal content-type = %q", got)
	}

	req = authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets?select=id", strings.NewReader(`{"id":1}`))
	req.Header.Set("Prefer", "return=representation")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated || strings.TrimSpace(rr.Body.String()) != `[{"id":1}]` {
		t.Fatalf("representation status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "*/*" {
		t.Fatalf("representation content-range = %q", got)
	}

	req = authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets?select=id", strings.NewReader(`{"id":1}`))
	req.Header.Set("Prefer", "return=representation, count=exact")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("count status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "*/1" {
		t.Fatalf("count content-range = %q", got)
	}
}

func TestMutationsIgnoreSelectUnlessReturnRepresentation(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		prefer string
		status int
	}{
		{
			name:   "post default",
			method: http.MethodPost,
			path:   "/p/demo/rest/v1/widgets?select=missing(name)",
			body:   `{"id":1,"owner_id":2}`,
			status: http.StatusCreated,
		},
		{
			name:   "post minimal",
			method: http.MethodPost,
			path:   "/p/demo/rest/v1/widgets?select=missing(name)",
			body:   `{"id":1,"owner_id":2}`,
			prefer: "return=minimal",
			status: http.StatusCreated,
		},
		{
			name:   "patch minimal",
			method: http.MethodPatch,
			path:   "/p/demo/rest/v1/widgets?id=eq.1&select=missing(name)",
			body:   `{"owner_id":2}`,
			prefer: "return=minimal",
			status: http.StatusNoContent,
		},
		{
			name:   "delete minimal",
			method: http.MethodDelete,
			path:   "/p/demo/rest/v1/widgets?id=eq.1&select=missing(name)",
			prefer: "return=minimal",
			status: http.StatusNoContent,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{affected: 1}
			srv := testServer(t, runner)
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			req := authedRequest(t, tc.method, tc.path, body)
			if tc.prefer != "" {
				req.Header.Set("Prefer", tc.prefer)
			}
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != tc.status {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "PGRST200") || strings.Contains(strings.Join(runner.queries, "\n"), "join lateral") {
				t.Fatalf("select was planned instead of ignored: status=%d body=%s queries=%s", rr.Code, rr.Body.String(), strings.Join(runner.queries, "\n"))
			}
		})
	}

	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPatch, "/p/demo/rest/v1/widgets?id=eq.1&select=missing(name)", strings.NewReader(`{"owner_id":2}`))
	req.Header.Set("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("representation should still plan select, status = %d body=%s", rr.Code, rr.Body.String())
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST200", "Could not find a relationship between 'widgets' and 'missing' in the schema cache")
}

func TestPostHeadersOnlyReturnsLocationFromPrimaryKey(t *testing.T) {
	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets?select=owner_id", strings.NewReader(`{"id":1,"owner_id":2}`))
	req.Header.Set("Prefer", "return=headers-only")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated || rr.Body.Len() != 0 {
		t.Fatalf("status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Location"); got != "/widgets?id=eq.1" {
		t.Fatalf("location = %q", got)
	}
	if got := rr.Header().Get("Content-Range"); got != "*/*" {
		t.Fatalf("content-range = %q", got)
	}
	if got := rr.Header().Get("Content-Type"); got != "" {
		t.Fatalf("content-type = %q", got)
	}
	if got := rr.Header().Get("Preference-Applied"); got != "return=headers-only" {
		t.Fatalf("preference-applied = %q", got)
	}
}

func TestPatchMissingDefaultUsesColumnDefaults(t *testing.T) {
	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPatch, "/p/demo/rest/v1/widgets?id=eq.1&columns=owner_id,name&select=id", strings.NewReader(`{"owner_id":2}`))
	req.Header.Set("Prefer", "missing=default, return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "missing=default, return=representation" {
		t.Fatalf("preference-applied = %q", got)
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/*" {
		t.Fatalf("content-range = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `update "public"."widgets" as _postgrest_target set "owner_id" = _postgrest_body."owner_id","name" = default`) ||
		!strings.Contains(sql, `FROM json_to_record(pgrst_payload.json_data) AS _("owner_id" integer)`) ||
		!strings.Contains(sql, `where _postgrest_target."id" = $2 returning _postgrest_target."id"`) {
		t.Fatalf("patch sql = %s", sql)
	}

	runner = &fakeRunner{affected: 1}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodPatch, "/p/demo/rest/v1/widgets?id=eq.1&columns=owner_id,name&select=id", strings.NewReader(`{"owner_id":2}`))
	req.Header.Set("Prefer", "resolution=merge-duplicates, missing=default, return=representation, handling=strict, max-affected=10")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "missing=default, return=representation, handling=strict, max-affected=10" {
		t.Fatalf("preference-applied = %q", got)
	}
}

func TestPatchNoRowsUsesEmptyMutationRange(t *testing.T) {
	runner := &fakeRunner{affected: 0, readJSON: []byte(`[]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPatch, "/p/demo/rest/v1/widgets?id=eq.999&select=id", strings.NewReader(`{"name":"none"}`))
	req.Header.Set("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != `[]` {
		t.Fatalf("status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "*/*" {
		t.Fatalf("content-range = %q", got)
	}

	runner = &fakeRunner{affected: 0, readJSON: []byte(`[]`)}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodPatch, "/p/demo/rest/v1/widgets?id=eq.999&select=id", strings.NewReader(`{"name":"none"}`))
	req.Header.Set("Prefer", "return=representation, count=exact")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if got := rr.Header().Get("Content-Range"); got != "*/0" {
		t.Fatalf("count content-range = %q", got)
	}
}

func TestDeleteUsesPostgRESTRanges(t *testing.T) {
	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodDelete, "/p/demo/rest/v1/widgets?id=eq.1", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "*/*" {
		t.Fatalf("content-range = %q", got)
	}
	if got := rr.Header().Get("Content-Type"); got != "" {
		t.Fatalf("content-type = %q", got)
	}

	runner = &fakeRunner{affected: 1}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodDelete, "/p/demo/rest/v1/widgets?id=eq.1&select=id", nil)
	req.Header.Set("Prefer", "return=representation, count=exact")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("representation status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "*/1" {
		t.Fatalf("count content-range = %q", got)
	}

	runner = &fakeRunner{affected: 1}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodDelete, "/p/demo/rest/v1/widgets?id=eq.1&select=id", nil)
	req.Header.Set("Prefer", "resolution=merge-duplicates, missing=default, return=representation, count=exact, handling=strict, max-affected=10")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status/body = %d %q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Preference-Applied"); got != "return=representation, count=exact, handling=strict, max-affected=10" {
		t.Fatalf("preference-applied = %q", got)
	}
}

func TestPUTUpsertUsesPostgRESTSemantics(t *testing.T) {
	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPut, "/p/demo/rest/v1/widgets?id=eq.1&select=id", strings.NewReader(`[{"id":1,"owner_id":2}]`))
	req.Header.Set("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("update status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/1" {
		t.Fatalf("content-range = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `on conflict ("id") do update set "owner_id" = excluded."owner_id"`) {
		t.Fatalf("put sql = %s", sql)
	}

	zero := int64(0)
	runner = &fakeRunner{affected: 1, countValue: &zero}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodPut, "/p/demo/rest/v1/widgets?id=eq.1&select=id", strings.NewReader(`{"id":1,"owner_id":2}`))
	req.Header.Set("Prefer", "return=representation")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("insert status = %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPOSTUpsertDefaultsConflictTargetToPrimaryKey(t *testing.T) {
	runner := &fakeRunner{affected: 2}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/only_pk?select=id", strings.NewReader(`[{"id":1},{"id":2}]`))
	req.Header.Add("Prefer", "resolution=merge-duplicates")
	req.Header.Add("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `on conflict ("id") do update set "id" = excluded."id"`) {
		t.Fatalf("sql = %s", sql)
	}
}

func TestPUTUpsertErrorsUsePostgRESTCodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		body   string
		status int
		code   string
	}{
		{name: "limit", path: "/p/demo/rest/v1/widgets?id=eq.1&limit=1", body: `{"id":1}`, status: http.StatusBadRequest, code: "PGRST114"},
		{name: "invalid filter", path: "/p/demo/rest/v1/widgets?owner_id=eq.2", body: `{"id":1,"owner_id":2}`, status: http.StatusMethodNotAllowed, code: "PGRST105"},
		{name: "pk mismatch", path: "/p/demo/rest/v1/widgets?id=eq.1", body: `{"id":2}`, status: http.StatusBadRequest, code: "PGRST115"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			req := authedRequest(t, http.MethodPut, tc.path, strings.NewReader(tc.body))
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != tc.status {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error="+tc.code {
				t.Fatalf("proxy-status = %q", got)
			}
			var body map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["code"] != tc.code {
				t.Fatalf("body = %#v", body)
			}
		})
	}
}

func TestPostCSVInsertBody(t *testing.T) {
	runner := &fakeRunner{affected: 2}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets?select=id", strings.NewReader("id,owner_id\n1,10\n2,\n"))
	req.Header.Set("Content-Type", "text/csv")
	req.Header.Set("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `insert into "public"."widgets" ("id","owner_id") SELECT pgrst_body."id" as "id", pgrst_body."owner_id" as "owner_id"`) ||
		!strings.Contains(sql, `json_to_recordset`) {
		t.Fatalf("csv insert sql = %s", sql)
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) == 0 || !strings.Contains(fmt.Sprint(runner.queryArgs[0][0]), `"owner_id":""`) {
		t.Fatalf("csv empty field args = %#v", runner.queryArgs)
	}
}

func TestPostCSVNullLiteralMatchesPostgREST(t *testing.T) {
	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets?select=id", strings.NewReader("id,owner_id\n1,NULL\n"))
	req.Header.Set("Content-Type", "text/csv")
	req.Header.Set("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) == 0 || !strings.Contains(fmt.Sprint(runner.queryArgs[0][0]), `"owner_id":null`) {
		t.Fatalf("csv NULL args = %#v", runner.queryArgs)
	}
}

func TestPayloadParsingMatchesPostgREST(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		path        string
		contentType string
		body        string
		status      int
		code        string
		message     string
	}{
		{
			name:    "invalid json",
			method:  http.MethodPost,
			path:    "/p/demo/rest/v1/widgets",
			body:    "}{ x = 2",
			status:  http.StatusBadRequest,
			code:    "PGRST102",
			message: "Empty or invalid json",
		},
		{
			name:    "empty relation body",
			method:  http.MethodPost,
			path:    "/p/demo/rest/v1/widgets",
			body:    "",
			status:  http.StatusBadRequest,
			code:    "PGRST102",
			message: "Empty or invalid json",
		},
		{
			name:        "unsupported explicit content type",
			method:      http.MethodPost,
			path:        "/p/demo/rest/v1/widgets",
			contentType: "text/plain",
			body:        `{"id":1}`,
			status:      http.StatusBadRequest,
			code:        "PGRST102",
			message:     "Content-Type not acceptable: text/plain",
		},
		{
			name:        "output-only vendored array content type",
			method:      http.MethodPost,
			path:        "/p/demo/rest/v1/widgets",
			contentType: "application/vnd.pgrst.array+json;nulls=stripped",
			body:        `[{"id":1}]`,
			status:      http.StatusBadRequest,
			code:        "PGRST102",
			message:     "Content-Type not acceptable: application/vnd.pgrst.array+json;nulls=stripped",
		},
		{
			name:    "non uniform json array",
			method:  http.MethodPost,
			path:    "/p/demo/rest/v1/widgets",
			body:    `[{"id":1},{"id":2,"owner_id":3}]`,
			status:  http.StatusBadRequest,
			code:    "PGRST102",
			message: "All object keys must match",
		},
		{
			name:        "csv wrong field count",
			method:      http.MethodPost,
			path:        "/p/demo/rest/v1/widgets",
			contentType: "text/csv",
			body:        "id,owner_id\n1,2\n3\n",
			status:      http.StatusBadRequest,
			code:        "PGRST102",
			message:     "All lines must have same number of fields",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			req := authedRequest(t, tc.method, tc.path, strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != tc.status {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			assertPGRSTError(t, rr.Body.String(), tc.code, tc.message)
			if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error="+tc.code {
				t.Fatalf("proxy-status = %q", got)
			}
			if len(runner.queries) != 0 {
				t.Fatalf("payload rejection should not run queries: %#v", runner.queries)
			}
		})
	}
}

func TestURLEncodedPayloads(t *testing.T) {
	runner := &fakeRunner{affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets?select=id", strings.NewReader("id=7&owner_id=9"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("insert status = %d body=%s", rr.Code, rr.Body.String())
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) == 0 || !strings.Contains(fmt.Sprint(runner.queryArgs[0][0]), `"id":"7"`) || !strings.Contains(fmt.Sprint(runner.queryArgs[0][0]), `"owner_id":"9"`) {
		t.Fatalf("form insert args = %#v", runner.queryArgs)
	}

	runner = &fakeRunner{}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/list_widgets", strings.NewReader("owner_id=9"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("rpc status = %d body=%s", rr.Code, rr.Body.String())
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."list_widgets"("owner_id" => $1)`) {
		t.Fatalf("rpc form sql = %s", sql)
	}
}

func TestRPCSingleUnnamedRawPayloads(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`{"A":1}`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/echo_json", strings.NewReader(`{"A":1}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("json rpc status = %d body=%s", rr.Code, rr.Body.String())
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."echo_json"($1::json)`) {
		t.Fatalf("json raw rpc sql = %s", sql)
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) != 1 || runner.queryArgs[0][0] != `{"A":1}` {
		t.Fatalf("json raw rpc args = %#v", runner.queryArgs)
	}

	runner = &fakeRunner{readJSON: []byte("plain echo")}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/echo_plain", strings.NewReader("plain echo"))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Accept", "text/plain")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("plain rpc status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Body.String(); got != "plain echo" {
		t.Fatalf("plain rpc body = %q", got)
	}
	sql = strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."echo_plain"($1::text)`) {
		t.Fatalf("plain raw rpc sql = %s", sql)
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) != 1 || runner.queryArgs[0][0] != "plain echo" {
		t.Fatalf("plain raw rpc args = %#v", runner.queryArgs)
	}

	runner = &fakeRunner{readJSON: []byte("<note>xml echo</note>")}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/echo_xml", strings.NewReader("<note>xml echo</note>"))
	req.Header.Set("Content-Type", "text/xml")
	req.Header.Set("Accept", "text/xml")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("xml rpc status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "text/xml; charset=utf-8" {
		t.Fatalf("xml rpc content-type = %q", got)
	}
	if got := rr.Body.String(); got != "<note>xml echo</note>" {
		t.Fatalf("xml rpc body = %q", got)
	}
	sql = strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."echo_xml"($1::xml)`) {
		t.Fatalf("xml raw rpc sql = %s", sql)
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) != 1 || runner.queryArgs[0][0] != "<note>xml echo</note>" {
		t.Fatalf("xml raw rpc args = %#v", runner.queryArgs)
	}

	runner = &fakeRunner{readJSON: []byte{0, 1, 2, 255}}
	srv = testServer(t, runner)
	req = authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/echo_bytes", strings.NewReader("\x00\x01\x02\xff"))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/octet-stream")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("bytea rpc status = %d body=%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("bytea rpc content-type = %q", got)
	}
	if got := rr.Body.Bytes(); string(got) != "\x00\x01\x02\xff" {
		t.Fatalf("bytea rpc body = %#v", got)
	}
	sql = strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."echo_bytes"($1::bytea)`) {
		t.Fatalf("bytea raw rpc sql = %s", sql)
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) != 1 {
		t.Fatalf("bytea raw rpc args = %#v", runner.queryArgs)
	}
	gotBytes, ok := runner.queryArgs[0][0].([]byte)
	if !ok || string(gotBytes) != "\x00\x01\x02\xff" {
		t.Fatalf("bytea raw rpc args = %#v", runner.queryArgs)
	}
}

func TestContentNegotiationCSVAndSingularError(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`[{"id":1,"owner_id":2},{"id":2,"owner_id":3}]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id,owner_id", nil)
	req.Header.Set("Accept", "text/csv")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("csv status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("csv content-type = %q", got)
	}
	if got := rr.Body.String(); got != "id,owner_id\n1,2\n2,3" {
		t.Fatalf("csv body = %q", got)
	}

	req = authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Accept", "application/vnd.pgrst.object+json")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotAcceptable {
		t.Fatalf("singular status = %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"code":"PGRST116"`) {
		t.Fatalf("singular body = %s", rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"message":"Cannot coerce the result to a single JSON object"`) {
		t.Fatalf("singular message = %s", rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "" {
		t.Fatalf("singular content-range = %q", got)
	}
}

func TestCustomMediaHandlerRunsDatabaseAggregate(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte("1:widget")}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?id=eq.1", nil)
	req.Header.Set("Accept", "text/plain")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("content-type = %q", got)
	}
	if got := rr.Body.String(); got != "1:widget" {
		t.Fatalf("body = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."widgets_plain"(_postgrest_t::"public"."widgets")`) {
		t.Fatalf("custom handler sql = %s", sql)
	}
}

func TestCustomMediaHandlerMutationRepresentation(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte("3:created"), affected: 1}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/widgets", strings.NewReader(`{"id":3,"owner_id":9}`))
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("Prefer", "return=representation")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Body.String(); got != "3:created" {
		t.Fatalf("body = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `with _postgrest_mutation as (insert into "public"."widgets"`) ||
		!strings.Contains(sql, `"public"."widgets_plain"(_postgrest_result::"public"."widgets")`) {
		t.Fatalf("custom mutation sql = %s", sql)
	}
}

func TestCustomScalarRPCMediaHandler(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte("hello")}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/rpc/welcome", nil)
	req.Header.Set("Accept", "text/plain")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("content-type = %q", got)
	}
	if got := rr.Body.String(); got != "hello" {
		t.Fatalf("body = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `select coalesce("public"."welcome"(), ''::"public"."text/plain")`) {
		t.Fatalf("custom scalar rpc sql = %s", sql)
	}
}

func TestSetReturningRPCHEADWithoutCountKeepsUnknownTotal(t *testing.T) {
	count := int64(1)
	runner := &fakeRunner{countValue: &count}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodHead, "/p/demo/rest/v1/rpc/list_widgets?select=id&limit=1&offset=1", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "1-1/*" {
		t.Fatalf("Content-Range = %q", got)
	}
	if rr.Body.Len() != 0 {
		t.Fatalf("HEAD body = %q", rr.Body.String())
	}
}

func TestSetReturningRPCPOSTCountExactUsesTotalAndPartialStatus(t *testing.T) {
	count := int64(2)
	runner := &fakeRunner{countValue: &count, readJSON: []byte(`[{"id":4}]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodPost, "/p/demo/rest/v1/rpc/list_widgets?limit=1&offset=1", nil)
	req.Header.Set("Prefer", "count=exact")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "1-1/2" {
		t.Fatalf("Content-Range = %q", got)
	}
	if got := rr.Header().Get("Preference-Applied"); got != "count=exact" {
		t.Fatalf("Preference-Applied = %q", got)
	}
	if got := rr.Body.String(); got != `[{"id":4}]` {
		t.Fatalf("body = %q", got)
	}
}

func TestScalarGETRPCUsesDirectPlannerAndRepeatedArgumentSemantics(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`"Hello, world"`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/rpc/sayhello?name=ignored&name=world", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Body.String(); got != `"Hello, world"` {
		t.Fatalf("body = %q", got)
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/*" {
		t.Fatalf("Content-Range = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `select coalesce(to_json("public"."sayhello"("name" => $1)), 'null'::json)`) {
		t.Fatalf("scalar rpc sql = %s", sql)
	}
	if len(runner.queryArgs) == 0 || len(runner.queryArgs[0]) != 1 || runner.queryArgs[0][0] != "world" {
		t.Fatalf("query args = %#v", runner.queryArgs)
	}
}

func TestScalarGETRPCCountExactUsesTotalOne(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`"Hello, world"`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/rpc/sayhello?name=world", nil)
	req.Header.Set("Prefer", "count=exact")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-0/1" {
		t.Fatalf("Content-Range = %q", got)
	}
	if got := rr.Header().Get("Preference-Applied"); got != "count=exact" {
		t.Fatalf("Preference-Applied = %q", got)
	}
}

func TestRPCFunctionSettingsAreAppliedBeforeExecution(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`"runtime"`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/rpc/runtime_tuned", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if runner.schemaTxCalls != 1 {
		t.Fatalf("schema tx calls = %d", runner.schemaTxCalls)
	}
	if runner.session.IsolationLevel != "serializable" {
		t.Fatalf("session isolation = %q", runner.session.IsolationLevel)
	}
	joined := strings.Join(runner.queries, "\n")
	if !strings.Contains(joined, "set_config('default_transaction_isolation'") {
		t.Fatalf("isolation setting was not applied: %s", joined)
	}
	if !strings.Contains(joined, "set_config($1, $2, true)") {
		t.Fatalf("function setting was not applied: %s", joined)
	}
	if len(runner.queryArgs) < 2 || runner.queryArgs[1][0] != "default_transaction_isolation" || runner.queryArgs[1][1] != "serializable" {
		t.Fatalf("function setting args = %#v", runner.queryArgs)
	}
	if !strings.Contains(joined, `"public"."runtime_tuned"()`) {
		t.Fatalf("rpc call not executed: %s", joined)
	}
}

func TestVoidRPCReturnsNoContentWithoutJSONContentType(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			var body io.Reader
			if method == http.MethodPost {
				body = strings.NewReader(`{}`)
			}
			req := authedRequest(t, method, "/p/demo/rest/v1/rpc/ret_void", body)
			if method == http.MethodPost {
				req.Header.Set("Content-Type", "application/json")
			}
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusNoContent {
				t.Fatalf("status = %d body=%q", rr.Code, rr.Body.String())
			}
			if rr.Body.Len() != 0 {
				t.Fatalf("body = %q", rr.Body.String())
			}
			if got := rr.Header().Get("Content-Range"); got != "0-0/*" {
				t.Fatalf("Content-Range = %q", got)
			}
			if got := rr.Header().Get("Content-Type"); got != "" {
				t.Fatalf("Content-Type = %q", got)
			}
			if !strings.Contains(strings.Join(runner.queries, "\n"), `"public"."ret_void"()`) {
				t.Fatalf("void rpc was not executed: %s", strings.Join(runner.queries, "\n"))
			}
		})
	}
}

func TestCustomSetReturningRPCMediaHandler(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte("1:widget")}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/rpc/list_widgets", nil)
	req.Header.Set("Accept", "text/plain")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Body.String(); got != "1:widget" {
		t.Fatalf("body = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."widgets_plain"(_postgrest_t::"public"."widgets")`) {
		t.Fatalf("custom set-returning rpc sql = %s", sql)
	}
}

// A set-returning routine runs once per request: the page body and its row
// count come from the same statement, as in PostgREST, instead of a count query
// followed by the body query. HEAD still only counts.
func TestSetReturningRPCExecutesRoutineOnce(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		calls        int
		contentRange string
	}{
		{http.MethodGet, "/p/demo/rest/v1/rpc/list_widgets?select=id", 1, "0-1/*"},
		{http.MethodGet, "/p/demo/rest/v1/rpc/list_widgets?select=id,owners(id)", 1, "0-1/*"},
		{http.MethodPost, "/p/demo/rest/v1/rpc/list_widgets?select=id,owners(id)", 1, "0-1/*"},
		{http.MethodHead, "/p/demo/rest/v1/rpc/list_widgets?select=id", 1, "0-41/*"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			runner := &fakeRunner{readJSON: []byte(`[{"id":1},{"id":2}]`)}
			srv := testServer(t, runner)
			req := authedRequest(t, tc.method, tc.path, nil)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			calls := 0
			for _, sql := range runner.queries {
				calls += strings.Count(sql, `"public"."list_widgets"(`)
			}
			if calls != tc.calls {
				t.Fatalf("routine calls = %d, want %d: %s", calls, tc.calls, strings.Join(runner.queries, "\n"))
			}
			if got := rr.Header().Get("Content-Range"); got != tc.contentRange {
				t.Fatalf("Content-Range = %q, want %q", got, tc.contentRange)
			}
		})
	}
}

// Relation reads take the returned row count from PostgreSQL with the body
// rather than parsing the body to count its rows.
func TestRelationReadCountsRowsInStatement(t *testing.T) {
	runner := &fakeRunner{readJSON: []byte(`[{"id":1},{"id":2},{"id":3}]`)}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Range"); got != "0-2/*" {
		t.Fatalf("Content-Range = %q", got)
	}
	queries := strings.Join(runner.queries, "\n")
	if !strings.Contains(queries, "select coalesce(json_agg(_postgrest_page), '[]'::json), count(*) from (") {
		t.Fatalf("read did not count rows in its statement: %s", queries)
	}
}

func TestRPCReadDoesNotSetContentLocation(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/rpc/list_widgets?select=id", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Location"); got != "" {
		t.Fatalf("content-location = %q", got)
	}
}

func TestPlanAcceptRunsExplain(t *testing.T) {
	runner := &fakeRunner{planRows: []string{`[{"Plan":{"Node Type":"Aggregate"}}]`}}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Accept", `application/vnd.pgrst.plan+json; for="application/json"; options=verbose|settings`)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != `application/vnd.pgrst.plan+json; for="application/json"; options=verbose|settings; charset=utf-8` {
		t.Fatalf("plan content-type = %q", got)
	}
	if got := rr.Header().Get("Content-Location"); got != "" {
		t.Fatalf("plan content-location = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	for _, want := range []string{"explain (format json", "verbose true", "settings true"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("plan sql missing %q in %s", want, sql)
		}
	}
}

func TestPlanAcceptForObjectUsesSingularReadPlan(t *testing.T) {
	runner := &fakeRunner{planRows: []string{`[{"Plan":{"Node Type":"Aggregate"}}]`}}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets?select=id", nil)
	req.Header.Set("Accept", `application/vnd.pgrst.plan+json; for="application/vnd.pgrst.object"`)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != `application/vnd.pgrst.plan+json; for="application/vnd.pgrst.object+json"; charset=utf-8` {
		t.Fatalf("plan content-type = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `coalesce((json_agg(_postgrest_t) -> 0), 'null'::json) AS body`) {
		t.Fatalf("object plan should use singular aggregate: %s", sql)
	}
	if strings.Contains(sql, `coalesce(json_agg(_postgrest_t), '[]') AS body`) {
		t.Fatalf("object plan should not use array aggregate: %s", sql)
	}
}

func TestPlanAcceptForCustomRelationUsesMediaHandlerBody(t *testing.T) {
	runner := &fakeRunner{planRows: []string{`[{"Plan":{"Node Type":"Aggregate"}}]`}}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets", nil)
	req.Header.Set("Accept", `application/vnd.pgrst.plan+json; for="text/plain"; options=verbose`)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != `application/vnd.pgrst.plan+json; for="text/plain"; options=verbose; charset=utf-8` {
		t.Fatalf("plan content-type = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	if !strings.Contains(sql, `"public"."widgets_plain"(_postgrest_t::"public"."widgets") AS body`) {
		t.Fatalf("custom plan should use media handler aggregate: %s", sql)
	}
}

func TestPlanAcceptForScalarRPCUsesPgrstScalarPlan(t *testing.T) {
	runner := &fakeRunner{planRows: []string{`[{"Plan":{"Node Type":"Function Scan"}}]`}}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/rpc/welcome", nil)
	req.Header.Set("Accept", `application/vnd.pgrst.plan+json; for="text/plain"; options=verbose`)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != `application/vnd.pgrst.plan+json; for="text/plain"; options=verbose; charset=utf-8` {
		t.Fatalf("plan content-type = %q", got)
	}
	sql := strings.Join(runner.queries, "\n")
	for _, want := range []string{
		`"welcome"."pgrst_scalar" AS body`,
		`FROM "public"."welcome"() WITH ORDINALITY AS "welcome"("pgrst_scalar", ordinality)`,
		`(SELECT null AS "pgrst_scalar") AS _pgrst_scalar_disambiguate`,
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("scalar rpc plan missing %q in %s", want, sql)
		}
	}
	if strings.Contains(sql, `coalesce(to_json("public"."welcome"())`) {
		t.Fatalf("scalar rpc plan used response SQL: %s", sql)
	}
}

func TestPlanAcceptIsRejectedWhenDisabled(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "relation", method: http.MethodGet, path: "/p/demo/rest/v1/widgets?select=id"},
		{name: "rpc", method: http.MethodGet, path: "/p/demo/rest/v1/rpc/list_widgets?select=id"},
		{name: "mutation", method: http.MethodDelete, path: "/p/demo/rest/v1/widgets?id=eq.1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			srv.cfg.DBPlanEnabled = false
			req := authedRequest(t, tc.method, tc.path, nil)
			req.Header.Set("Accept", `application/vnd.pgrst.plan`)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusNotAcceptable {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			assertPGRSTError(t, rr.Body.String(), "PGRST107", "None of these media types are available: application/vnd.pgrst.plan")
			if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST107" {
				t.Fatalf("proxy-status = %q", got)
			}
			if len(runner.queries) != 0 {
				t.Fatalf("plan rejection should not run database queries: %#v", runner.queries)
			}
		})
	}
}

func TestOpenAPIDisabledReturnsPGRST126WithoutDatabase(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.OpenAPIMode = "disabled"
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/", nil)
	req.Header.Set("Accept", "application/openapi+json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	assertPGRSTError(t, rr.Body.String(), "PGRST126", "Root endpoint metadata is disabled")
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST126" {
		t.Fatalf("proxy-status = %q", got)
	}
	if len(runner.queries) != 0 {
		t.Fatalf("openapi disabled should not run database queries: %#v", runner.queries)
	}
}

func TestOpenAPIFollowPrivilegesUsesProjectCompatibilityProfile(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	srv.cfg.CompatProfile = compat.V12
	registry, err := multiproject.NewRegistry(srv.cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.registry = registry

	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/", nil)
	req.Header.Set("Accept", "application/openapi+json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var spec map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	info := spec["info"].(map[string]any)
	docs := spec["externalDocs"].(map[string]any)
	id := spec["definitions"].(map[string]any)["widgets"].(map[string]any)["properties"].(map[string]any)["id"].(map[string]any)
	prefer := spec["parameters"].(map[string]any)["preferParams"].(map[string]any)
	if info["version"] != "12.2.3" || docs["url"] != "https://postgrest.org/en/v12/references/api.html" || id["format"] != "integer" {
		t.Fatalf("v12 OpenAPI metadata = %#v %#v %#v", info, docs, id)
	}
	enum := prefer["enum"].([]any)
	if len(enum) != 1 || enum[0] != "params=single-object" {
		t.Fatalf("v12 preferParams = %#v", prefer)
	}
}

func TestOpenAPIDefaultHostUsesListeningAddress(t *testing.T) {
	for _, tc := range []struct {
		listen string
		want   string
	}{
		{listen: ":3000", want: "0.0.0.0:3000"},
		{listen: "127.0.0.1:3001", want: "127.0.0.1:3001"},
	} {
		if got := openAPIDefaultHost(tc.listen); got != tc.want {
			t.Fatalf("openAPIDefaultHost(%q) = %q want %q", tc.listen, got, tc.want)
		}
	}
}

func TestDBRootSpecRoutesRootToRoutine(t *testing.T) {
	tests := []struct {
		name        string
		accept      string
		contentType string
	}{
		{name: "openapi", accept: "application/openapi+json", contentType: "application/openapi+json; charset=utf-8"},
		{name: "json", accept: "application/json", contentType: "application/json; charset=utf-8"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{readJSON: []byte(`{"swagger":"2.0"}`)}
			srv := testServer(t, runner)
			srv.cfg.DBRootSpec = "root"
			req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/", nil)
			req.Header.Set("Accept", tc.accept)
			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("Content-Type"); got != tc.contentType {
				t.Fatalf("content-type = %q", got)
			}
			if got := strings.TrimSpace(rr.Body.String()); got != `{"swagger":"2.0"}` {
				t.Fatalf("body = %s", got)
			}
			sql := strings.Join(runner.queries, "\n")
			if !strings.Contains(sql, `select coalesce("public"."root"()::json, 'null'::json)`) {
				t.Fatalf("root spec sql = %s", sql)
			}
		})
	}
}

func TestProfileHeaderAndUnknownProfileError(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets", nil)
	req.Header.Set("Accept-Profile", "public")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("profile status = %d body=%s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Profile"); got != "public" {
		t.Fatalf("content-profile = %q", got)
	}

	req = authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets", nil)
	req.Header.Set("Accept-Profile", "private")
	rr = httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotAcceptable {
		t.Fatalf("unknown profile status = %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"code":"PGRST106"`) || !strings.Contains(rr.Body.String(), "Only the following schemas are exposed: public") {
		t.Fatalf("unknown profile body = %s", rr.Body.String())
	}
}

func TestMissingAuthIsRejected(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := httptest.NewRequest(http.MethodGet, "/p/demo/rest/v1/widgets", nil)
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"code":"PGRST302"`) {
		t.Fatalf("body = %s", rr.Body.String())
	}
	if got := rr.Header().Get("Proxy-Status"); got != "PostgREST; error=PGRST302" {
		t.Fatalf("proxy-status = %q", got)
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("www-authenticate = %q", got)
	}
}

func TestExpiredJWTIncludesBearerChallenge(t *testing.T) {
	runner := &fakeRunner{}
	srv := testServer(t, runner)
	req := httptest.NewRequest(http.MethodGet, "/p/demo/rest/v1/widgets", nil)
	req.Header.Set("Authorization", "Bearer "+mintHTTPTestJWT(t, auth.DeriveSharedJWTSecret("master", "demo"), map[string]any{
		"role": "authenticated",
		"exp":  time.Unix(1, 0).Unix(),
	}))
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `"code":"PGRST303"`) || !strings.Contains(rr.Body.String(), `"message":"JWT expired"`) {
		t.Fatalf("body = %s", rr.Body.String())
	}
	if got := rr.Header().Get("WWW-Authenticate"); got != `Bearer error="invalid_token", error_description="JWT expired"` {
		t.Fatalf("www-authenticate = %q", got)
	}
}

func TestInvalidJWTSignatureUsesCompatibilityProfileMessage(t *testing.T) {
	tests := []struct {
		name    string
		profile compat.Profile
		message string
		proxy   string
	}{
		{
			name: "v15", profile: compat.V15,
			message: "JWT cryptographic operation failed", proxy: "PostgREST; error=PGRST301",
		},
		{name: "v12", profile: compat.V12, message: "JWSError JWSInvalidSignature"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{}
			srv := testServer(t, runner)
			srv.cfg.CompatProfile = tc.profile
			registry, err := multiproject.NewRegistry(srv.cfg)
			if err != nil {
				t.Fatal(err)
			}
			srv.registry = registry

			req := authedRequest(t, http.MethodGet, "/p/demo/rest/v1/widgets", nil)
			parts := strings.Split(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), ".")
			signature, err := base64.RawURLEncoding.DecodeString(parts[2])
			if err != nil {
				t.Fatal(err)
			}
			signature[len(signature)-1] ^= 1
			req.Header.Set("Authorization", "Bearer "+parts[0]+"."+parts[1]+"."+base64.RawURLEncoding.EncodeToString(signature))

			rr := httptest.NewRecorder()
			srv.ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
			}
			assertPGRSTError(t, rr.Body.String(), "PGRST301", tc.message)
			wantChallenge := `Bearer error="invalid_token", error_description="` + tc.message + `"`
			if got := rr.Header().Get("WWW-Authenticate"); got != wantChallenge {
				t.Fatalf("www-authenticate = %q, want %q", got, wantChallenge)
			}
			if got := rr.Header().Get("Proxy-Status"); got != tc.proxy {
				t.Fatalf("proxy-status = %q, want %q", got, tc.proxy)
			}
		})
	}
}

func authedRequest(t *testing.T, method, path string, body io.Reader) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Authorization", "Bearer "+mintHTTPTestJWT(t, auth.DeriveSharedJWTSecret("master", "demo"), map[string]any{
		"role": "authenticated",
		"exp":  time.Unix(2000, 0).Unix(),
	}))
	return req
}

func mintHTTPTestJWT(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	unsigned := header + "." + payload
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
