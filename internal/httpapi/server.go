package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/verdent/shared-rest/internal/auth"
	"github.com/verdent/shared-rest/internal/compat"
	"github.com/verdent/shared-rest/internal/config"
	"github.com/verdent/shared-rest/internal/db"
	"github.com/verdent/shared-rest/internal/multiproject"
	"github.com/verdent/shared-rest/internal/postgrest"
)

type Server struct {
	cfg          config.Config
	registry     *multiproject.Registry
	runner       db.Runner
	now          func() time.Time
	schemaLoader func(context.Context, db.Tx, []string, []string) (*postgrest.SchemaCache, error)
	cacheMu      sync.Mutex
	schemaCaches map[string]schemaCacheEntry
	draining     atomic.Bool
	metrics      httpMetrics
}

func NewServer(cfg config.Config, registry *multiproject.Registry, runner db.Runner) *Server {
	return &Server{
		cfg:          cfg,
		registry:     registry,
		runner:       runner,
		now:          time.Now,
		schemaLoader: postgrest.LoadSchemaCacheWithExtraSearchPath,
		schemaCaches: map[string]schemaCacheEntry{},
	}
}

type schemaCacheEntry struct {
	cache    *postgrest.SchemaCache
	loadedAt time.Time
	lastUsed time.Time
}

const httpStatusCounterSlots = 1000

type httpMetrics struct {
	inFlight      atomic.Int64
	requests      atomic.Uint64
	responseBytes atomic.Uint64
	statusCounts  [httpStatusCounterSlots]atomic.Uint64
}

type statusMetric struct {
	code  int
	count uint64
}

func (m *httpMetrics) record(status int, bytes int64) {
	if status == 0 {
		status = http.StatusOK
	}
	m.requests.Add(1)
	if bytes > 0 {
		m.responseBytes.Add(uint64(bytes))
	}
	if status >= 0 && status < httpStatusCounterSlots {
		m.statusCounts[status].Add(1)
	}
}

func (m *httpMetrics) snapshot() (requests uint64, responseBytes uint64, inFlight int64, statuses []statusMetric) {
	requests = m.requests.Load()
	responseBytes = m.responseBytes.Load()
	inFlight = m.inFlight.Load()
	statuses = make([]statusMetric, 0, 8)
	for code := 0; code < httpStatusCounterSlots; code++ {
		if count := m.statusCounts[code].Load(); count > 0 {
			statuses = append(statuses, statusMetric{code: code, count: count})
		}
	}
	return requests, responseBytes, inFlight, statuses
}

type observedResponseWriter struct {
	http.ResponseWriter
	suppressBody      bool
	status            int
	bytes             int64
	beforeWriteHeader func()
	compatProfile     compat.Profile
}

func (w *observedResponseWriter) prepareHeader() {
	if w.beforeWriteHeader == nil {
		return
	}
	w.beforeWriteHeader()
	w.beforeWriteHeader = nil
}

func (w *observedResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.prepareHeader()
	w.ResponseWriter.WriteHeader(status)
}

func (w *observedResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.prepareHeader()
	if w.suppressBody {
		return len(p), nil
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (s *Server) writeMetrics(w io.Writer) {
	requests, responseBytes, inFlight, statuses := s.metrics.snapshot()
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_tenant_pools Tenant database pools cached in this process.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_tenant_pools gauge\n")
	_, _ = fmt.Fprintf(w, "shared_rest_tenant_pools %d\n", s.runner.PoolCount())
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_http_requests_total HTTP requests served by this process.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_http_requests_total counter\n")
	_, _ = fmt.Fprintf(w, "shared_rest_http_requests_total %d\n", requests)
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_http_requests_by_status_total HTTP requests by response status code.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_http_requests_by_status_total counter\n")
	for _, status := range statuses {
		_, _ = fmt.Fprintf(w, "shared_rest_http_requests_by_status_total{code=\"%d\"} %d\n", status.code, status.count)
	}
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_http_in_flight HTTP requests currently being served by this process.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_http_in_flight gauge\n")
	_, _ = fmt.Fprintf(w, "shared_rest_http_in_flight %d\n", inFlight)
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_http_response_bytes_total HTTP response bytes written by this process.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_http_response_bytes_total counter\n")
	_, _ = fmt.Fprintf(w, "shared_rest_http_response_bytes_total %d\n", responseBytes)
	provider, ok := s.runner.(interface{ Metrics() db.RunnerMetrics })
	if !ok {
		return
	}
	dbMetrics := provider.Metrics()
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_db_pool_active_leases Requests holding a tenant pool lease.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_db_pool_active_leases gauge\n")
	_, _ = fmt.Fprintf(w, "shared_rest_db_pool_active_leases %d\n", dbMetrics.ActivePoolLeases)
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_db_pool_connections Tenant pool connections by state.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_db_pool_connections gauge\n")
	_, _ = fmt.Fprintf(w, "shared_rest_db_pool_connections{state=\"total\"} %d\n", dbMetrics.PoolConnectionsTotal)
	_, _ = fmt.Fprintf(w, "shared_rest_db_pool_connections{state=\"acquired\"} %d\n", dbMetrics.PoolConnectionsAcquired)
	_, _ = fmt.Fprintf(w, "shared_rest_db_pool_connections{state=\"idle\"} %d\n", dbMetrics.PoolConnectionsIdle)
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_db_pool_acquire_waiting Requests waiting for global or tenant DB capacity.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_db_pool_acquire_waiting gauge\n")
	_, _ = fmt.Fprintf(w, "shared_rest_db_pool_acquire_waiting %d\n", dbMetrics.AcquireWaiting)
	_, _ = fmt.Fprintf(w, "# HELP shared_rest_db_pool_acquire_duration_seconds Time spent acquiring DB capacity and a connection.\n")
	_, _ = fmt.Fprintf(w, "# TYPE shared_rest_db_pool_acquire_duration_seconds summary\n")
	_, _ = fmt.Fprintf(w, "shared_rest_db_pool_acquire_duration_seconds_count %d\n", dbMetrics.AcquireTotal)
	_, _ = fmt.Fprintf(w, "shared_rest_db_pool_acquire_duration_seconds_sum %.9f\n", dbMetrics.AcquireDurationSeconds)
	for _, metric := range []struct {
		name  string
		value uint64
	}{
		{"shared_rest_db_pool_acquire_failures_total", dbMetrics.AcquireFailuresTotal},
		{"shared_rest_db_pool_acquire_timeouts_total", dbMetrics.AcquireTimeoutsTotal},
		{"shared_rest_db_pool_evictions_total", dbMetrics.PoolEvictionsTotal},
		{"shared_rest_db_overload_rejections_total", dbMetrics.OverloadRejectionsTotal},
		{"shared_rest_db_read_retries_total", dbMetrics.ReadRetriesTotal},
		{"shared_rest_db_retry_suppressed_total", dbMetrics.RetrySuppressedTotal},
		{"shared_rest_db_circuit_rejections_total", dbMetrics.CircuitRejectionsTotal},
	} {
		_, _ = fmt.Fprintf(w, "%s %d\n", metric.name, metric.value)
	}
}

func (s *Server) Drain() {
	s.draining.Store(true)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if raw := sanitizeRawQueryPercent(r.URL.RawQuery); raw != r.URL.RawQuery {
		r2 := new(http.Request)
		*r2 = *r
		u := *r.URL
		u.RawQuery = raw
		r2.URL = &u
		r = r2
	}
	ow := &observedResponseWriter{
		ResponseWriter: w,
		suppressBody:   r.Method == http.MethodHead,
		compatProfile:  compat.Effective(s.cfg.CompatProfile),
	}
	if s.cfg.ServerTraceHeader != "" {
		if value := r.Header.Get(s.cfg.ServerTraceHeader); value != "" {
			ow.Header().Set(s.cfg.ServerTraceHeader, value)
		}
	}
	if s.cfg.ServerTimingEnabled {
		started := time.Now()
		ow.beforeWriteHeader = func() {
			appendServerTiming(ow.Header(), r.Method, time.Since(started))
		}
	}
	s.metrics.inFlight.Add(1)
	defer func() {
		s.metrics.record(ow.status, ow.bytes)
		s.metrics.inFlight.Add(-1)
	}()
	s.applyCORS(ow, r)
	addVary(ow.Header(), "Accept", "Prefer", "Range")
	if r.Method == http.MethodOptions {
		ctx, cancel := context.WithTimeout(r.Context(), s.cfg.RequestTimeout)
		defer cancel()
		if err := s.handleOptions(ctx, ow, r); err != nil {
			s.writeError(ow, err)
		}
		return
	}
	switch r.URL.Path {
	case "/health", "/ready":
		if s.draining.Load() {
			ow.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(ow, "draining\n")
			return
		}
		_, _ = io.WriteString(ow, "ok\n")
		return
	case "/live":
		_, _ = io.WriteString(ow, "ok\n")
		return
	case "/metrics":
		ow.Header().Set("Content-Type", "text/plain; version=0.0.4")
		s.writeMetrics(ow)
		return
	case "/-/reload":
		s.handleSchemaReload(ow, r)
		return
	}
	if s.draining.Load() {
		writeError(ow, http.StatusServiceUnavailable, "PGRST_GO_DRAINING", "server is draining", false)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.RequestTimeout)
	defer cancel()
	if err := s.handle(ctx, ow, r); err != nil {
		s.writeError(ow, err)
	}
}

func sanitizeRawQueryPercent(raw string) string {
	if !strings.Contains(raw, "%") {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '%' && (i+2 >= len(raw) || !isHexByte(raw[i+1]) || !isHexByte(raw[i+2])) {
			b.WriteString("%25")
			continue
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func isHexByte(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

func appendServerTiming(header http.Header, method string, elapsed time.Duration) {
	metrics := []string{"jwt", "parse", "plan", "transaction", "response"}
	if method == http.MethodOptions {
		metrics = []string{"jwt", "parse", "response"}
	}
	responseMS := float64(elapsed.Microseconds()) / 1000
	if responseMS < 0 {
		responseMS = 0
	}
	parts := make([]string, 0, len(metrics))
	for _, metric := range metrics {
		duration := "0.00"
		if metric == "response" {
			duration = fmt.Sprintf("%.2f", responseMS)
		}
		parts = append(parts, metric+";dur="+duration)
	}
	value := strings.Join(parts, ", ")
	if existing := header.Get("Server-Timing"); existing != "" {
		value = existing + ", " + value
	}
	header.Set("Server-Timing", value)
}

func (s *Server) handleSchemaReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "PGRST_GO_METHOD", "Method not allowed", false)
		return
	}
	if s.cfg.SchemaCacheReloadToken == "" {
		writeError(w, http.StatusNotFound, "PGRST_GO_RELOAD_DISABLED", "schema cache reload endpoint is disabled", false)
		return
	}
	token := strings.TrimSpace(r.Header.Get("X-Shared-Rest-Reload-Token"))
	if token == "" {
		token = auth.ExtractToken(r)
	}
	if token != s.cfg.SchemaCacheReloadToken {
		writeError(w, http.StatusUnauthorized, "PGRST_GO_RELOAD_AUTH", "invalid schema cache reload token", false)
		return
	}
	cleared := s.clearSchemaCaches()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"reloaded": true, "cleared": cleared})
}

func (s *Server) clearSchemaCaches() int {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	cleared := len(s.schemaCaches)
	s.schemaCaches = map[string]schemaCacheEntry{}
	return cleared
}

func (s *Server) ReloadSchemaCache() int {
	return s.clearSchemaCaches()
}

func (s *Server) handle(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	target, err := multiproject.ResolveRequest(r, s.cfg)
	if err != nil {
		return requestError(http.StatusBadRequest, "PGRST_GO_PROJECT", err.Error())
	}
	project, err := s.registry.Resolve(target.ProjectRef)
	if err != nil {
		return projectResolveRequestError(err)
	}
	setResponseCompatibilityProfile(w, project.CompatProfile)
	resource, err := postgrest.ParseResourceForProfile(target.Path, project.CompatProfile)
	if err != nil {
		return err
	}
	rootSpecRoutine := false
	if resource.Kind == postgrest.ResourceSchema && s.cfg.OpenAPIMode == "disabled" {
		return postgrest.OpenAPIDisabled()
	}
	if resource.Kind == postgrest.ResourceSchema && s.cfg.DBRootSpec != "" {
		resource = postgrest.Resource{Kind: postgrest.ResourceRoutine, Name: s.cfg.DBRootSpec}
		rootSpecRoutine = true
	}
	schema, err := postgrest.SchemaFromHeaders(r.Header, r.Method, project.Schemas)
	if err != nil {
		return err
	}
	if postgrest.ProfileNegotiated(r.Header, r.Method) || len(project.Schemas) > 1 {
		w.Header().Set("Content-Profile", schema)
	}
	prefs, err := postgrest.ParsePreferences(r.Header)
	if err != nil {
		return err
	}
	if err := s.validateAggregateSelect(resource, r.URL.Query().Get("select")); err != nil {
		return err
	}
	format, err := postgrest.Negotiate(r.Header, resource.Kind == postgrest.ResourceSchema || rootSpecRoutine)
	if err != nil {
		return err
	}
	if format.Plan && !s.cfg.DBPlanEnabled {
		return postgrest.MediaTypeError(r.Header.Get("Accept"))
	}
	session, err := s.authenticate(r, project, target.Path)
	if err != nil {
		return err
	}
	if err := s.resolvePreferenceState(ctx, project, &session, &prefs); err != nil {
		return err
	}
	if applied := preferenceAppliedHeader(resource.Kind, r.Method, prefs); applied != "" {
		w.Header().Set("Preference-Applied", applied)
	}

	switch resource.Kind {
	case postgrest.ResourceSchema:
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return unsupportedMethod(r.Method)
		}
		if !format.OpenAPI && format.MediaType != "application/json" {
			return postgrest.MediaTypeError(r.Header.Get("Accept"))
		}
		return s.runOpenAPI(ctx, w, r, project, session, schema, format)
	case postgrest.ResourceRelation:
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			return s.runRelationRead(ctx, w, r, project, session, schema, resource.Name, prefs, format)
		case http.MethodPost:
			payload, err := readRowsPayload(r, s.cfg.MaxBodyBytes, r.URL.Query())
			if err != nil {
				return err
			}
			rows := payload.Rows
			if format.Custom {
				if prefs.ReturnRepresentation && postgrest.SelectHasEmbeds(r.URL.Query().Get("select")) {
					return postgrest.MediaTypeError(r.Header.Get("Accept"))
				}
				return s.runMutationMediaWithCache(ctx, w, r, project, session, schema, resource.Name, prefs, http.StatusCreated, func(handler postgrest.MediaHandler) (postgrest.MutationQuery, error) {
					return postgrest.BuildInsertMediaWithCache(schema, resource.Name, rows, r.URL.Query(), prefs, handler)
				})
			}
			return s.runInsertWithCache(ctx, w, r, project, session, schema, resource.Name, rows, payload.JSONBodyIsObject, prefs)
		case http.MethodPatch:
			if err := s.ensureRelationExists(ctx, project, schema, resource.Name); err != nil {
				return err
			}
			patch, err := readMutationObjectForMethod(r, s.cfg.MaxBodyBytes, false, true)
			if err != nil {
				return err
			}
			if err := s.enforcePgSafeUpdate(r.Method, r.URL.Query()); err != nil {
				return err
			}
			if format.Custom {
				if prefs.ReturnRepresentation && postgrest.SelectHasEmbeds(r.URL.Query().Get("select")) {
					return postgrest.MediaTypeError(r.Header.Get("Accept"))
				}
				return s.runMutationMediaWithCache(ctx, w, r, project, session, schema, resource.Name, prefs, http.StatusOK, func(handler postgrest.MediaHandler) (postgrest.MutationQuery, error) {
					return postgrest.BuildUpdateMediaWithCache(schema, resource.Name, patch, r.URL.Query(), prefs, handler)
				})
			}
			return s.runUpdateWithCache(ctx, w, r, project, session, schema, resource.Name, patch, prefs)
		case http.MethodPut:
			payload, err := readRowsPayload(r, s.cfg.MaxBodyBytes, r.URL.Query())
			if err != nil {
				return err
			}
			rows := payload.Rows
			if len(rows) == 0 {
				return requestError(http.StatusBadRequest, "PGRST102", "empty put body")
			}
			if format.Custom {
				return postgrest.MediaTypeError(r.Header.Get("Accept"))
			}
			return s.runPutWithCache(ctx, w, r, project, session, schema, resource.Name, rows[0], payload.JSONBodyIsObject, prefs, format)
		case http.MethodDelete:
			if err := s.enforcePgSafeUpdate(r.Method, r.URL.Query()); err != nil {
				return err
			}
			if format.Custom {
				if prefs.ReturnRepresentation && postgrest.SelectHasEmbeds(r.URL.Query().Get("select")) {
					return postgrest.MediaTypeError(r.Header.Get("Accept"))
				}
				return s.runMutationMediaWithCache(ctx, w, r, project, session, schema, resource.Name, prefs, http.StatusOK, func(handler postgrest.MediaHandler) (postgrest.MutationQuery, error) {
					return postgrest.BuildDeleteMediaWithCache(schema, resource.Name, r.URL.Query(), handler)
				})
			}
			return s.runDeleteWithCache(ctx, w, r, project, session, schema, resource.Name, prefs)
		default:
			return unsupportedMethod(r.Method)
		}
	case postgrest.ResourceRoutine:
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
			return unsupportedRPCMethod(r.Method)
		}
		body := postgrest.NamedRPCPayload(nil)
		if r.Method == http.MethodPost {
			if err := postgrest.ValidateRPCPostQueryFilters(r.URL.Query()); err != nil {
				return err
			}
			body, err = readRPCPayload(r, s.cfg.MaxBodyBytes, r.URL.Query())
			if err != nil {
				return err
			}
		}
		if rootSpecRoutine && (format.OpenAPI || format.MediaType == "application/json" || format.Plan) && !postgrest.SelectHasEmbeds(r.URL.Query().Get("select")) {
			query, err := postgrest.BuildRootSpec(schema, resource.Name, r.URL.Query(), r.Method, body.Params)
			if err != nil {
				return err
			}
			return s.runRootSpec(ctx, w, r, project, session, query, format)
		}
		if !rootSpecRoutine {
			runtime, err := s.resolveRPCRoutineRuntime(ctx, project, schema, resource.Name, r.URL.Query(), r.Method, body)
			if err != nil {
				return err
			}
			session.IsolationLevel = runtime.IsolationLevel
		}
		if format.Custom {
			return s.runRPCCustom(ctx, w, r, project, session, schema, resource.Name, body, prefs, format)
		}
		if postgrest.AcceptsWildcard(r.Header) {
			hasCustom, err := s.rpcHasCustomMedia(ctx, project, schema, resource.Name, format, r.Header)
			if err != nil {
				return err
			}
			if hasCustom {
				return s.runRPCCustom(ctx, w, r, project, session, schema, resource.Name, body, prefs, format)
			}
		}
		if postgrest.SelectHasEmbeds(r.URL.Query().Get("select")) {
			return s.runRPCWithCache(ctx, w, r, project, session, schema, resource.Name, body, prefs, format)
		}
		readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead
		if !readOnly {
			return s.runRPCPost(ctx, w, r, project, session, schema, resource.Name, body, prefs, format)
		}
		return s.runRPCRead(ctx, w, r, project, session, schema, resource.Name, body, prefs, format)
	default:
		return &postgrest.Error{Status: http.StatusNotFound, Code: "PGRST125", Message: "Invalid path specified in request URL"}
	}
}

