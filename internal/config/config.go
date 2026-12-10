package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/verdent/shared-rest/internal/auth"
	"github.com/verdent/shared-rest/internal/compat"
)

var configIdentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Config struct {
	CompatProfile            compat.Profile
	ListenAddr               string
	DefaultProjectRef        string
	ProjectRefHeader         string
	PublicPathPrefix         string
	RegistryFile             string
	RegistryRefreshInterval  time.Duration
	DatabaseURLTemplate      string
	DBHost                   string
	DBPort                   string
	DBUser                   string
	DBPassword               string
	DBSSLMode                string
	DBNameTemplate           string
	JWTSecret                string
	JWTMasterSecret          string
	JWTAudiences             []string
	JWTRoleClaimKey          string
	JWTJWKS                  string
	JWTSecretIsBase64        bool
	AllowedDBRoles           map[string]bool
	DefaultDBRole            string
	AuthRequired             bool
	Schemas                  []string
	DBExtraSearchPath        []string
	AppSettings              map[string]string
	TenantGuardSQL           string
	PreRequestSQL            string
	PreRequestFunction       string
	PgSafeUpdateEnabled      bool
	OpenAPIMode              string
	OpenAPISecurityActive    bool
	OpenAPIServerProxyURI    string
	DBRootSpec               string
	DBChannel                string
	DBChannelEnabled         bool
	DBChannelDSN             string
	RequestTimeout           time.Duration
	ServerReadHeaderTimeout  time.Duration
	ServerIdleTimeout        time.Duration
	ServerTimingEnabled      bool
	ServerTraceHeader        string
	ShutdownTimeout          time.Duration
	DrainSleep               time.Duration
	MaxBodyBytes             int64
	DBMaxRows                int64
	DBTimezoneEnabled        bool
	DBTxRollbackAll          bool
	DBTxAllowOverride        bool
	DBAggregatesEnabled      bool
	DBPlanEnabled            bool
	PoolMaxConns             int32
	PoolMaxEntries           int
	PoolMaxWaiters           int
	PoolAcquireTimeout       time.Duration
	PoolMaxIdle              time.Duration
	PoolMaxLifetime          time.Duration
	DBMaxInFlight            int
	ReadRetryAttempts        int
	ReadRetryBackoff         time.Duration
	ReadRetryJitter          time.Duration
	ReadRetryBudgetPerSec    int
	ReadRetryCircuitFailures int
	ReadRetryCircuitOpen     time.Duration
	SchemaCacheTTL           time.Duration
	SchemaCacheMaxEntries    int
	SchemaCacheReloadToken   string
	CORSAllowedOrigins       []string
	CORSAllowedHeaders       []string
	CORSExposeHeaders        []string
}

