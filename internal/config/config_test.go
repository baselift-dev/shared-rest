package config

import (
	"os"
	"testing"
	"time"

	"github.com/verdent/shared-rest/internal/compat"
)

func TestCompatibilityProfileDefaultsToV12AndValidatesV15(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("POSTGREST_COMPAT_PROFILE", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CompatProfile != compat.V12 {
		t.Fatalf("default profile = %q", cfg.CompatProfile)
	}

	t.Setenv("POSTGREST_COMPAT_PROFILE", "12.2.3")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CompatProfile != compat.V12 {
		t.Fatalf("v12 profile = %q", cfg.CompatProfile)
	}

	t.Setenv("POSTGREST_COMPAT_PROFILE", "v15")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CompatProfile != compat.V15 {
		t.Fatalf("v15 profile = %q", cfg.CompatProfile)
	}

	t.Setenv("POSTGREST_COMPAT_PROFILE", "v14")
	if _, err := Load(); err == nil {
		t.Fatal("expected unsupported compatibility profile error")
	}
}

func TestDefaultCORSExposeHeadersIncludePostgRESTAndSharedHeaders(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("CORS_EXPOSE_HEADERS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, header := range cfg.CORSExposeHeaders {
		seen[header] = true
	}
	for _, want := range []string{
		"Content-Location",
		"Content-Range",
		"Content-Profile",
		"Preference-Applied",
		"Proxy-Status",
		"X-Supabase-Rest-Requires-Dedicated",
	} {
		if !seen[want] {
			t.Fatalf("default CORS exposed headers missing %s in %#v", want, cfg.CORSExposeHeaders)
		}
	}
}

func TestDefaultCORSAllowedHeadersIncludeNativeRangeUnit(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("CORS_ALLOWED_HEADERS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, header := range cfg.CORSAllowedHeaders {
		seen[header] = true
	}
	for _, want := range []string{"range", "range-unit"} {
		if !seen[want] {
			t.Fatalf("default CORS allowed headers missing %s in %#v", want, cfg.CORSAllowedHeaders)
		}
	}
}

func TestDBTxEndParsing(t *testing.T) {
	tests := []struct {
		raw           string
		rollbackAll   bool
		allowOverride bool
	}{
		{raw: "", rollbackAll: false, allowOverride: false},
		{raw: "commit", rollbackAll: false, allowOverride: false},
		{raw: "commit-allow-override", rollbackAll: false, allowOverride: true},
		{raw: "rollback", rollbackAll: true, allowOverride: false},
		{raw: "rollback-allow-override", rollbackAll: true, allowOverride: true},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			rollbackAll, allowOverride, err := parseTxEnd(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if rollbackAll != tc.rollbackAll || allowOverride != tc.allowOverride {
				t.Fatalf("parseTxEnd(%q) = rollbackAll=%v allowOverride=%v", tc.raw, rollbackAll, allowOverride)
			}
		})
	}

	if _, _, err := parseTxEnd("invalid"); err == nil {
		t.Fatal("expected invalid tx end error")
	}
}

func TestAppSettingsConfigParsing(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("PGRST_APP_SETTINGS", "app_host=localhost,app.settings.api_origin=https://example.test,tenant_id=ignored,bad-name=ignored")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.AppSettings["app_host"]; got != "localhost" {
		t.Fatalf("app_host = %q", got)
	}
	if got := cfg.AppSettings["api_origin"]; got != "https://example.test" {
		t.Fatalf("api_origin = %q", got)
	}
	if _, ok := cfg.AppSettings["tenant_id"]; ok {
		t.Fatalf("tenant_id should not be configurable: %#v", cfg.AppSettings)
	}
	if _, ok := cfg.AppSettings["bad-name"]; ok {
		t.Fatalf("invalid key should be ignored: %#v", cfg.AppSettings)
	}
}