func (s *Server) enforcePgSafeUpdate(method string, q url.Values) error {
	if !s.cfg.PgSafeUpdateEnabled || postgrest.HasRootFilter(q) {
		return nil
	}
	switch method {
	case http.MethodPatch, http.MethodDelete:
		return postgrest.SafeUpdateMissingWhere(method)
	default:
		return nil
	}
}

func (s *Server) ensureRelationExists(ctx context.Context, project multiproject.Project, schema, relation string) error {
	return s.runner.WithSchemaTx(ctx, project, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		if _, ok := cache.Table(schema, relation); !ok {
			return cache.TableNotFound(schema, relation)
		}
		return nil
	})
}

func (s *Server) rpcHasCustomMedia(ctx context.Context, project multiproject.Project, schema, routine string, format postgrest.ResponseFormat, h http.Header) (bool, error) {
	hasCustom := false
	err := s.runner.WithSchemaTx(ctx, project, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		if postgrest.AcceptsWildcard(h) {
			for _, media := range append(postgrest.CustomMediaCandidates(format), "*/*") {
				if handler, ok := cache.FindMediaHandler(schema, routine, media); ok && handler.Scalar {
					hasCustom = true
					return nil
				}
			}
		}
		routineMeta, ok := cache.FindRoutine(schema, routine)
		if !ok || routineMeta.ReturnType == "" || routineMeta.ReturnTypeSchema == "" {
			return nil
		}
		if postgrest.AcceptsWildcard(h) {
			for _, media := range append(postgrest.CustomMediaCandidates(format), "*/*") {
				if handler, ok := cache.FindMediaHandler(routineMeta.ReturnTypeSchema, routineMeta.ReturnType, media); ok && !handler.Scalar {
					hasCustom = true
					return nil
				}
			}
		}
		return nil
	})
	return hasCustom, err
}

func (s *Server) resolveRPCRoutineRuntime(ctx context.Context, project multiproject.Project, schema, routine string, q url.Values, method string, body postgrest.RPCPayload) (postgrest.RoutineRuntime, error) {
	var runtime postgrest.RoutineRuntime
	err := s.runner.WithSchemaTx(ctx, project, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		runtime, err = postgrest.RPCRoutineRuntime(cache, schema, routine, q, method, body)
		return err
	})
	return runtime, err
}