func Load() (Config, error) {
	cfg := Config{
		CompatProfile:            compat.Profile(env("POSTGREST_COMPAT_PROFILE", "v12")),
		ListenAddr:               env("LISTEN_ADDR", ":"+env("PORT", "3000")),
		DefaultProjectRef:        os.Getenv("DEFAULT_PROJECT_REF"),
		ProjectRefHeader:         env("PROJECT_REF_HEADER", "X-Supabase-Project-Ref"),
		PublicPathPrefix:         env("PUBLIC_PATH_PREFIX", "/p/"),
		RegistryFile:             os.Getenv("PROJECT_REGISTRY_FILE"),
		RegistryRefreshInterval:  envDur("PROJECT_REGISTRY_REFRESH_INTERVAL", 0),
		DatabaseURLTemplate:      envAlias("DATABASE_URL_TEMPLATE", "PGRST_DB_URI", ""),
		DBHost:                   os.Getenv("DB_HOST"),
		DBPort:                   env("DB_PORT", "5432"),
		DBUser:                   os.Getenv("DB_USER"),
		DBPassword:               os.Getenv("DB_PASSWORD"),
		DBSSLMode:                env("DB_SSLMODE", "disable"),
		DBNameTemplate:           env("DB_NAME_TEMPLATE", "tenant_{project_ref}"),
		JWTSecret:                envAlias("JWT_SECRET", "PGRST_JWT_SECRET", ""),
		JWTMasterSecret:          os.Getenv("SHARED_JWT_MASTER_SECRET"),
		JWTAudiences:             csv(envAlias("JWT_AUD", "PGRST_JWT_AUD", "")),
		JWTRoleClaimKey:          envAlias("JWT_ROLE_CLAIM_KEY", "PGRST_JWT_ROLE_CLAIM_KEY", "role"),
		JWTJWKS:                  envAlias("JWT_JWKS", "PGRST_JWT_JWKS", ""),
		JWTSecretIsBase64:        envBoolAlias("JWT_SECRET_IS_BASE64", "PGRST_JWT_SECRET_IS_BASE64", false),
		AllowedDBRoles:           setFromCSV(env("ALLOWED_DB_ROLES", "anon,authenticated,service_role")),
		DefaultDBRole:            envAlias("DB_ANON_ROLE", "PGRST_DB_ANON_ROLE", "anon"),
		AuthRequired:             envBool("AUTH_REQUIRED", true),
		Schemas:                  csv(envAlias("DB_SCHEMAS", "PGRST_DB_SCHEMAS", "public")),
		DBExtraSearchPath:        csv(envAlias("DB_EXTRA_SEARCH_PATH", "PGRST_DB_EXTRA_SEARCH_PATH", "public")),
		AppSettings:              parseAppSettings(envAlias("APP_SETTINGS", "PGRST_APP_SETTINGS", "")),
		TenantGuardSQL:           envAllowEmpty("TENANT_GUARD_SQL", "select auth.tenant_guard()"),
		PreRequestSQL:            os.Getenv("DB_PRE_REQUEST_SQL"),
		PreRequestFunction:       envAlias("DB_PRE_REQUEST", "PGRST_DB_PRE_REQUEST", ""),
		OpenAPIMode:              envAlias("OPENAPI_MODE", "PGRST_OPENAPI_MODE", "follow-privileges"),
		OpenAPISecurityActive:    envBoolAlias("OPENAPI_SECURITY_ACTIVE", "PGRST_OPENAPI_SECURITY_ACTIVE", false),
		OpenAPIServerProxyURI:    envAlias("OPENAPI_SERVER_PROXY_URI", "PGRST_OPENAPI_SERVER_PROXY_URI", ""),
		DBRootSpec:               envAlias("DB_ROOT_SPEC", "PGRST_DB_ROOT_SPEC", ""),
		DBChannel:                envAlias("DB_CHANNEL", "PGRST_DB_CHANNEL", "pgrst"),
		DBChannelEnabled:         envBoolAlias("DB_CHANNEL_ENABLED", "PGRST_DB_CHANNEL_ENABLED", false),
		DBChannelDSN:             envAlias("DB_CHANNEL_DSN", "PGRST_DB_CHANNEL_DSN", ""),
		RequestTimeout:           envDur("REQUEST_TIMEOUT", 30*time.Second),
		ServerReadHeaderTimeout:  envDur("SERVER_READ_HEADER_TIMEOUT", 10*time.Second),
		ServerIdleTimeout:        envDur("SERVER_IDLE_TIMEOUT", 120*time.Second),
		ServerTimingEnabled:      envBoolAlias("SERVER_TIMING_ENABLED", "PGRST_SERVER_TIMING_ENABLED", false),
		ServerTraceHeader:        envAlias("SERVER_TRACE_HEADER", "PGRST_SERVER_TRACE_HEADER", ""),
		ShutdownTimeout:          envDur("SHUTDOWN_TIMEOUT", 15*time.Second),
		DrainSleep:               envDur("DRAIN_SLEEP", 5*time.Second),
		MaxBodyBytes:             envInt64("MAX_BODY_BYTES", 2<<20),
		DBMaxRows:                envInt64Alias("DB_MAX_ROWS", "PGRST_DB_MAX_ROWS", 1000),
		DBTimezoneEnabled:        envBoolAlias("DB_TIMEZONE_ENABLED", "PGRST_DB_TIMEZONE_ENABLED", true),
		DBAggregatesEnabled:      envBoolAlias("DB_AGGREGATES_ENABLED", "PGRST_DB_AGGREGATES_ENABLED", false),
		DBPlanEnabled:            envBoolAlias("DB_PLAN_ENABLED", "PGRST_DB_PLAN_ENABLED", false),
		PoolMaxConns:             int32(envInt64Alias("TENANT_POOL_MAX_CONNS", "PGRST_DB_POOL", 10)),
		PoolMaxEntries:           envInt("TENANT_POOL_MAX_ENTRIES", 512),
		PoolMaxWaiters:           envInt("TENANT_POOL_MAX_WAITERS", 64),
		PoolAcquireTimeout:       envDur("TENANT_POOL_ACQUIRE_TIMEOUT", 2*time.Second),
		PoolMaxIdle:              envDur("TENANT_POOL_MAX_IDLE", 5*time.Minute),
		PoolMaxLifetime:          envDur("TENANT_POOL_MAX_LIFETIME", 30*time.Minute),
		DBMaxInFlight:            envInt("DB_MAX_IN_FLIGHT", 0),
		ReadRetryAttempts:        envInt("READ_RETRY_ATTEMPTS", 1),
		ReadRetryBackoff:         envDur("READ_RETRY_BACKOFF", 25*time.Millisecond),
		ReadRetryJitter:          envDur("READ_RETRY_JITTER", 25*time.Millisecond),
		ReadRetryBudgetPerSec:    envInt("READ_RETRY_BUDGET_PER_SECOND", 100),
		ReadRetryCircuitFailures: envInt("READ_RETRY_CIRCUIT_FAILURES", 5),
		ReadRetryCircuitOpen:     envDur("READ_RETRY_CIRCUIT_OPEN", 5*time.Second),
		SchemaCacheTTL:           envDur("SCHEMA_CACHE_TTL", 5*time.Minute),
		SchemaCacheMaxEntries:    envInt("SCHEMA_CACHE_MAX_ENTRIES", 512),
		SchemaCacheReloadToken:   os.Getenv("SCHEMA_CACHE_RELOAD_TOKEN"),
		CORSAllowedOrigins:       csv(env("CORS_ALLOWED_ORIGINS", "*")),
		CORSAllowedHeaders:       csv(env("CORS_ALLOWED_HEADERS", "authorization,apikey,content-type,prefer,range,range-unit,accept-profile,content-profile,x-client-info,x-supabase-project-ref")),
		CORSExposeHeaders:        csv(env("CORS_EXPOSE_HEADERS", "Content-Encoding,Content-Location,Content-Range,Content-Type,Date,Location,Server,Transfer-Encoding,Content-Profile,Preference-Applied,Proxy-Status,X-Supabase-Rest-Requires-Dedicated")),
	}
	if cfg.JWTJWKS == "" {
		jwksFile := envAlias("JWT_JWKS_FILE", "PGRST_JWT_JWKS_FILE", "")
		if jwksFile != "" {
			raw, err := os.ReadFile(jwksFile)
			if err != nil {
				return cfg, fmt.Errorf("read JWT_JWKS_FILE: %w", err)
			}
			cfg.JWTJWKS = string(raw)
		}
	}
	txRollbackAll, txAllowOverride, err := parseTxEnd(envAlias("DB_TX_END", "PGRST_DB_TX_END", "commit"))
	if err != nil {
		return cfg, err
	}
	cfg.DBTxRollbackAll = txRollbackAll
	cfg.DBTxAllowOverride = txAllowOverride
	openAPIMode, err := parseOpenAPIMode(cfg.OpenAPIMode)
	if err != nil {
		return cfg, err
	}
	cfg.OpenAPIMode = openAPIMode
	rootSpec, err := parseRootSpec(cfg.DBRootSpec)
	if err != nil {
		return cfg, err
	}
	cfg.DBRootSpec = rootSpec
	preRequestSQL, err := parsePreRequest(cfg.PreRequestSQL, cfg.PreRequestFunction)
	if err != nil {
		return cfg, err
	}
	cfg.PreRequestSQL = preRequestSQL
	cfg.PgSafeUpdateEnabled = isPgSafeUpdatePreRequest(cfg.PreRequestFunction)
	channel, err := parseConfigIdentifier("DB_CHANNEL", cfg.DBChannel)
	if err != nil {
		return cfg, err
	}
	cfg.DBChannel = channel
	profile, err := compat.Parse(string(cfg.CompatProfile))
	if err != nil {
		return cfg, err
	}
	cfg.CompatProfile = profile
	return cfg, cfg.Validate()
}