func TestRuntimeFeatureFlagsDefaultAndCanBeChanged(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("DB_AGGREGATES_ENABLED", "")
	t.Setenv("DB_PLAN_ENABLED", "")
	t.Setenv("OPENAPI_MODE", "")
	t.Setenv("DB_ROOT_SPEC", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// Off by default, as in PostgREST: aggregates are a cost risk and plans expose query shapes.
	if cfg.DBAggregatesEnabled {
		t.Fatal("expected aggregates to be disabled by default")
	}
	if cfg.DBPlanEnabled {
		t.Fatal("expected plan output to be disabled by default")
	}
	if cfg.OpenAPIMode != "follow-privileges" {
		t.Fatalf("openapi mode = %q", cfg.OpenAPIMode)
	}
	if cfg.DBRootSpec != "" {
		t.Fatalf("root spec = %q", cfg.DBRootSpec)
	}
	if len(cfg.DBExtraSearchPath) != 1 || cfg.DBExtraSearchPath[0] != "public" {
		t.Fatalf("default DBExtraSearchPath = %#v", cfg.DBExtraSearchPath)
	}

	t.Setenv("DB_AGGREGATES_ENABLED", "true")
	t.Setenv("DB_PLAN_ENABLED", "true")
	t.Setenv("OPENAPI_MODE", "disabled")
	t.Setenv("DB_ROOT_SPEC", "api_root")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DBAggregatesEnabled {
		t.Fatal("expected aggregates to be enabled")
	}
	if !cfg.DBPlanEnabled {
		t.Fatal("expected plan output to be enabled")
	}
	if cfg.OpenAPIMode != "disabled" {
		t.Fatalf("openapi mode = %q", cfg.OpenAPIMode)
	}
	if cfg.DBRootSpec != "api_root" {
		t.Fatalf("root spec = %q", cfg.DBRootSpec)
	}

	t.Setenv("OPENAPI_MODE", "ignore-privileges")
	t.Setenv("DB_ROOT_SPEC", "public.root")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpenAPIMode != "ignore-privileges" {
		t.Fatalf("openapi mode = %q", cfg.OpenAPIMode)
	}
	if cfg.DBRootSpec != "root" {
		t.Fatalf("root spec = %q", cfg.DBRootSpec)
	}

	t.Setenv("OPENAPI_MODE", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid openapi mode error")
	}
	t.Setenv("OPENAPI_MODE", "")
	t.Setenv("DB_ROOT_SPEC", "bad-root")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid root spec error")
	}
}