func (s *Server) runRPCWithCache(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, routine string, body postgrest.RPCPayload, prefs postgrest.Preferences, format postgrest.ResponseFormat) error {
	var raw []byte
	var total *int64
	var returned *int64
	var rng postgrest.RangeSpec
	readOnly := r.Method == http.MethodGet || r.Method == http.MethodHead
	overrides, err := s.withResponseOverrides(ctx, project, session, readOnly, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		format = postgrest.ResolveGeoJSONForRoutine(format, cache, schema, routine, r.URL.Query().Get("select"))
		query, err := postgrest.BuildRPCWithCacheMaxRows(schema, routine, r.URL.Query(), r.Header, r.Method, body, prefs, cache, s.cfg.DBMaxRows)
		if err != nil {
			return err
		}
		if query.SingleRow {
			format = singleRowRPCFormat(format)
		}
		if err := applyReadQueryRuntime(ctx, tx, query); err != nil {
			return err
		}
		if format.Plan {
			query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
			rng = query.Range
			plan, err := explainRead(ctx, tx, query, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		readTotal, err := s.readTotal(ctx, tx, query, prefs)
		if err != nil {
			return err
		}
		total = readTotal
		if r.Method == http.MethodHead && prefs.Count == "" {
			total = nil
		}
		if err := enforceRPCMaxAffectedFromPage(ctx, tx, prefs, query.PageSQL, query.Args); err != nil {
			return err
		}
		query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
		rng = query.Range
		var n int64
		if err := scanPage(ctx, tx, query, r.Method, &raw, &n); err != nil {
			return err
		}
		returned = &n
		if !readOnly {
			return validateSingularRows(format, n)
		}
		return nil
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if !readOnly && !format.Plan {
		body, err := postgrest.FormatBody(raw, format, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		returnedRows := int64(0)
		if returned != nil {
			returnedRows = *returned
		} else {
			returnedRows = countJSONRows(raw)
		}
		w.Header().Set("Content-Range", rng.ContentRange(returnedRows, total))
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return nil
	}
	return writeReadResponse(w, r, raw, rng, total, returned, format, r.URL.Query().Get("select"), "", overrides)
}

func (s *Server) runRPCRead(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, routine string, body postgrest.RPCPayload, prefs postgrest.Preferences, format postgrest.ResponseFormat) error {
	var raw []byte
	var total *int64
	var returned *int64
	var rng postgrest.RangeSpec
	direct := false
	voidResult := false
	overrides, err := s.withResponseOverrides(ctx, project, session, true, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		format = postgrest.ResolveGeoJSONForRoutine(format, cache, schema, routine, r.URL.Query().Get("select"))
		query, err := postgrest.BuildRPCWithPayload(schema, routine, r.URL.Query(), r.Header, r.Method, body, prefs, cache)
		if err != nil {
			return err
		}
		if query.SingleRow {
			format = singleRowRPCFormat(format)
		}
		if err := applyReadQueryRuntime(ctx, tx, query); err != nil {
			return err
		}
		direct = query.PageSQL == ""
		voidResult = query.Void
		if format.Plan {
			query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
			rng = query.Range
			plan, err := explainRead(ctx, tx, query, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		if direct {
			if err := enforceRPCMaxAffected(prefs, true, 0); err != nil {
				return err
			}
			if r.Method == http.MethodHead {
				return nil
			}
			return tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw)
		}
		readTotal, err := s.readTotal(ctx, tx, query, prefs)
		if err != nil {
			return err
		}
		total = readTotal
		if r.Method == http.MethodHead && prefs.Count == "" {
			total = nil
		}
		if err := enforceRPCMaxAffectedFromPage(ctx, tx, prefs, query.PageSQL, query.Args); err != nil {
			return err
		}
		query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
		rng = query.Range
		var n int64
		if err := scanPage(ctx, tx, query, r.Method, &raw, &n); err != nil {
			return err
		}
		returned = &n
		return nil
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if direct {
		if format.Plan {
			w.Header().Set("Content-Type", format.ContentType)
			w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
			if r.Method != http.MethodHead {
				_, _ = w.Write(raw)
			}
			return nil
		}
		if voidResult {
			writeVoidRPCResponse(w, overrides)
			return nil
		}
		body, err := postgrest.FormatBody(raw, format, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		w.Header().Set("Content-Range", directRPCContentRange(prefs))
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return nil
	}
	return writeReadResponse(w, r, raw, rng, total, returned, format, r.URL.Query().Get("select"), "", overrides)
}

func (s *Server) runRPCCustom(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, routine string, body postgrest.RPCPayload, prefs postgrest.Preferences, format postgrest.ResponseFormat) error {
	var raw []byte
	var total *int64
	var returned *int64
	var rng postgrest.RangeSpec
	scalar := false
	overrides, err := s.withResponseOverrides(ctx, project, session, r.Method != http.MethodPost, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		handler, ok := findMediaHandlerForFormat(cache, schema, routine, format)
		if ok && handler.Scalar {
			scalar = true
			format = postgrest.ResolveCustomMedia(format, handler)
			query, err := postgrest.BuildRPCCustomScalar(schema, routine, r.URL.Query(), r.Method, body, handler, cache)
			if err != nil {
				return err
			}
			if err := applyReadQueryRuntime(ctx, tx, query); err != nil {
				return err
			}
			if err := enforceRPCMaxAffected(prefs, true, 0); err != nil {
				return err
			}
			if r.Method == http.MethodHead {
				return nil
			}
			return tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw)
		}

		routineMeta, ok := cache.FindRoutine(schema, routine)
		if !ok || routineMeta.ReturnType == "" || routineMeta.ReturnTypeSchema == "" {
			return postgrest.MediaTypeError(r.Header.Get("Accept"))
		}
		handler, ok = findMediaHandlerForFormat(cache, routineMeta.ReturnTypeSchema, routineMeta.ReturnType, format)
		if !ok || handler.Scalar {
			return postgrest.MediaTypeError(r.Header.Get("Accept"))
		}
		format = postgrest.ResolveCustomMedia(format, handler)
		query, err := postgrest.BuildRPCWithPayload(schema, routine, r.URL.Query(), r.Header, r.Method, body, prefs, cache)
		if err != nil {
			return err
		}
		if query.SingleRow {
			format = singleRowRPCFormat(format)
		}
		if err := applyReadQueryRuntime(ctx, tx, query); err != nil {
			return err
		}
		if err := enforceRPCMaxAffectedFromPage(ctx, tx, prefs, query.PageSQL, query.Args); err != nil {
			return err
		}
		query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
		rng = query.Range
		query.SQL = postgrest.BuildMediaHandlerRead(query.PageSQL, handler)
		var n int64
		if err := tx.QueryRow(ctx, postgrest.BuildPageCount(query.PageSQL), query.Args...).Scan(&n); err != nil {
			return err
		}
		returned = &n
		readTotal, err := s.readTotal(ctx, tx, query, prefs)
		if err != nil {
			return err
		}
		total = readTotal
		if r.Method == http.MethodHead {
			return nil
		}
		return tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw)
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if scalar {
		w.Header().Set("Content-Range", directRPCContentRange(prefs))
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		if r.Method != http.MethodHead {
			_, _ = w.Write(raw)
		}
		return nil
	}
	return writeReadResponse(w, r, raw, rng, total, returned, format, r.URL.Query().Get("select"), "", overrides)
}

func (s *Server) runInsertWithCache(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, relation string, rows []map[string]any, jsonBodyIsObject bool, prefs postgrest.Preferences) error {
	format, err := postgrest.Negotiate(r.Header, false)
	if err != nil {
		return err
	}
	return s.runMutationWithCache(ctx, w, r, project, session, schema, relation, prefs, http.StatusCreated, format, func(cache *postgrest.SchemaCache) (postgrest.MutationQuery, error) {
		q := r.URL.Query()
		if prefs.Return == "headers-only" {
			q = headersOnlyMutationQuery(q)
		}
		return postgrest.BuildInsertWithCacheMaxRowsShape(schema, relation, rows, q, prefs, cache, s.cfg.DBMaxRows, jsonBodyIsObject)
	})
}

func (s *Server) runUpdateWithCache(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, relation string, patch map[string]any, prefs postgrest.Preferences) error {
	format, err := postgrest.Negotiate(r.Header, false)
	if err != nil {
		return err
	}
	return s.runMutationWithCache(ctx, w, r, project, session, schema, relation, prefs, http.StatusOK, format, func(cache *postgrest.SchemaCache) (postgrest.MutationQuery, error) {
		return postgrest.BuildUpdateWithCacheMaxRows(schema, relation, patch, r.URL.Query(), prefs, cache, s.cfg.DBMaxRows)
	})
}

func (s *Server) runDeleteWithCache(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, relation string, prefs postgrest.Preferences) error {
	format, err := postgrest.Negotiate(r.Header, false)
	if err != nil {
		return err
	}
	return s.runMutationWithCache(ctx, w, r, project, session, schema, relation, prefs, http.StatusOK, format, func(cache *postgrest.SchemaCache) (postgrest.MutationQuery, error) {
		return postgrest.BuildDeleteWithCacheMaxRows(schema, relation, r.URL.Query(), prefs, cache, s.cfg.DBMaxRows)
	})
}

func (s *Server) runMutationWithCache(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, relation string, prefs postgrest.Preferences, representationStatus int, format postgrest.ResponseFormat, build func(*postgrest.SchemaCache) (postgrest.MutationQuery, error)) error {
	var raw []byte
	var affected int64
	insertedCount := int64(-1)
	var locationTable *postgrest.Table
	overrides, err := s.withResponseOverrides(ctx, project, session, false, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		format, err = postgrest.ResolveGeoJSON(format, cache, schema, relation, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		if representationStatus == http.StatusCreated && prefs.Return == "headers-only" {
			if table, ok := cache.Table(schema, relation); ok {
				locationTable = &table
			}
		}
		query, err := build(cache)
		if err != nil {
			return err
		}
		if query.AppliedPreferences != nil {
			if applied := query.AppliedPreferences.Header(); applied != "" {
				w.Header().Set("Preference-Applied", applied)
			} else {
				w.Header().Del("Preference-Applied")
			}
		}
		if format.Plan {
			planSQL, planArgs := mutationPlanSQL(query, format)
			plan, err := explain(ctx, tx, planSQL, planArgs, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		if err := tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw, &affected); err != nil {
			return err
		}
		if query.TracksInserted {
			if err := tx.QueryRow(ctx, "select coalesce(nullif(current_setting('pgrst.inserted', true), '')::int, 0)").Scan(&insertedCount); err != nil {
				return err
			}
		}
		if prefs.EnforceMaxAffected() && affected > *prefs.MaxAffected {
			return maxAffectedError(affected)
		}
		if err := validateSingularRows(format, affected); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if format.Plan {
		w.Header().Set("Content-Type", format.ContentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		_, _ = w.Write(raw)
		return nil
	}
	if prefs.Return == "headers-only" && representationStatus == http.StatusCreated {
		w.Header().Set("Content-Range", mutationContentRange(r.Method, prefs, affected))
		if locationTable != nil {
			location, ok, err := postgrest.LocationHeader(relation, *locationTable, raw)
			if err != nil {
				return err
			}
			if ok {
				w.Header().Set("Location", location)
			}
		}
		w.WriteHeader(overrides.apply(w.Header(), http.StatusCreated))
		return nil
	}
	if insertedCount == 0 && representationStatus == http.StatusCreated {
		representationStatus = http.StatusOK
	}
	w.Header().Set("Content-Range", mutationContentRange(r.Method, prefs, affected))
	if prefs.ReturnRepresentation {
		body, err := postgrest.FormatBody(raw, format, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), representationStatus))
		_, _ = w.Write(body)
		return nil
	}
	if representationStatus == http.StatusCreated {
		w.WriteHeader(overrides.apply(w.Header(), http.StatusCreated))
		return nil
	}
	w.WriteHeader(overrides.apply(w.Header(), http.StatusNoContent))
	return nil
}

func (s *Server) runPutWithCache(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, relation string, row map[string]any, jsonBodyIsObject bool, prefs postgrest.Preferences, format postgrest.ResponseFormat) error {
	var raw []byte
	var affected int64
	existed := false
	overrides, err := s.withResponseOverrides(ctx, project, session, false, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		format, err = postgrest.ResolveGeoJSON(format, cache, schema, relation, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		query, err := postgrest.BuildPutWithCacheMaxRowsShape(schema, relation, row, r.URL.Query(), prefs, cache, s.cfg.DBMaxRows, jsonBodyIsObject)
		if err != nil {
			return err
		}
		if format.Plan {
			planSQL, planArgs := mutationPlanSQL(query.MutationQuery, format)
			plan, err := explain(ctx, tx, planSQL, planArgs, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		var existing int64
		if err := tx.QueryRow(ctx, query.ExistsSQL, query.ExistsArgs...).Scan(&existing); err != nil {
			return err
		}
		existed = existing > 0
		if err := tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw, &affected); err != nil {
			return err
		}
		if prefs.EnforceMaxAffected() && affected > *prefs.MaxAffected {
			return maxAffectedError(affected)
		}
		if err := validateSingularRows(format, affected); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if format.Plan {
		w.Header().Set("Content-Type", format.ContentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		_, _ = w.Write(raw)
		return nil
	}
	w.Header().Set("Content-Range", fmt.Sprintf("0-%d/%d", maxInt64(affected-1, 0), affected))
	if prefs.ReturnRepresentation {
		body, err := postgrest.FormatBody(raw, format, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", format.ContentType)
		status := http.StatusCreated
		if existed {
			status = http.StatusOK
		}
		w.WriteHeader(overrides.apply(w.Header(), status))
		_, _ = w.Write(body)
		return nil
	}
	w.WriteHeader(overrides.apply(w.Header(), http.StatusNoContent))
	return nil
}

func headersOnlyMutationQuery(q url.Values) url.Values {
	out := make(url.Values, len(q))
	for key, values := range q {
		if key == "select" || strings.Contains(key, ".") {
			continue
		}
		out[key] = append([]string(nil), values...)
	}
	return out
}

func (s *Server) runMutationMediaWithCache(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, relation string, prefs postgrest.Preferences, representationStatus int, build func(postgrest.MediaHandler) (postgrest.MutationQuery, error)) error {
	format, err := postgrest.Negotiate(r.Header, false)
	if err != nil {
		return err
	}
	var raw []byte
	var affected int64
	overrides, err := s.withResponseOverrides(ctx, project, session, false, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		handler, ok := cache.FindMediaHandler(schema, relation, format.MediaType)
		if !ok || handler.Scalar {
			return postgrest.MediaTypeError(r.Header.Get("Accept"))
		}
		format = postgrest.ResolveCustomMedia(format, handler)
		query, err := build(handler)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw, &affected); err != nil {
			return err
		}
		if prefs.EnforceMaxAffected() && affected > *prefs.MaxAffected {
			return maxAffectedError(affected)
		}
		if err := validateSingularRows(format, affected); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	w.Header().Set("Content-Range", mutationContentRange(r.Method, prefs, affected))
	if prefs.ReturnRepresentation {
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), representationStatus))
		_, _ = w.Write(raw)
		return nil
	}
	if representationStatus == http.StatusCreated {
		w.WriteHeader(overrides.apply(w.Header(), http.StatusCreated))
		return nil
	}
	w.WriteHeader(overrides.apply(w.Header(), http.StatusNoContent))
	return nil
}

func (s *Server) runRelationRead(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, relation string, prefs postgrest.Preferences, format postgrest.ResponseFormat) error {
	var raw []byte
	var total *int64
	var returned *int64
	var rng postgrest.RangeSpec
	overrides, err := s.withResponseOverrides(ctx, project, session, true, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		format, err = postgrest.ResolveGeoJSON(format, cache, schema, relation, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		query, err := postgrest.BuildReadWithCacheMaxRows(schema, relation, r.URL.Query(), r.Header, r.Method, prefs, cache, s.cfg.DBMaxRows)
		if err != nil {
			return err
		}
		if format.Plan {
			if handler, ok := cache.FindMediaHandler(schema, relation, format.PlanFor); ok && !handler.Scalar {
				query.PlanSQL = postgrest.BuildReadPlanCustom(query.PageSQL, query.PlanCountSQL, prefs, query.Range, 0, handler)
				query.PlanArgs = append([]any(nil), query.Args...)
			}
			plan, err := explainRead(ctx, tx, query, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
		rng = query.Range
		var customHandler *postgrest.MediaHandler
		if !format.Custom {
			if handler, ok := relationBuiltinMediaOverride(cache, schema, relation, format, r.Header); ok {
				if handler.Scalar {
					return postgrest.MediaTypeError(r.Header.Get("Accept"))
				}
				format = postgrest.ResolveCustomMedia(format, handler)
				customHandler = &handler
			}
		}
		if format.Custom {
			var handler postgrest.MediaHandler
			if customHandler != nil {
				handler = *customHandler
			} else {
				var ok bool
				handler, ok = findMediaHandlerForFormat(cache, schema, relation, format)
				if !ok {
					return postgrest.MediaTypeError(r.Header.Get("Accept"))
				}
			}
			if !postgrest.CustomMediaSelectAllowed(handler, r.URL.Query().Get("select")) {
				return postgrest.MediaTypeError(r.Header.Get("Accept"))
			}
			format = postgrest.ResolveCustomMedia(format, handler)
			query.SQL = postgrest.BuildMediaHandlerRead(query.PageSQL, handler)
			var n int64
			if err := tx.QueryRow(ctx, postgrest.BuildPageCount(query.PageSQL), query.Args...).Scan(&n); err != nil {
				return err
			}
			returned = &n
		}
		readTotal, err := s.readTotal(ctx, tx, query, prefs)
		if err != nil {
			return err
		}
		total = readTotal
		if r.Method == http.MethodHead {
			var n int64
			if err := tx.QueryRow(ctx, postgrest.BuildPageCount(query.PageSQL), query.Args...).Scan(&n); err != nil {
				return err
			}
			returned = &n
			return nil
		}
		if sql := postgrest.ReadWithCountSQL(query); sql != "" {
			var n int64
			if err := tx.QueryRow(ctx, sql, query.Args...).Scan(&raw, &n); err != nil {
				return err
			}
			returned = &n
			return nil
		}
		return tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw)
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	return writeReadResponse(w, r, raw, rng, total, returned, format, r.URL.Query().Get("select"), postgrest.ContentLocation(relation, r.URL.Query()), overrides)
}

func (s *Server) runOpenAPI(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema string, format postgrest.ResponseFormat) error {
	var raw []byte
	overrides, err := s.withResponseOverrides(ctx, project, session, true, func(ctx context.Context, tx db.Tx) error {
		var cache *postgrest.SchemaCache
		var err error
		if s.cfg.OpenAPIMode == "ignore-privileges" {
			cache, err = s.schemaCache(ctx, tx, project)
		} else {
			cache, err = s.schemaLoader(ctx, tx, project.Schemas, s.cfg.DBExtraSearchPath)
		}
		if err != nil {
			return err
		}
		cache.SetCompatProfile(project.CompatProfile)
		raw, err = cache.OpenAPIJSONWithOptions(schema, postgrest.OpenAPIOptions{
			SecurityActive:   s.cfg.OpenAPISecurityActive,
			ServerProxyURI:   s.cfg.OpenAPIServerProxyURI,
			FollowPrivileges: s.cfg.OpenAPIMode != "ignore-privileges",
			DefaultHost:      openAPIDefaultHost(s.cfg.ListenAddr),
			DefaultScheme:    requestScheme(r),
		})
		return err
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if format.ContentType == "" || !format.OpenAPI {
		format = postgrest.ResponseFormat{ContentType: "application/openapi+json; charset=utf-8"}
	}
	w.Header().Set("Content-Type", format.ContentType)
	if r.Method != http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	}
	w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
	if r.Method == http.MethodHead {
		return nil
	}
	_, _ = w.Write(raw)
	return nil
}

func openAPIDefaultHost(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return listenAddr
	}
	if host == "" {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, port)
}

func relationBuiltinMediaOverride(cache *postgrest.SchemaCache, schema, relation string, format postgrest.ResponseFormat, h http.Header) (postgrest.MediaHandler, bool) {
	if postgrest.CanOverrideBuiltinMedia(format.MediaType) {
		if handler, ok := cache.FindMediaHandlerExact(schema, relation, format.MediaType); ok {
			return handler, true
		}
	}
	if postgrest.AcceptsWildcard(h) {
		return cache.FindMediaHandler(schema, relation, "*/*")
	}
	return postgrest.MediaHandler{}, false
}

func findMediaHandlerForFormat(cache *postgrest.SchemaCache, schema, relation string, format postgrest.ResponseFormat) (postgrest.MediaHandler, bool) {
	for _, media := range postgrest.CustomMediaCandidates(format) {
		if handler, ok := cache.FindMediaHandler(schema, relation, media); ok {
			return handler, true
		}
	}
	return postgrest.MediaHandler{}, false
}

func requestScheme(r *http.Request) string {
	if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		if idx := strings.Index(proto, ","); idx >= 0 {
			proto = proto[:idx]
		}
		proto = strings.ToLower(strings.TrimSpace(proto))
		if proto == "http" || proto == "https" {
			return proto
		}
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func (s *Server) runRootSpec(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, query postgrest.ReadQuery, format postgrest.ResponseFormat) error {
	var raw []byte
	overrides, err := s.withResponseOverrides(ctx, project, session, r.Method != http.MethodPost, func(ctx context.Context, tx db.Tx) error {
		if format.Plan {
			plan, err := explainRead(ctx, tx, query, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		if r.Method == http.MethodHead {
			return nil
		}
		return tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw)
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	w.Header().Set("Content-Type", format.ContentType)
	w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
	if r.Method == http.MethodHead {
		return nil
	}
	_, _ = w.Write(raw)
	return nil
}

func applyReadQueryRuntime(ctx context.Context, tx db.Tx, query postgrest.ReadQuery) error {
	if query.IsolationLevel != "" {
		if _, err := tx.Exec(ctx, "select set_config('default_transaction_isolation', $1, true)", query.IsolationLevel); err != nil {
			return err
		}
	}
	if len(query.FunctionSettings) == 0 {
		return nil
	}
	keys := make([]string, 0, len(query.FunctionSettings))
	for key := range query.FunctionSettings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, err := tx.Exec(ctx, "select set_config($1, $2, true)", key, query.FunctionSettings[key]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) schemaCache(ctx context.Context, tx db.Tx, project multiproject.Project) (*postgrest.SchemaCache, error) {
	key := schemaCacheKey(project)
	now := s.now()
	if s.cfg.SchemaCacheTTL > 0 {
		s.cacheMu.Lock()
		if entry := s.schemaCaches[key]; entry.cache != nil && now.Sub(entry.loadedAt) <= s.cfg.SchemaCacheTTL {
			entry.lastUsed = now
			s.schemaCaches[key] = entry
			s.cacheMu.Unlock()
			return entry.cache, nil
		}
		s.cacheMu.Unlock()
	}
	cache, err := s.schemaLoader(ctx, tx, project.Schemas, s.cfg.DBExtraSearchPath)
	if err != nil {
		return nil, err
	}
	cache.SetCompatProfile(project.CompatProfile)
	if s.cfg.SchemaCacheTTL > 0 {
		s.cacheMu.Lock()
		s.schemaCaches[key] = schemaCacheEntry{cache: cache, loadedAt: now, lastUsed: now}
		s.evictSchemaCachesLocked(now)
		s.cacheMu.Unlock()
	}
	return cache, nil
}

func schemaCacheKey(project multiproject.Project) string {
	dsnHash := sha256.Sum256([]byte(project.DSN))
	return project.Ref + "|" + hex.EncodeToString(dsnHash[:8]) + "|" + strings.Join(project.Schemas, ",") + "|" + string(project.CompatProfile)
}

func (s *Server) evictSchemaCachesLocked(now time.Time) {
	for key, entry := range s.schemaCaches {
		if s.cfg.SchemaCacheTTL > 0 && now.Sub(entry.loadedAt) > s.cfg.SchemaCacheTTL {
			delete(s.schemaCaches, key)
		}
	}
	for s.cfg.SchemaCacheMaxEntries > 0 && len(s.schemaCaches) > s.cfg.SchemaCacheMaxEntries {
		var oldestKey string
		var oldest time.Time
		for key, entry := range s.schemaCaches {
			if oldestKey == "" || entry.lastUsed.Before(oldest) {
				oldestKey = key
				oldest = entry.lastUsed
			}
		}
		if oldestKey == "" {
			return
		}
		delete(s.schemaCaches, oldestKey)
	}
}

type responseHeaderOverride struct {
	name  string
	value string
}

type responseOverrides struct {
	status  *int
	headers []responseHeaderOverride
}

func (s *Server) withResponseOverrides(ctx context.Context, project multiproject.Project, session db.Session, readOnly bool, fn func(context.Context, db.Tx) error) (responseOverrides, error) {
	var overrides responseOverrides
	err := s.runner.WithTx(ctx, project, session, readOnly, func(ctx context.Context, tx db.Tx) error {
		if err := fn(ctx, tx); err != nil {
			return err
		}
		var err error
		overrides, err = readResponseOverrides(ctx, tx)
		return err
	})
	return overrides, err
}

func readResponseOverrides(ctx context.Context, tx db.Tx) (responseOverrides, error) {
	var headersRaw sql.NullString
	var statusRaw sql.NullString
	if err := tx.QueryRow(ctx, `
select
  nullif(current_setting('response.headers', true), ''),
  nullif(current_setting('response.status', true), '')`).Scan(&headersRaw, &statusRaw); err != nil {
		return responseOverrides{}, err
	}
	return parseResponseOverrides(headersRaw, statusRaw)
}

func parseResponseOverrides(headersRaw, statusRaw sql.NullString) (responseOverrides, error) {
	var overrides responseOverrides
	if headersRaw.Valid {
		headers, err := parseResponseHeaderOverrides(headersRaw.String)
		if err != nil {
			return responseOverrides{}, err
		}
		overrides.headers = headers
	}
	if statusRaw.Valid {
		status, err := parseResponseStatusOverride(statusRaw.String)
		if err != nil {
			return responseOverrides{}, err
		}
		overrides.status = &status
	}
	return overrides, nil
}

func parseResponseHeaderOverrides(raw string) ([]responseHeaderOverride, error) {
	var rows []map[string]string
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		return nil, gucHeadersError()
	}
	out := make([]responseHeaderOverride, 0, len(rows))
	for _, row := range rows {
		if len(row) != 1 {
			return nil, gucHeadersError()
		}
		for name, value := range row {
			if strings.TrimSpace(name) == "" {
				return nil, gucHeadersError()
			}
			out = append(out, responseHeaderOverride{name: name, value: value})
		}
	}
	return out, nil
}

func parseResponseStatusOverride(raw string) (int, error) {
	status, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || status < 100 || status > 999 {
		return 0, gucStatusError()
	}
	return status, nil
}

func gucHeadersError() error {
	return &postgrest.Error{
		Status:  http.StatusInternalServerError,
		Code:    "PGRST111",
		Message: "response.headers guc must be a JSON array composed of objects with a single key and a string value",
	}
}

func gucStatusError() error {
	return &postgrest.Error{
		Status:  http.StatusInternalServerError,
		Code:    "PGRST112",
		Message: "response.status guc must be a valid status code",
	}
}

func (o responseOverrides) apply(h http.Header, status int) int {
	seen := map[string]bool{}
	for _, header := range o.headers {
		key := http.CanonicalHeaderKey(header.name)
		lower := strings.ToLower(key)
		if !seen[lower] {
			h.Del(key)
			seen[lower] = true
		}
		h.Add(key, header.value)
	}
	if o.status != nil {
		return *o.status
	}
	return status
}

func (s *Server) authenticate(r *http.Request, project multiproject.Project, path string) (db.Session, error) {
	token, tokenErr := auth.ExtractTokenStrict(r)
	if tokenErr != nil {
		return db.Session{}, jwtError(tokenErr, project.CompatProfile)
	}
	claims := map[string]any{"role": s.cfg.DefaultDBRole}
	if token == "" {
		if s.cfg.AuthRequired {
			return db.Session{}, &postgrest.Error{
				Status:  http.StatusUnauthorized,
				Code:    "PGRST302",
				Message: "Anonymous access is disabled",
				Headers: []postgrest.ResponseHeader{{
					Name:  "WWW-Authenticate",
					Value: "Bearer",
				}},
			}
		}
	} else {
		if project.JWTSecret == "" && s.cfg.JWTJWKS == "" {
			return db.Session{}, &postgrest.Error{Status: http.StatusInternalServerError, Code: "PGRST300", Message: "Server lacks JWT secret"}
		}
		verified, err := auth.VerifyJWT(token, auth.VerifyOptions{
			Secret:    project.JWTSecret,
			JWKS:      s.cfg.JWTJWKS,
			Audiences: s.cfg.JWTAudiences,
		}, s.now())
		if err != nil {
			return db.Session{}, jwtError(err, project.CompatProfile)
		}
		claims = verified
	}
	role, err := auth.RoleFromClaims(claims, s.cfg.DefaultDBRole, s.cfg.AllowedDBRoles, s.cfg.JWTRoleClaimKey)
	if err != nil {
		return db.Session{}, &postgrest.Error{Status: http.StatusUnauthorized, Code: "PGRST303", Message: err.Error()}
	}
	headersJSON, _ := json.Marshal(redactedHeaders(r.Header))
	cookiesJSON, _ := json.Marshal(cookieMap(r))
	return db.Session{
		Role:          role,
		Authenticated: role != s.cfg.DefaultDBRole,
		Claims:        claims,
		ProjectRef:    project.Ref,
		Method:        r.Method,
		Path:          path,
		HeadersJSON:   string(headersJSON),
		CookiesJSON:   string(cookiesJSON),
	}, nil
}

func (s *Server) resolvePreferenceState(ctx context.Context, project multiproject.Project, session *db.Session, prefs *postgrest.Preferences) error {
	session.Rollback = s.cfg.DBTxRollbackAll
	if s.cfg.DBTxAllowOverride && prefs.Transaction != "" {
		prefs.TransactionApplied = true
		session.Rollback = prefs.Transaction == "rollback"
	}
	if prefs.Timezone == "" {
		return nil
	}
	raw := "timezone=" + prefs.Timezone
	if !s.cfg.DBTimezoneEnabled {
		if prefs.HandlingStrict {
			return postgrest.InvalidPreferences([]string{raw})
		}
		prefs.Timezone = ""
		return nil
	}
	ok := false
	err := s.runner.WithTx(ctx, project, *session, true, func(ctx context.Context, tx db.Tx) error {
		return tx.QueryRow(ctx, "select exists(select 1 from pg_timezone_names where name = $1)", prefs.Timezone).Scan(&ok)
	})
	if err != nil {
		return dbSessionError(err, *session)
	}
	if !ok {
		if prefs.HandlingStrict {
			return postgrest.InvalidPreferences([]string{raw})
		}
		prefs.Timezone = ""
		return nil
	}
	session.Timezone = prefs.Timezone
	return nil
}

func (s *Server) validateAggregateSelect(resource postgrest.Resource, rawSelect string) error {
	switch resource.Kind {
	case postgrest.ResourceRelation, postgrest.ResourceRoutine:
		return postgrest.RejectAggregatesIfDisabled(rawSelect, s.cfg.DBAggregatesEnabled)
	default:
		return nil
	}
}

func preferenceAppliedHeader(kind postgrest.ResourceKind, method string, prefs postgrest.Preferences) string {
	filtered := prefs
	switch kind {
	case postgrest.ResourceRelation:
		switch method {
		case http.MethodGet, http.MethodHead:
			filtered.Return = ""
			filtered.ReturnRepresentation = false
			filtered.ReturnMinimal = false
			filtered.Resolution = ""
			filtered.Missing = ""
			filtered.MaxAffected = nil
		case http.MethodPost:
			filtered.MaxAffected = nil
		case http.MethodPatch:
			filtered.Resolution = ""
		case http.MethodDelete:
			filtered.Resolution = ""
			filtered.Missing = ""
		case http.MethodPut:
			filtered.Resolution = ""
			filtered.Missing = ""
			filtered.MaxAffected = nil
		default:
			filtered = postgrest.Preferences{}
		}
	case postgrest.ResourceRoutine:
		filtered.Return = ""
		filtered.ReturnRepresentation = false
		filtered.ReturnMinimal = false
		filtered.Resolution = ""
		filtered.Missing = ""
	case postgrest.ResourceSchema:
		filtered = postgrest.Preferences{}
	default:
		filtered = postgrest.Preferences{}
	}
	return filtered.Header()
}

func (s *Server) runRead(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, query postgrest.ReadQuery, prefs postgrest.Preferences, format postgrest.ResponseFormat, selectRaw string) error {
	var raw []byte
	var total *int64
	var returned *int64
	overrides, err := s.withResponseOverrides(ctx, project, session, true, func(ctx context.Context, tx db.Tx) error {
		if format.Plan {
			plan, err := explainRead(ctx, tx, query, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		readTotal, err := s.readTotal(ctx, tx, query, prefs)
		if err != nil {
			return err
		}
		total = readTotal
		if r.Method == http.MethodHead {
			var n int64
			if err := tx.QueryRow(ctx, postgrest.BuildPageCount(query.PageSQL), query.Args...).Scan(&n); err != nil {
				return err
			}
			returned = &n
			return nil
		}
		return tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw)
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	return writeReadResponse(w, r, raw, query.Range, total, returned, format, selectRaw, "", overrides)
}

func (s *Server) readTotal(ctx context.Context, tx db.Tx, query postgrest.ReadQuery, prefs postgrest.Preferences) (*int64, error) {
	if query.CountSQL == "" {
		return nil, nil
	}
	switch prefs.Count {
	case "":
		return nil, nil
	case "exact":
		return exactTotal(ctx, tx, query)
	case "planned":
		if query.ExplainSQL == "" {
			return exactTotal(ctx, tx, query)
		}
		return plannedTotal(ctx, tx, query)
	case "estimated":
		exact, err := s.estimatedExactThreshold(ctx, tx, query)
		if err != nil || exact == nil {
			return exact, err
		}
		if *exact <= s.cfg.DBMaxRows {
			return exact, nil
		}
		planned, err := plannedTotal(ctx, tx, query)
		if err != nil || planned == nil {
			return exact, err
		}
		if *planned > *exact {
			return planned, nil
		}
		return exact, nil
	default:
		return nil, nil
	}
}

func (s *Server) estimatedExactThreshold(ctx context.Context, tx db.Tx, query postgrest.ReadQuery) (*int64, error) {
	if s.cfg.DBMaxRows <= 0 || query.PlanCountSQL == "" {
		return exactTotal(ctx, tx, query)
	}
	var n int64
	sql := postgrest.BuildLimitedCount(query.PlanCountSQL, s.cfg.DBMaxRows+1)
	if sql == "" {
		return exactTotal(ctx, tx, query)
	}
	if err := tx.QueryRow(ctx, sql, query.CountArgs...).Scan(&n); err != nil {
		return nil, err
	}
	return &n, nil
}

func exactTotal(ctx context.Context, tx db.Tx, query postgrest.ReadQuery) (*int64, error) {
	var n int64
	if err := tx.QueryRow(ctx, query.CountSQL, query.CountArgs...).Scan(&n); err != nil {
		return nil, err
	}
	return &n, nil
}

func plannedTotal(ctx context.Context, tx db.Tx, query postgrest.ReadQuery) (*int64, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, query.ExplainSQL, query.ExplainArgs...).Scan(&raw); err != nil {
		return nil, err
	}
	var plans []struct {
		Plan struct {
			PlanRows int64 `json:"Plan Rows"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		return nil, err
	}
	if len(plans) == 0 {
		return nil, nil
	}
	return &plans[0].Plan.PlanRows, nil
}

func writeReadResponse(w http.ResponseWriter, r *http.Request, raw []byte, rng postgrest.RangeSpec, total *int64, returnedOverride *int64, format postgrest.ResponseFormat, selectRaw, contentLocation string, overrides responseOverrides) error {
	if format.ContentType == "" {
		format = postgrest.ResponseFormat{ContentType: "application/json; charset=utf-8"}
	}
	if format.Plan {
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		if r.Method != http.MethodHead {
			_, _ = w.Write(raw)
		}
		return nil
	}
	returned := int64(0)
	if returnedOverride != nil {
		returned = *returnedOverride
	} else if len(raw) > 0 {
		returned = countJSONRows(raw)
	}
	status, rangeErr := rng.ResponseStatus(returned, total)
	w.Header().Set("Content-Range", rng.ContentRange(returned, total))
	if contentLocation != "" {
		w.Header().Set("Content-Location", contentLocation)
	}
	if rangeErr != nil {
		var pe *postgrest.Error
		if errors.As(rangeErr, &pe) {
			writePGRSTError(w, pe)
			return nil
		}
		return rangeErr
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), status))
		return nil
	}
	if format.Custom {
		body, err := postgrest.FormatBody(raw, format, selectRaw)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), status))
		_, _ = w.Write(body)
		return nil
	}
	body, err := postgrest.FormatBody(raw, format, selectRaw)
	if err != nil {
		w.Header().Del("Content-Range")
		return err
	}
	w.Header().Set("Content-Type", format.ContentType)
	w.WriteHeader(overrides.apply(w.Header(), status))
	_, _ = w.Write(body)
	return nil
}

func singleRowRPCFormat(format postgrest.ResponseFormat) postgrest.ResponseFormat {
	if format.Plan || format.Custom || format.CSV || format.GeoJSON {
		return format
	}
	format.Singular = true
	return format
}

func validateSingularRows(format postgrest.ResponseFormat, rows int64) error {
	if !format.Singular {
		return nil
	}
	if rows != 1 {
		return postgrest.SingularRowsError(rows)
	}
	return nil
}

func validateSingularBody(format postgrest.ResponseFormat, raw []byte) error {
	if !format.Singular {
		return nil
	}
	_, err := postgrest.SingularJSON(raw)
	return err
}

func writeVoidRPCResponse(w http.ResponseWriter, overrides responseOverrides) {
	w.Header().Set("Content-Range", "0-0/*")
	w.WriteHeader(overrides.apply(w.Header(), http.StatusNoContent))
}

func directRPCContentRange(prefs postgrest.Preferences) string {
	if prefs.Count != "" {
		return "0-0/1"
	}
	return "0-0/*"
}

func mutationContentRange(method string, prefs postgrest.Preferences, affected int64) string {
	total := "*"
	if prefs.Count != "" {
		total = strconv.FormatInt(affected, 10)
	}
	switch method {
	case http.MethodPost, http.MethodDelete:
		return contentRangeValue(1, 0, total)
	default:
		return contentRangeValue(0, affected-1, total)
	}
}

func contentRangeValue(lower, upper int64, total string) string {
	rangePart := "*"
	if total != "0" && lower <= upper {
		rangePart = strconv.FormatInt(lower, 10) + "-" + strconv.FormatInt(upper, 10)
	}
	return rangePart + "/" + total
}

func (s *Server) runRPCPost(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, schema, routine string, body postgrest.RPCPayload, prefs postgrest.Preferences, format postgrest.ResponseFormat) error {
	var raw []byte
	var direct bool
	var rng postgrest.RangeSpec
	var total *int64
	var voidResult bool
	overrides, err := s.withResponseOverrides(ctx, project, session, false, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		format = postgrest.ResolveGeoJSONForRoutine(format, cache, schema, routine, r.URL.Query().Get("select"))
		query, err := postgrest.BuildRPCWithPayload(schema, routine, r.URL.Query(), r.Header, r.Method, body, prefs, cache)
		if err != nil {
			return err
		}
		if query.SingleRow {
			format = singleRowRPCFormat(format)
		}
		if err := applyReadQueryRuntime(ctx, tx, query); err != nil {
			return err
		}
		direct = query.PageSQL == ""
		voidResult = query.Void
		if format.Plan {
			query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
			plan, err := explainRead(ctx, tx, query, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		if direct {
			if err := enforceRPCMaxAffected(prefs, true, 0); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw); err != nil {
				return err
			}
			return validateSingularBody(format, raw)
		}
		readTotal, err := s.readTotal(ctx, tx, query, prefs)
		if err != nil {
			return err
		}
		total = readTotal
		if prefs.EnforceMaxAffected() {
			rng = query.Range
			var affected int64
			if err := tx.QueryRow(ctx, postgrest.BuildPageAggregateCountWithMaxRows(query.PageSQL, s.cfg.DBMaxRows), query.Args...).Scan(&raw, &affected); err != nil {
				return err
			}
			if err := enforceRPCMaxAffected(prefs, false, affected); err != nil {
				return err
			}
			return validateSingularRows(format, affected)
		}
		query = postgrest.ApplyMaxRows(query, s.cfg.DBMaxRows)
		rng = query.Range
		if err := tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw); err != nil {
			return err
		}
		return validateSingularRows(format, countJSONRows(raw))
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if format.Plan {
		w.Header().Set("Content-Type", format.ContentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		_, _ = w.Write(raw)
		return nil
	}
	if direct && voidResult {
		writeVoidRPCResponse(w, overrides)
		return nil
	}
	responseBody, err := postgrest.FormatBody(raw, format, r.URL.Query().Get("select"))
	if err != nil {
		return err
	}
	returned := int64(1)
	if !direct {
		returned = countJSONRows(raw)
	}
	if direct {
		w.Header().Set("Content-Range", directRPCContentRange(prefs))
	} else {
		status, rangeErr := rng.ResponseStatus(returned, total)
		w.Header().Set("Content-Range", rng.ContentRange(returned, total))
		if rangeErr != nil {
			var pe *postgrest.Error
			if errors.As(rangeErr, &pe) {
				writePGRSTError(w, pe)
				return nil
			}
			return rangeErr
		}
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), status))
		_, _ = w.Write(responseBody)
		return nil
	}
	w.Header().Set("Content-Type", format.ContentType)
	w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
	_, _ = w.Write(responseBody)
	return nil
}

func explainRead(ctx context.Context, tx db.Tx, query postgrest.ReadQuery, format postgrest.ResponseFormat) ([]byte, error) {
	sql := query.SQL
	args := query.Args
	if query.PlanSQL != "" {
		sql = query.PlanSQL
		args = query.PlanArgs
		if format.PlanFor == "application/vnd.pgrst.object+json" && query.PageSQL != "" {
			prefs := postgrest.Preferences{}
			if query.CountSQL != "" {
				prefs.Count = "exact"
			}
			sql = postgrest.BuildReadPlanObject(query.PageSQL, query.PlanCountSQL, prefs, query.Range, 0)
		}
	}
	return explain(ctx, tx, sql, args, format)
}

func explain(ctx context.Context, tx db.Tx, sql string, args []any, format postgrest.ResponseFormat) ([]byte, error) {
	opts := []string{"format " + format.PlanFormat}
	for _, opt := range format.PlanOptions {
		switch strings.ToLower(opt) {
		case "analyze", "verbose", "settings", "buffers", "wal":
			opts = append(opts, strings.ToLower(opt)+" true")
		}
	}
	rows, err := tx.Query(ctx, "explain ("+strings.Join(opts, ", ")+") "+sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if format.PlanFormat == "json" {
		return []byte(strings.Join(lines, "\n") + "\n"), nil
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func (s *Server) runMutation(ctx context.Context, w http.ResponseWriter, r *http.Request, project multiproject.Project, session db.Session, query postgrest.MutationQuery, prefs postgrest.Preferences, representationStatus int, format postgrest.ResponseFormat) error {
	var raw []byte
	var affected int64
	overrides, err := s.withResponseOverrides(ctx, project, session, false, func(ctx context.Context, tx db.Tx) error {
		if format.Plan {
			planSQL, planArgs := mutationPlanSQL(query, format)
			plan, err := explain(ctx, tx, planSQL, planArgs, format)
			if err != nil {
				return err
			}
			raw = plan
			return nil
		}
		if err := tx.QueryRow(ctx, query.SQL, query.Args...).Scan(&raw, &affected); err != nil {
			return err
		}
		if prefs.EnforceMaxAffected() && affected > *prefs.MaxAffected {
			return maxAffectedError(affected)
		}
		if err := validateSingularRows(format, affected); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	if format.Plan {
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), http.StatusOK))
		_, _ = w.Write(raw)
		return nil
	}
	w.Header().Set("Content-Range", mutationContentRange(r.Method, prefs, affected))
	if prefs.ReturnRepresentation {
		body, err := postgrest.FormatBody(raw, format, r.URL.Query().Get("select"))
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", format.ContentType)
		w.WriteHeader(overrides.apply(w.Header(), representationStatus))
		_, _ = w.Write(body)
		return nil
	}
	if representationStatus == http.StatusCreated {
		w.WriteHeader(overrides.apply(w.Header(), http.StatusCreated))
		return nil
	}
	w.WriteHeader(overrides.apply(w.Header(), http.StatusNoContent))
	return nil
}

func mutationPlanSQL(query postgrest.MutationQuery, format postgrest.ResponseFormat) (string, []any) {
	if format.PlanFor == "application/vnd.pgrst.object+json" && query.PlanObjectSQL != "" {
		return query.PlanObjectSQL, query.PlanArgs
	}
	if query.PlanSQL != "" {
		return query.PlanSQL, query.PlanArgs
	}
	return query.SQL, query.Args
}

func (s *Server) handleOptions(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	target, err := multiproject.ResolveRequest(r, s.cfg)
	if err != nil {
		return requestError(http.StatusBadRequest, "PGRST_GO_PROJECT", err.Error())
	}
	project, err := s.registry.Resolve(target.ProjectRef)
	if err != nil {
		return projectResolveRequestError(err)
	}
	setResponseCompatibilityProfile(w, project.CompatProfile)
	resource, err := postgrest.ParseResourceForProfile(target.Path, project.CompatProfile)
	if err != nil {
		return err
	}
	if resource.Kind == postgrest.ResourceSchema && s.cfg.OpenAPIMode == "disabled" {
		return postgrest.OpenAPIDisabled()
	}
	if resource.Kind == postgrest.ResourceSchema && s.cfg.DBRootSpec != "" {
		resource = postgrest.Resource{Kind: postgrest.ResourceRoutine, Name: s.cfg.DBRootSpec}
	}
	schema, err := postgrest.SchemaFromHeaders(r.Header, r.Method, project.Schemas)
	if err != nil {
		return err
	}
	session := db.Session{
		Role:          s.cfg.DefaultDBRole,
		Authenticated: false,
		Claims:        map[string]any{"role": s.cfg.DefaultDBRole},
		ProjectRef:    project.Ref,
		Method:        r.Method,
		Path:          target.Path,
		HeadersJSON:   "{}",
		CookiesJSON:   "{}",
	}
	var allow string
	err = s.runner.WithTx(ctx, project, session, true, func(ctx context.Context, tx db.Tx) error {
		cache, err := s.schemaCache(ctx, tx, project)
		if err != nil {
			return err
		}
		allow, err = optionsAllow(schema, resource, cache)
		return err
	})
	if err != nil {
		return dbSessionError(err, session)
	}
	w.Header().Set("Allow", allow)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
	return nil
}

func optionsAllow(schema string, resource postgrest.Resource, cache *postgrest.SchemaCache) (string, error) {
	switch resource.Kind {
	case postgrest.ResourceSchema:
		return "OPTIONS,GET,HEAD", nil
	case postgrest.ResourceRelation:
		table, ok := cache.Table(schema, resource.Name)
		if !ok {
			return "", cache.TableNotFound(schema, resource.Name)
		}
		methods := []string{"OPTIONS", "GET", "HEAD"}
		if table.Insertable {
			methods = append(methods, "POST")
		}
		if table.Insertable && table.Updatable && len(table.PrimaryKey) > 0 {
			methods = append(methods, "PUT")
		}
		if table.Updatable {
			methods = append(methods, "PATCH")
		}
		if table.Deletable {
			methods = append(methods, "DELETE")
		}
		return strings.Join(methods, ","), nil
	case postgrest.ResourceRoutine:
		routine, ok := cache.FindRoutine(schema, resource.Name)
		if !ok {
			return "", postgrest.RoutineNotFound(schema, resource.Name)
		}
		if strings.EqualFold(routine.Volatility, "volatile") {
			return "OPTIONS,POST", nil
		}
		return "OPTIONS,GET,HEAD,POST", nil
	default:
		return "", &postgrest.Error{Status: http.StatusNotFound, Code: "PGRST125", Message: "Invalid path specified in request URL"}
	}
}

func (s *Server) applyCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" && r.Method != http.MethodOptions {
		return
	}
	allow := ""
	for _, candidate := range s.cfg.CORSAllowedOrigins {
		switch {
		case candidate == "*":
			allow = "*"
		case origin != "" && candidate == origin:
			allow = candidate
		}
		if allow != "" {
			break
		}
	}
	if allow == "" {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", allow)
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS, HEAD")
	w.Header().Set("Access-Control-Allow-Headers", corsAllowedHeaders(s.cfg.CORSAllowedHeaders, r.Header.Get("Access-Control-Request-Headers")))
	w.Header().Set("Access-Control-Expose-Headers", strings.Join(s.cfg.CORSExposeHeaders, ", "))
	w.Header().Set("Access-Control-Max-Age", "86400")
	if origin != "" {
		addVary(w.Header(), "Origin")
	}
}

func corsAllowedHeaders(configured []string, requestedRaw string) string {
	simpleHeaders := []string{"Accept", "Accept-Language", "Content-Language"}
	requested := splitHeaderList(requestedRaw)
	seen := map[string]bool{}
	out := make([]string, 0, len(configured)+len(requested)+len(simpleHeaders))
	add := func(header string) {
		header = http.CanonicalHeaderKey(strings.TrimSpace(header))
		if header == "" {
			return
		}
		key := strings.ToLower(header)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, header)
	}
	insertedRequested := false
	addRequested := func() {
		if insertedRequested {
			return
		}
		for _, header := range requested {
			add(header)
		}
		insertedRequested = true
	}
	for _, header := range configured {
		add(header)
		if strings.EqualFold(strings.TrimSpace(header), "Authorization") {
			addRequested()
		}
	}
	addRequested()
	for _, header := range simpleHeaders {
		add(header)
	}
	return strings.Join(out, ", ")
}

func splitHeaderList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func addVary(h http.Header, values ...string) {
	seen := map[string]bool{}
	var out []string
	for _, existing := range h.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if part == "*" {
				h.Set("Vary", "*")
				return
			}
			key := strings.ToLower(part)
			if !seen[key] {
				seen[key] = true
				out = append(out, part)
			}
		}
	}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if !seen[key] {
			seen[key] = true
			out = append(out, value)
		}
	}
	if len(out) > 0 {
		h.Set("Vary", strings.Join(out, ", "))
	}
}

type mutationRowsPayload struct {
	Rows             []map[string]any
	JSONBodyIsObject bool
}

func readRows(r *http.Request, maxBytes int64, q url.Values) ([]map[string]any, error) {
	payload, err := readRowsPayload(r, maxBytes, q)
	if err != nil {
		return nil, err
	}
	return payload.Rows, nil
}

func readRowsPayload(r *http.Request, maxBytes int64, q url.Values) (mutationRowsPayload, error) {
	switch payloadContentType(r.Header.Get("Content-Type")) {
	case "application/json", "application/vnd.pgrst.array+json", "application/vnd.pgrst.array":
		return readJSONRowsPayload(r, maxBytes, strings.TrimSpace(q.Get("columns")) == "")
	case "text/csv":
		rows, err := readCSVRows(r, maxBytes)
		return mutationRowsPayload{Rows: rows}, err
	case "application/x-www-form-urlencoded":
		row, err := readURLEncodedObject(r, maxBytes, false)
		if err != nil {
			return mutationRowsPayload{}, err
		}
		return mutationRowsPayload{Rows: []map[string]any{row}}, nil
	default:
		return mutationRowsPayload{}, unsupportedContentType(r.Header.Get("Content-Type"))
	}
}

func readJSONRows(r *http.Request, maxBytes int64, requireUniformKeys bool) ([]map[string]any, error) {
	payload, err := readJSONRowsPayload(r, maxBytes, requireUniformKeys)
	if err != nil {
		return nil, err
	}
	return payload.Rows, nil
}

func readJSONRowsPayload(r *http.Request, maxBytes int64, requireUniformKeys bool) (mutationRowsPayload, error) {
	raw, err := readRequestBody(r, maxBytes)
	if err != nil {
		return mutationRowsPayload{}, err
	}
	var v any
	if err := decodeJSONRaw(raw, &v); err != nil {
		var ae apiError
		if errors.As(err, &ae) {
			return mutationRowsPayload{}, err
		}
		return mutationRowsPayload{}, invalidJSONBody()
	}
	switch x := v.(type) {
	case map[string]any:
		normalizeJSONMap(x)
		return mutationRowsPayload{Rows: []map[string]any{x}, JSONBodyIsObject: true}, nil
	case []any:
		rows := make([]map[string]any, 0, len(x))
		var canonicalKeys string
		for _, item := range x {
			row, ok := item.(map[string]any)
			if !ok {
				return mutationRowsPayload{}, nonUniformJSONBody()
			}
			normalizeJSONMap(row)
			if requireUniformKeys {
				keys := strings.Join(sortedMapKeys(row), "\x00")
				if len(rows) == 0 {
					canonicalKeys = keys
				} else if keys != canonicalKeys {
					return mutationRowsPayload{}, nonUniformJSONBody()
				}
			}
			rows = append(rows, row)
		}
		return mutationRowsPayload{Rows: rows}, nil
	default:
		return mutationRowsPayload{}, nonUniformJSONBody()
	}
}

func readCSVRows(r *http.Request, maxBytes int64) ([]map[string]any, error) {
	raw, err := readRequestBody(r, maxBytes)
	if err != nil {
		return nil, err
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		return nil, requestError(http.StatusBadRequest, "PGRST102", "invalid csv body")
	}
	if len(records) == 0 {
		return nil, requestError(http.StatusBadRequest, "PGRST102", "empty csv body")
	}
	cols := records[0]
	if len(cols) == 0 {
		return nil, requestError(http.StatusBadRequest, "PGRST102", "empty csv header")
	}
	for i, col := range cols {
		col = strings.TrimPrefix(strings.TrimSpace(col), "\ufeff")
		if err := postgrest.CheckIdent("column", col); err != nil {
			return nil, err
		}
		cols[i] = col
	}
	rows := make([]map[string]any, 0, len(records)-1)
	for _, record := range records[1:] {
		if len(record) != len(cols) {
			return nil, requestError(http.StatusBadRequest, "PGRST102", "All lines must have same number of fields")
		}
		row := make(map[string]any, len(cols))
		for i, value := range record {
			if value == "NULL" {
				row[cols[i]] = nil
				continue
			}
			row[cols[i]] = value
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func readMutationObject(r *http.Request, maxBytes int64) (map[string]any, error) {
	return readMutationObjectForMethod(r, maxBytes, false, false)
}

func readMutationObjectForMethod(r *http.Request, maxBytes int64, emptyJSONAsObject bool, singleArrayAsObject bool) (map[string]any, error) {
	switch payloadContentType(r.Header.Get("Content-Type")) {
	case "application/json", "application/vnd.pgrst.array+json", "application/vnd.pgrst.array":
		return readJSONObjectForMutation(r, maxBytes, emptyJSONAsObject, singleArrayAsObject)
	case "application/x-www-form-urlencoded":
		return readURLEncodedObject(r, maxBytes, false)
	case "text/csv":
		rows, err := readCSVRows(r, maxBytes)
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, requestError(http.StatusBadRequest, "PGRST102", "body must contain a single object")
		}
		return rows[0], nil
	default:
		return nil, unsupportedContentType(r.Header.Get("Content-Type"))
	}
}

func readRPCPayload(r *http.Request, maxBytes int64, q url.Values) (postgrest.RPCPayload, error) {
	switch payloadContentType(r.Header.Get("Content-Type")) {
	case "application/json", "application/vnd.pgrst.array+json", "application/vnd.pgrst.array":
		raw, params, err := readRPCJSONPayload(r, maxBytes, q)
		if err != nil {
			return postgrest.RPCPayload{}, err
		}
		return postgrest.RawRPCPayload("application/json", raw, params), nil
	case "application/x-www-form-urlencoded":
		params, err := readURLEncodedObject(r, maxBytes, true)
		if err != nil {
			return postgrest.RPCPayload{}, err
		}
		params = filterRPCParamsByColumns(params, q)
		return postgrest.NamedRPCPayload(params), nil
	case "text/csv":
		rows, err := readCSVRows(r, maxBytes)
		if err != nil {
			return postgrest.RPCPayload{}, err
		}
		if len(rows) == 0 {
			return postgrest.NamedRPCPayload(nil), nil
		}
		return postgrest.NamedRPCPayload(filterRPCParamsByColumns(rows[0], q)), nil
	case "text/plain", "text/xml", "application/octet-stream":
		raw, err := readRequestBody(r, maxBytes)
		if err != nil {
			return postgrest.RPCPayload{}, err
		}
		return postgrest.RawRPCPayload(payloadContentType(r.Header.Get("Content-Type")), raw, nil), nil
	default:
		return postgrest.RPCPayload{}, unsupportedContentType(r.Header.Get("Content-Type"))
	}
}

func readRPCJSONPayload(r *http.Request, maxBytes int64, q url.Values) ([]byte, map[string]any, error) {
	raw, err := readRequestBody(r, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	var v any
	if err := decodeJSONRaw(raw, &v); err != nil {
		var ae apiError
		if errors.As(err, &ae) {
			return nil, nil, err
		}
		return nil, nil, invalidJSONBody()
	}
	params := map[string]any{}
	if obj, ok := v.(map[string]any); ok {
		normalizeJSONMap(obj)
		params = obj
	} else if rows, ok := v.([]any); ok && len(rows) > 0 {
		if obj, ok := rows[0].(map[string]any); ok {
			normalizeJSONMap(obj)
			params = obj
		}
	}
	params = filterRPCParamsByColumns(params, q)
	return raw, params, nil
}

func filterRPCParamsByColumns(params map[string]any, q url.Values) map[string]any {
	raw := strings.TrimSpace(q.Get("columns"))
	if raw == "" || len(params) == 0 {
		return params
	}
	allowed := map[string]bool{}
	cols, err := postgrest.ColumnsParam(raw)
	if err != nil {
		// Malformed lists fall through unfiltered; the builders report the parse error.
		return params
	}
	for _, name := range cols {
		allowed[name] = true
	}
	if len(allowed) == 0 {
		return params
	}
	out := make(map[string]any, len(allowed))
	for key, value := range params {
		if allowed[key] {
			out[key] = value
		}
	}
	return out
}

func readJSONObject(r *http.Request, maxBytes int64, emptyAsObject bool) (map[string]any, error) {
	return readJSONObjectForMutation(r, maxBytes, emptyAsObject, false)
}

func readJSONObjectForMutation(r *http.Request, maxBytes int64, emptyAsObject bool, singleArrayAsObject bool) (map[string]any, error) {
	raw, err := readRequestBody(r, maxBytes)
	if err != nil {
		return nil, err
	}
	if emptyAsObject && len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var v any
	if err := decodeJSONRaw(raw, &v); err != nil {
		var ae apiError
		if errors.As(err, &ae) {
			return nil, err
		}
		return nil, invalidJSONBody()
	}
	out, ok := v.(map[string]any)
	if !ok && singleArrayAsObject {
		if rows, isRows := v.([]any); isRows && len(rows) == 1 {
			out, ok = rows[0].(map[string]any)
		} else if isRows && len(rows) == 0 {
			out, ok = map[string]any{}, true
		}
	}
	if out == nil {
		return nil, requestError(http.StatusBadRequest, "PGRST102", "body must be a json object")
	}
	normalizeJSONMap(out)
	return out, nil
}

func readURLEncodedObject(r *http.Request, maxBytes int64, preserveRepeated bool) (map[string]any, error) {
	raw, err := readRequestBody(r, maxBytes)
	if err != nil {
		return nil, err
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, requestError(http.StatusBadRequest, "PGRST102", "invalid urlencoded body")
	}
	out := make(map[string]any, len(values))
	for key, vals := range values {
		if err := postgrest.CheckIdent("payload field", key); err != nil {
			return nil, err
		}
		if preserveRepeated && len(vals) > 1 {
			out[key] = append([]string(nil), vals...)
			continue
		}
		if len(vals) == 0 {
			out[key] = ""
			continue
		}
		out[key] = vals[0]
	}
	return out, nil
}

func readRequestBody(r *http.Request, maxBytes int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, requestError(http.StatusRequestEntityTooLarge, "PGRST_GO_BODY_TOO_LARGE", "request body is too large")
	}
	return raw, nil
}

func decodeJSONRaw(raw []byte, dest any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("empty json body")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return errors.New("body must contain a single json value")
	}
	return nil
}

func payloadContentType(contentType string) string {
	if strings.TrimSpace(contentType) == "" {
		return "application/json"
	}
	parts := strings.Split(strings.ToLower(contentType), ";")
	base := strings.TrimSpace(parts[0])
	if base == "application/vnd.pgrst.array+json" || base == "application/vnd.pgrst.array" ||
		base == "application/vnd.pgrst.object+json" || base == "application/vnd.pgrst.object" {
		for _, part := range parts[1:] {
			key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
			if ok && strings.TrimSpace(key) == "nulls" && strings.Trim(strings.TrimSpace(value), `"`) == "stripped" {
				return base + ";nulls=stripped"
			}
		}
	}
	return base
}

func unsupportedContentType(contentType string) error {
	return requestError(http.StatusBadRequest, "PGRST102", "Content-Type not acceptable: "+payloadContentType(contentType))
}

func invalidJSONBody() error {
	return requestError(http.StatusBadRequest, "PGRST102", "Empty or invalid json")
}

func nonUniformJSONBody() error {
	return requestError(http.StatusBadRequest, "PGRST102", "All object keys must match")
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func normalizeJSONMap(m map[string]any) {
	for key, value := range m {
		m[key] = normalizeJSONValue(value)
	}
}

func normalizeJSONValue(value any) any {
	switch v := value.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n
		}
		f, _ := v.Float64()
		return f
	case []any:
		for i := range v {
			v[i] = normalizeJSONValue(v[i])
		}
		return v
	case map[string]any:
		normalizeJSONMap(v)
		return v
	default:
		return value
	}
}

func countJSONRows(raw []byte) int64 {
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return 1
	}
	return int64(len(arr))
}

type apiError struct {
	status int
	code   string
	msg    string
}

func (e apiError) Error() string {
	return e.msg
}

func requestError(status int, code, msg string) error {
	return apiError{status: status, code: code, msg: msg}
}

func projectResolveRequestError(err error) error {
	if errors.Is(err, multiproject.ErrProjectNotFound) {
		return requestError(http.StatusNotFound, "PGRST_GO_PROJECT_NOT_FOUND", "project not found")
	}
	if errors.Is(err, multiproject.ErrProjectInactive) {
		return requestError(http.StatusForbidden, "PGRST_GO_PROJECT_INACTIVE", "project is not active")
	}
	return requestError(http.StatusBadRequest, "PGRST_GO_PROJECT", err.Error())
}

func unsupportedMethod(method string) error {
	return &postgrest.Error{
		Status:  http.StatusMethodNotAllowed,
		Code:    "PGRST117",
		Message: "Unsupported HTTP method: " + method,
	}
}

func unsupportedRPCMethod(method string) error {
	return &postgrest.Error{
		Status:  http.StatusMethodNotAllowed,
		Code:    "PGRST101",
		Message: "Cannot use the " + method + " method on RPC",
	}
}

func maxAffectedError(affected int64) error {
	return &postgrest.Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST124",
		Message: "Query result exceeds max-affected preference constraint",
		Details: fmt.Sprintf("The query affects %d rows", affected),
	}
}

func enforceRPCMaxAffected(prefs postgrest.Preferences, direct bool, affected int64) error {
	if !prefs.EnforceMaxAffected() {
		return nil
	}
	if direct {
		return maxAffectedRPCError()
	}
	if affected > *prefs.MaxAffected {
		return maxAffectedError(affected)
	}
	return nil
}

// scanPage reads a routine's page body and row count. HEAD only counts; other
// methods take both from one statement when the query allows it, so the routine
// runs once, as in PostgREST.
func scanPage(ctx context.Context, tx db.Tx, query postgrest.ReadQuery, method string, raw *[]byte, n *int64) error {
	if method == http.MethodHead {
		return tx.QueryRow(ctx, postgrest.BuildPageCount(query.PageSQL), query.Args...).Scan(n)
	}
	if sql := postgrest.ReadWithCountSQL(query); sql != "" {
		return tx.QueryRow(ctx, sql, query.Args...).Scan(raw, n)
	}
	if err := tx.QueryRow(ctx, postgrest.BuildPageCount(query.PageSQL), query.Args...).Scan(n); err != nil {
		return err
	}
	return tx.QueryRow(ctx, query.SQL, query.Args...).Scan(raw)
}

func enforceRPCMaxAffectedFromPage(ctx context.Context, tx db.Tx, prefs postgrest.Preferences, pageSQL string, args []any) error {
	if !prefs.EnforceMaxAffected() {
		return nil
	}
	var affected int64
	if err := tx.QueryRow(ctx, postgrest.BuildPageCount(pageSQL), args...).Scan(&affected); err != nil {
		return err
	}
	return enforceRPCMaxAffected(prefs, false, affected)
}

func maxAffectedRPCError() error {
	return &postgrest.Error{
		Status:  http.StatusBadRequest,
		Code:    "PGRST128",
		Message: "Function must return SETOF or TABLE when max-affected preference is used with handling=strict",
	}
}

func jwtError(err error, profile compat.Profile) error {
	msg := err.Error()
	if msg == "invalid jwt signature" {
		if profile.IsV12() {
			msg = "JWSError JWSInvalidSignature"
		} else {
			msg = "JWT cryptographic operation failed"
		}
	}
	switch msg {
	case "jwt expired":
		return bearerJWTError("PGRST303", "JWT expired")
	case "jwt not active":
		return bearerJWTError("PGRST303", "JWT not yet valid")
	case "JWT not in audience":
		return bearerJWTError("PGRST303", "JWT not in audience")
	default:
		if strings.HasPrefix(msg, "The JWT ") {
			return bearerJWTError("PGRST303", msg)
		}
		return bearerJWTError("PGRST301", msg)
	}
}

func bearerJWTError(code, msg string) error {
	return &postgrest.Error{
		Status:  http.StatusUnauthorized,
		Code:    code,
		Message: msg,
		Headers: []postgrest.ResponseHeader{{
			Name:  "WWW-Authenticate",
			Value: `Bearer error="invalid_token", error_description=` + strconv.Quote(msg),
		}},
	}
}

func (s *Server) writeError(w http.ResponseWriter, err error) {
	var ae apiError
	if errors.As(err, &ae) {
		writeError(w, ae.status, ae.code, ae.msg, false)
		return
	}
	var unavailable *db.AvailabilityError
	if errors.As(err, &unavailable) {
		writePGRSTError(w, availabilityPGRSTError(unavailable))
		return
	}
	var pe *postgrest.Error
	if errors.As(err, &pe) {
		writePGRSTError(w, pe)
		return
	}
	if postgrest.Dedicated(err) {
		writeError(w, postgrest.Status(err), "PGRST_GO_UNSUPPORTED", err.Error(), true)
		return
	}
	writeError(w, http.StatusInternalServerError, "PGRST_GO_INTERNAL", err.Error(), false)
}

func availabilityPGRSTError(unavailable *db.AvailabilityError) *postgrest.Error {
	retryAfter := int((unavailable.RetryAfter + time.Second - 1) / time.Second)
	if retryAfter < 1 {
		retryAfter = 1
	}
	return &postgrest.Error{
		Status:  http.StatusServiceUnavailable,
		Code:    unavailable.Code,
		Message: unavailable.Message,
		Headers: []postgrest.ResponseHeader{{Name: "Retry-After", Value: strconv.Itoa(retryAfter)}},
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string, dedicated bool) {
	writePGRSTError(w, &postgrest.Error{Status: status, Code: code, Message: msg, Dedicated: dedicated})
}

func writePGRSTError(w http.ResponseWriter, err *postgrest.Error) {
	w.Header().Del("Preference-Applied")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err.Code != "" && !responseCompatibilityProfile(w).IsV12() {
		w.Header().Set("Proxy-Status", "PostgREST; error="+err.Code)
	}
	for _, header := range err.Headers {
		if strings.TrimSpace(header.Name) == "" {
			continue
		}
		w.Header().Add(header.Name, header.Value)
	}
	if err.Dedicated {
		w.Header().Set("X-Supabase-Rest-Requires-Dedicated", "true")
	}
	if err.RawBody != nil {
		w.WriteHeader(err.Status)
		_, _ = w.Write(err.RawBody)
		return
	}
	body, marshalErr := marshalJSONNoHTMLEscape(map[string]any{
		"code":    err.Code,
		"message": err.Message,
		"details": err.Details,
		"hint":    err.Hint,
	})
	if marshalErr != nil {
		w.WriteHeader(err.Status)
		return
	}
	w.WriteHeader(err.Status)
	_, _ = w.Write(body)
}

func setResponseCompatibilityProfile(w http.ResponseWriter, profile compat.Profile) {
	if observed, ok := w.(*observedResponseWriter); ok {
		observed.compatProfile = compat.Effective(profile)
	}
}

func responseCompatibilityProfile(w http.ResponseWriter) compat.Profile {
	if observed, ok := w.(*observedResponseWriter); ok {
		return compat.Effective(observed.compatProfile)
	}
	return compat.V15
}

func marshalJSONNoHTMLEscape(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func dbError(err error) error {
	return dbErrorWithAuth(err, true)
}

func dbSessionError(err error, session db.Session) error {
	return dbErrorWithAuth(err, session.Authenticated)
}

func dbErrorWithAuth(err error, authed bool) error {
	var api apiError
	if errors.As(err, &api) {
		return api
	}
	var pe *postgrest.Error
	if errors.As(err, &pe) {
		return pe
	}
	var unavailable *db.AvailabilityError
	if errors.As(err, &unavailable) {
		return availabilityPGRSTError(unavailable)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if custom := pgRESTSQLError(pgErr); custom != nil {
			return custom
		}
		if custom := ptSQLError(pgErr); custom != nil {
			return custom
		}
		var headers []postgrest.ResponseHeader
		if pgErr.Code == "42501" && !authed {
			headers = []postgrest.ResponseHeader{{
				Name:  "WWW-Authenticate",
				Value: "Bearer",
			}}
		}
		return &postgrest.Error{
			Status:  pgErrorStatus(pgErr, authed),
			Code:    pgErr.Code,
			Message: pgErr.Message,
			Details: nullIfEmpty(pgErr.Detail),
			Hint:    nullIfEmpty(pgErr.Hint),
			Headers: headers,
		}
	}
	return requestError(http.StatusBadRequest, "PGRST_GO_DB", err.Error())
}

func pgErrorStatus(pgErr *pgconn.PgError, authed bool) int {
	code := pgErr.Code
	msg := pgErr.Message
	switch {
	case strings.HasPrefix(code, "08"):
		return http.StatusServiceUnavailable
	case strings.HasPrefix(code, "09"):
		return http.StatusInternalServerError
	case strings.HasPrefix(code, "0L"), strings.HasPrefix(code, "0P"):
		return http.StatusForbidden
	case code == "23503", code == "23505":
		return http.StatusConflict
	case code == "25006":
		return http.StatusMethodNotAllowed
	case code == "21000":
		if strings.HasSuffix(msg, "requires a WHERE clause") {
			return http.StatusBadRequest
		}
		return http.StatusInternalServerError
	case code == "22023":
		if strings.Contains(msg, "role") && strings.Contains(msg, "does not exist") {
			return http.StatusUnauthorized
		}
		return http.StatusBadRequest
	case strings.HasPrefix(code, "25"), strings.HasPrefix(code, "2D"),
		strings.HasPrefix(code, "38"), strings.HasPrefix(code, "39"),
		strings.HasPrefix(code, "3B"), strings.HasPrefix(code, "40"):
		return http.StatusInternalServerError
	case strings.HasPrefix(code, "28"):
		return http.StatusForbidden
	case code == "53400":
		return http.StatusInternalServerError
	case strings.HasPrefix(code, "53"):
		return http.StatusServiceUnavailable
	case strings.HasPrefix(code, "54"), strings.HasPrefix(code, "55"):
		return http.StatusInternalServerError
	case code == "57P01":
		return http.StatusServiceUnavailable
	case strings.HasPrefix(code, "57"), strings.HasPrefix(code, "58"),
		strings.HasPrefix(code, "F0"), strings.HasPrefix(code, "HV"):
		return http.StatusInternalServerError
	case code == "P0001":
		return http.StatusBadRequest
	case strings.HasPrefix(code, "P0"):
		return http.StatusInternalServerError
	case strings.HasPrefix(code, "XX"):
		return http.StatusInternalServerError
	case code == "42883":
		if strings.HasPrefix(msg, "function xmlagg(") {
			return http.StatusNotAcceptable
		}
		return http.StatusNotFound
	case code == "42P01":
		return http.StatusNotFound
	case code == "42P17":
		return http.StatusInternalServerError
	case code == "42501":
		if authed {
			return http.StatusForbidden
		}
		return http.StatusUnauthorized
	default:
		return http.StatusBadRequest
	}
}

func ptSQLError(pgErr *pgconn.PgError) error {
	if len(pgErr.Code) != 5 || !strings.HasPrefix(pgErr.Code, "PT") {
		return nil
	}
	status, err := strconv.Atoi(pgErr.Code[2:])
	if err != nil || status < 100 || status > 999 {
		status = http.StatusInternalServerError
	}
	return &postgrest.Error{
		Status:  status,
		Code:    pgErr.Code,
		Message: pgErr.Message,
		Details: nullIfEmpty(pgErr.Detail),
		Hint:    nullIfEmpty(pgErr.Hint),
	}
}

func pgRESTSQLError(pgErr *pgconn.PgError) error {
	if pgErr.Code != "PGRST" {
		return nil
	}
	var msg struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details any    `json:"details"`
		Hint    any    `json:"hint"`
	}
	if err := json.Unmarshal([]byte(pgErr.Message), &msg); err != nil || msg.Code == "" || msg.Message == "" {
		return pgrstRaiseParseError(
			"Invalid JSON value for MESSAGE: '"+pgErr.Message+"'",
			"MESSAGE must be a JSON object with obligatory keys: 'code', 'message' and optional keys: 'details', 'hint'.",
		)
	}
	if strings.TrimSpace(pgErr.Detail) == "" {
		return pgrstRaiseParseError(
			"DETAIL is missing in the RAISE statement",
			"DETAIL must be a JSON object with obligatory keys: 'status', 'headers' and optional key: 'status_text'.",
		)
	}
	var details struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal([]byte(pgErr.Detail), &details); err != nil || details.Status == 0 || details.Headers == nil {
		return pgrstRaiseParseError(
			"Invalid JSON value for DETAIL: '"+pgErr.Detail+"'",
			"DETAIL must be a JSON object with obligatory keys: 'status', 'headers' and optional key: 'status_text'.",
		)
	}
	headers := make([]postgrest.ResponseHeader, 0, len(details.Headers))
	for name, value := range details.Headers {
		headers = append(headers, postgrest.ResponseHeader{Name: name, Value: value})
	}
	sort.Slice(headers, func(i, j int) bool { return strings.ToLower(headers[i].Name) < strings.ToLower(headers[j].Name) })
	return &postgrest.Error{
		Status:  details.Status,
		Code:    msg.Code,
		Message: msg.Message,
		Details: msg.Details,
		Hint:    msg.Hint,
		Headers: headers,
	}
}

func pgrstRaiseParseError(details, hint string) error {
	return &postgrest.Error{
		Status:  http.StatusInternalServerError,
		Code:    "PGRST121",
		Message: `Could not parse JSON in the "RAISE SQLSTATE 'PGRST'" error`,
		Details: details,
		Hint:    hint,
	}
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func redactedHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for key, values := range h {
		lower := strings.ToLower(key)
		if lower == "cookie" {
			out[lower] = "[redacted]"
			continue
		}
		out[lower] = strings.Join(values, ",")
	}
	return out
}

func cookieMap(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, cookie := range r.Cookies() {
		out[cookie.Name] = cookie.Value
	}
	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func cloneQuery(q url.Values) url.Values {
	out := make(url.Values, len(q))
	for key, values := range q {
		out[key] = append([]string(nil), values...)
	}
	return out
}