func (c Config) Validate() error {
	if _, err := compat.Parse(string(c.CompatProfile)); err != nil {
		return err
	}
	if strings.TrimSpace(c.ListenAddr) == "" {
		return errors.New("LISTEN_ADDR is required")
	}
	if len(c.Schemas) == 0 || c.Schemas[0] == "" {
		return errors.New("DB_SCHEMAS must contain at least one schema")
	}
	if c.DefaultDBRole == "" {
		return errors.New("DB_ANON_ROLE is required")
	}
	if !c.AllowedDBRoles[c.DefaultDBRole] {
		return fmt.Errorf("DB_ANON_ROLE %q must be present in ALLOWED_DB_ROLES", c.DefaultDBRole)
	}
	if c.AuthRequired && c.JWTSecret == "" && c.JWTMasterSecret == "" && strings.TrimSpace(c.JWTJWKS) == "" {
		return errors.New("JWT_SECRET, SHARED_JWT_MASTER_SECRET, or JWT_JWKS is required when AUTH_REQUIRED=true")
	}
	if err := auth.ValidateRoleClaimKey(c.JWTRoleClaimKey); err != nil {
		return fmt.Errorf("invalid JWT_ROLE_CLAIM_KEY %q: %w", c.JWTRoleClaimKey, err)
	}
	if c.DatabaseURLTemplate == "" {
		if c.DBHost == "" || c.DBUser == "" {
			return errors.New("set DATABASE_URL_TEMPLATE or DB_HOST and DB_USER")
		}
	}
	if c.DatabaseURLTemplate != "" {
		if _, err := url.Parse(c.DatabaseURLTemplate); err != nil {
			return fmt.Errorf("DATABASE_URL_TEMPLATE is not a URL template: %w", err)
		}
	}
	if c.PoolMaxConns <= 0 {
		return errors.New("TENANT_POOL_MAX_CONNS must be positive")
	}
	if c.PoolMaxEntries < 0 {
		return errors.New("TENANT_POOL_MAX_ENTRIES must be greater than or equal to zero")
	}
	if c.PoolMaxWaiters < 0 {
		return errors.New("TENANT_POOL_MAX_WAITERS must be greater than or equal to zero")
	}
	if c.PoolAcquireTimeout < 0 {
		return errors.New("TENANT_POOL_ACQUIRE_TIMEOUT must be greater than or equal to zero")
	}
	if c.DBMaxInFlight < 0 {
		return errors.New("DB_MAX_IN_FLIGHT must be greater than or equal to zero")
	}
	if c.ReadRetryAttempts < 0 || c.ReadRetryBackoff < 0 || c.ReadRetryJitter < 0 || c.ReadRetryBudgetPerSec < 0 || c.ReadRetryCircuitFailures < 0 || c.ReadRetryCircuitOpen < 0 {
		return errors.New("read retry limits and durations must be greater than or equal to zero")
	}
	if c.MaxBodyBytes <= 0 {
		return errors.New("MAX_BODY_BYTES must be positive")
	}
	if c.DBMaxRows < 0 {
		return errors.New("DB_MAX_ROWS must be greater than or equal to zero")
	}
	if c.RegistryRefreshInterval < 0 {
		return errors.New("PROJECT_REGISTRY_REFRESH_INTERVAL must be greater than or equal to zero")
	}
	if c.DBChannelEnabled && strings.TrimSpace(c.DBChannel) == "" {
		return errors.New("DB_CHANNEL is required when DB_CHANNEL_ENABLED=true")
	}
	return nil
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envAlias(primary, alias, d string) string {
	if v, ok := os.LookupEnv(primary); ok {
		return v
	}
	if v, ok := os.LookupEnv(alias); ok {
		return v
	}
	return d
}

func envAllowEmpty(k, d string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return d
}

func envBool(k string, d bool) bool {
	return parseBoolEnv(os.Getenv(k), d)
}

func envBoolAlias(primary, alias string, d bool) bool {
	if v, ok := os.LookupEnv(primary); ok {
		return parseBoolEnv(v, d)
	}
	if v, ok := os.LookupEnv(alias); ok {
		return parseBoolEnv(v, d)
	}
	return d
}

func parseBoolEnv(raw string, d bool) bool {
	v := strings.TrimSpace(strings.ToLower(raw))
	switch v {
	case "":
		return d
	case "1", "true", "yes", "y", "on":
		return true
	case "0", "false", "no", "n", "off":
		return false
	default:
		return d
	}
}

func envInt(k string, d int) int {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return d
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return d
	}
	return n
}