func TestPostgRESTConfigAliases(t *testing.T) {
	for _, key := range []string{
		"DB_TX_END",
		"DB_MAX_ROWS",
		"DB_TIMEZONE_ENABLED",
		"DB_AGGREGATES_ENABLED",
		"DB_PLAN_ENABLED",
		"OPENAPI_MODE",
		"DB_ROOT_SPEC",
		"JWT_AUD",
		"JWT_ROLE_CLAIM_KEY",
		"JWT_JWKS",
		"JWT_SECRET",
		"JWT_SECRET_IS_BASE64",
		"DB_ANON_ROLE",
		"DB_SCHEMAS",
		"DB_EXTRA_SEARCH_PATH",
		"DB_PRE_REQUEST",
		"OPENAPI_SECURITY_ACTIVE",
		"OPENAPI_SERVER_PROXY_URI",
		"DB_CHANNEL",
		"DB_CHANNEL_ENABLED",
		"DB_CHANNEL_DSN",
		"SERVER_TIMING_ENABLED",
		"SERVER_TRACE_HEADER",
		"TENANT_POOL_MAX_CONNS",
	} {
		unsetEnv(t, key)
	}

	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("PGRST_DB_TX_END", "rollback-allow-override")
	t.Setenv("PGRST_DB_MAX_ROWS", "42")
	t.Setenv("PGRST_DB_POOL", "7")
	t.Setenv("PGRST_DB_TIMEZONE_ENABLED", "false")
	t.Setenv("PGRST_DB_AGGREGATES_ENABLED", "true")
	t.Setenv("PGRST_DB_PLAN_ENABLED", "true")
	t.Setenv("PGRST_OPENAPI_MODE", "ignore-privileges")
	t.Setenv("PGRST_DB_ROOT_SPEC", "public.alias_root")
	t.Setenv("PGRST_JWT_AUD", "aud1,aud2")
	t.Setenv("PGRST_JWT_ROLE_CLAIM_KEY", "app_metadata.role")
	t.Setenv("PGRST_JWT_JWKS", `{"keys":[]}`)
	t.Setenv("PGRST_JWT_SECRET", "single-project-secret")
	t.Setenv("PGRST_JWT_SECRET_IS_BASE64", "true")
	t.Setenv("PGRST_DB_ANON_ROLE", "web_anon")
	t.Setenv("ALLOWED_DB_ROLES", "web_anon,authenticated,service_role")
	t.Setenv("PGRST_DB_SCHEMAS", "api,public")
	t.Setenv("PGRST_DB_EXTRA_SEARCH_PATH", "extensions,private")
	t.Setenv("PGRST_DB_PRE_REQUEST", "api.check_request")
	t.Setenv("PGRST_OPENAPI_SECURITY_ACTIVE", "true")
	t.Setenv("PGRST_OPENAPI_SERVER_PROXY_URI", "https://api.example.test")
	t.Setenv("PGRST_DB_CHANNEL", "pgrst_reload")
	t.Setenv("PGRST_DB_CHANNEL_ENABLED", "true")
	t.Setenv("PGRST_DB_CHANNEL_DSN", "postgres://listener@example/db")
	t.Setenv("PGRST_SERVER_TIMING_ENABLED", "true")
	t.Setenv("PGRST_SERVER_TRACE_HEADER", "X-Request-Id")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.DBTxRollbackAll || !cfg.DBTxAllowOverride {
		t.Fatalf("tx alias did not apply: rollbackAll=%v allowOverride=%v", cfg.DBTxRollbackAll, cfg.DBTxAllowOverride)
	}
	if cfg.DBMaxRows != 42 {
		t.Fatalf("DBMaxRows = %d", cfg.DBMaxRows)
	}
	if cfg.PoolMaxConns != 7 {
		t.Fatalf("PoolMaxConns = %d", cfg.PoolMaxConns)
	}
	if cfg.DBTimezoneEnabled {
		t.Fatal("expected timezone alias to disable timezone preference")
	}
	if !cfg.DBAggregatesEnabled {
		t.Fatal("expected aggregates alias to enable aggregates")
	}
	if !cfg.DBPlanEnabled {
		t.Fatal("expected plan alias to enable plan output")
	}
	if cfg.OpenAPIMode != "ignore-privileges" {
		t.Fatalf("OpenAPIMode = %q", cfg.OpenAPIMode)
	}
	if cfg.DBRootSpec != "alias_root" {
		t.Fatalf("DBRootSpec = %q", cfg.DBRootSpec)
	}
	if len(cfg.JWTAudiences) != 2 || cfg.JWTAudiences[0] != "aud1" || cfg.JWTAudiences[1] != "aud2" {
		t.Fatalf("JWTAudiences = %#v", cfg.JWTAudiences)
	}
	if cfg.JWTRoleClaimKey != "app_metadata.role" {
		t.Fatalf("JWTRoleClaimKey = %q", cfg.JWTRoleClaimKey)
	}
	if cfg.JWTJWKS != `{"keys":[]}` {
		t.Fatalf("JWTJWKS = %q", cfg.JWTJWKS)
	}
	if cfg.JWTSecret != "single-project-secret" {
		t.Fatalf("JWTSecret = %q", cfg.JWTSecret)
	}
	if !cfg.JWTSecretIsBase64 {
		t.Fatal("expected jwt base64 alias to apply")
	}
	if cfg.DefaultDBRole != "web_anon" {
		t.Fatalf("DefaultDBRole = %q", cfg.DefaultDBRole)
	}
	if len(cfg.Schemas) != 2 || cfg.Schemas[0] != "api" || cfg.Schemas[1] != "public" {
		t.Fatalf("Schemas = %#v", cfg.Schemas)
	}
	if len(cfg.DBExtraSearchPath) != 2 || cfg.DBExtraSearchPath[0] != "extensions" || cfg.DBExtraSearchPath[1] != "private" {
		t.Fatalf("DBExtraSearchPath = %#v", cfg.DBExtraSearchPath)
	}
	if cfg.PreRequestSQL != `select "api"."check_request"()` {
		t.Fatalf("PreRequestSQL = %q", cfg.PreRequestSQL)
	}
	if !cfg.OpenAPISecurityActive || cfg.OpenAPIServerProxyURI != "https://api.example.test" {
		t.Fatalf("openapi config = active:%v proxy:%q", cfg.OpenAPISecurityActive, cfg.OpenAPIServerProxyURI)
	}
	if cfg.DBChannel != "pgrst_reload" || !cfg.DBChannelEnabled || cfg.DBChannelDSN != "postgres://listener@example/db" {
		t.Fatalf("db channel config = channel:%q enabled:%v dsn:%q", cfg.DBChannel, cfg.DBChannelEnabled, cfg.DBChannelDSN)
	}
	if !cfg.ServerTimingEnabled {
		t.Fatal("expected server timing alias to apply")
	}
	if cfg.ServerTraceHeader != "X-Request-Id" {
		t.Fatalf("ServerTraceHeader = %q", cfg.ServerTraceHeader)
	}

	t.Setenv("DB_ROOT_SPEC", "primary_root")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DBRootSpec != "primary_root" {
		t.Fatalf("primary DB_ROOT_SPEC should win, got %q", cfg.DBRootSpec)
	}

	t.Setenv("DB_ROOT_SPEC", "")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DBRootSpec != "" {
		t.Fatalf("explicit empty DB_ROOT_SPEC should suppress alias, got %q", cfg.DBRootSpec)
	}
}

func TestJWTRoleClaimKeyValidation(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("PGRST_JWT_ROLE_CLAIM_KEY", `.app_metadata.roles[?(@ ^== "billing")][0:13]`)
	if _, err := Load(); err != nil {
		t.Fatalf("valid role claim key rejected: %v", err)
	}

	t.Setenv("PGRST_JWT_ROLE_CLAIM_KEY", `.app_metadata.roles[bad]`)
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid role claim key error")
	}
}

func TestPreRequestSQLOverridesFunctionAlias(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("DB_PRE_REQUEST_SQL", "select custom_pre_request()")
	t.Setenv("PGRST_DB_PRE_REQUEST", "api.check_request")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PreRequestSQL != "select custom_pre_request()" {
		t.Fatalf("PreRequestSQL = %q", cfg.PreRequestSQL)
	}
}

func TestPgSafeUpdatePreRequestIsRecognized(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("PGRST_DB_PRE_REQUEST", "test.load_safeupdate")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PgSafeUpdateEnabled {
		t.Fatal("expected PgSafeUpdateEnabled for test.load_safeupdate pre-request")
	}
	if cfg.PreRequestSQL != `select "test"."load_safeupdate"()` {
		t.Fatalf("PreRequestSQL = %q", cfg.PreRequestSQL)
	}
}

func TestPostgRESTCompatibilityConfigValidation(t *testing.T) {
	if _, err := parsePreRequest("", "bad-name"); err == nil {
		t.Fatal("expected invalid pre-request function to fail")
	}
	if _, err := parseConfigIdentifier("DB_CHANNEL", "bad-channel"); err == nil {
		t.Fatal("expected invalid db channel to fail")
	}
}

func TestProjectRegistryRefreshIntervalConfig(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("PROJECT_REGISTRY_REFRESH_INTERVAL", "250ms")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RegistryRefreshInterval != 250*time.Millisecond {
		t.Fatalf("RegistryRefreshInterval = %s", cfg.RegistryRefreshInterval)
	}
}

func TestPoolProtectionDefaults(t *testing.T) {
	t.Setenv("AUTH_REQUIRED", "false")
	t.Setenv("DB_HOST", "127.0.0.1")
	t.Setenv("DB_USER", "postgres")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PoolMaxWaiters != 64 || cfg.PoolAcquireTimeout != 2*time.Second {
		t.Fatalf("pool protection defaults = waiters:%d timeout:%s", cfg.PoolMaxWaiters, cfg.PoolAcquireTimeout)
	}
	if cfg.PoolMaxConns != 10 {
		t.Fatalf("PoolMaxConns = %d, want PostgREST's db-pool default 10", cfg.PoolMaxConns)
	}
	if cfg.ReadRetryBudgetPerSec != 100 || cfg.ReadRetryCircuitFailures != 5 || cfg.ReadRetryCircuitOpen != 5*time.Second {
		t.Fatalf("retry protection defaults = budget:%d failures:%d open:%s", cfg.ReadRetryBudgetPerSec, cfg.ReadRetryCircuitFailures, cfg.ReadRetryCircuitOpen)
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, old)
			return
		}
		_ = os.Unsetenv(key)
	})
}