func envInt64(k string, d int64) int64 {
	return parseInt64Env(os.Getenv(k), d)
}

func envInt64Alias(primary, alias string, d int64) int64 {
	if v, ok := os.LookupEnv(primary); ok {
		return parseInt64Env(v, d)
	}
	if v, ok := os.LookupEnv(alias); ok {
		return parseInt64Env(v, d)
	}
	return d
}

func parseInt64Env(raw string, d int64) int64 {
	v := strings.TrimSpace(raw)
	if v == "" {
		return d
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return d
	}
	return n
}

func envDur(k string, d time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return d
	}
	parsed, err := time.ParseDuration(v)
	if err != nil {
		return d
	}
	return parsed
}

func csv(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func setFromCSV(v string) map[string]bool {
	out := make(map[string]bool)
	for _, item := range csv(v) {
		out[item] = true
	}
	return out
}

func parseAppSettings(raw string) map[string]string {
	out := make(map[string]string)
	for _, item := range csv(raw) {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(strings.TrimPrefix(key, "app.settings."))
		if key == "" || key == "tenant_id" || !configIdentPattern.MatchString(key) {
			continue
		}
		out[key] = strings.TrimSpace(value)
	}
	return out
}

func parseTxEnd(raw string) (rollbackAll bool, allowOverride bool, err error) {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "", "commit":
		return false, false, nil
	case "commit-allow-override":
		return false, true, nil
	case "rollback":
		return true, false, nil
	case "rollback-allow-override":
		return true, true, nil
	default:
		return false, false, fmt.Errorf("invalid DB_TX_END %q", raw)
	}
}

func parseOpenAPIMode(raw string) (string, error) {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "", "follow-privileges":
		return "follow-privileges", nil
	case "ignore-privileges":
		return "ignore-privileges", nil
	case "disabled":
		return "disabled", nil
	default:
		return "", fmt.Errorf("invalid OPENAPI_MODE %q", raw)
	}
}

func parseRootSpec(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	parts := strings.Split(raw, ".")
	name := parts[len(parts)-1]
	for _, part := range parts {
		if !configIdentPattern.MatchString(part) {
			return "", fmt.Errorf("invalid DB_ROOT_SPEC %q", raw)
		}
	}
	return name, nil
}

func parsePreRequest(sql, function string) (string, error) {
	if strings.TrimSpace(sql) != "" {
		return sql, nil
	}
	function = strings.TrimSpace(function)
	if function == "" {
		return "", nil
	}
	parts := strings.Split(function, ".")
	for _, part := range parts {
		if !configIdentPattern.MatchString(part) {
			return "", fmt.Errorf("invalid DB_PRE_REQUEST %q", function)
		}
	}
	quoted := make([]string, len(parts))
	for i, part := range parts {
		quoted[i] = `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
	}
	return "select " + strings.Join(quoted, ".") + "()", nil
}

func isPgSafeUpdatePreRequest(function string) bool {
	function = strings.ToLower(strings.TrimSpace(function))
	return function == "load_safeupdate" || function == "test.load_safeupdate"
}

func parseConfigIdentifier(name, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if !configIdentPattern.MatchString(raw) {
		return "", fmt.Errorf("invalid %s %q", name, raw)
	}
	return raw, nil
}
