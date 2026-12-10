package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/verdent/shared-rest/internal/config"
	"github.com/verdent/shared-rest/internal/multiproject"
)

type Row interface {
	Scan(dest ...any) error
}

type Rows interface {
	Close()
	Next() bool
	Scan(dest ...any) error
	Err() error
}

type Tx interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) Row
}

type Session struct {
	Role           string
	Authenticated  bool
	Claims         map[string]any
	ProjectRef     string
	Method         string
	Path           string
	HeadersJSON    string
	CookiesJSON    string
	Timezone       string
	IsolationLevel string
	Rollback       bool
}

type Runner interface {
	WithTx(ctx context.Context, project multiproject.Project, session Session, readOnly bool, fn func(context.Context, Tx) error) error
	WithSchemaTx(ctx context.Context, project multiproject.Project, fn func(context.Context, Tx) error) error
	Close()
	PoolCount() int
}

type AvailabilityError struct {
	Code       string
	Message    string
	RetryAfter time.Duration
	Cause      error
}

func (e *AvailabilityError) Error() string {
	if e == nil {
		return "database unavailable"
	}
	return e.Message
}

func (e *AvailabilityError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

type RunnerMetrics struct {
	CachedPools             int64
	ActivePoolLeases        int64
	PoolConnectionsTotal    int64
	PoolConnectionsAcquired int64
	PoolConnectionsIdle     int64
	PoolEvictionsTotal      uint64
	AcquireWaiting          int64
	AcquireTotal            uint64
	AcquireFailuresTotal    uint64
	AcquireTimeoutsTotal    uint64
	AcquireDurationSeconds  float64
	OverloadRejectionsTotal uint64
	ReadRetriesTotal        uint64
	RetrySuppressedTotal    uint64
	CircuitRejectionsTotal  uint64
}

type runnerMetrics struct {
	acquireWaiting       atomic.Int64
	acquireTotal         atomic.Uint64
	acquireFailures      atomic.Uint64
	acquireTimeouts      atomic.Uint64
	acquireDurationNanos atomic.Uint64
	overloadRejections   atomic.Uint64
	readRetries          atomic.Uint64
	retrySuppressed      atomic.Uint64
	circuitRejections    atomic.Uint64
}

type retryCircuit struct {
	failures  int
	openUntil time.Time
}

type PGXRunner struct {
	cfg         config.Config
	pools       *TenantPools
	metrics     runnerMetrics
	globalSlots chan struct{}
	retryMu     sync.Mutex
	retryWindow time.Time
	retryUsed   int
	circuits    map[string]retryCircuit
}

func NewRunner(cfg config.Config) *PGXRunner {
	r := &PGXRunner{cfg: cfg, circuits: make(map[string]retryCircuit)}
	if cfg.DBMaxInFlight > 0 {
		r.globalSlots = make(chan struct{}, cfg.DBMaxInFlight)
	}
	r.pools = NewTenantPools(cfg)
	return r
}

func (r *PGXRunner) WithTx(ctx context.Context, project multiproject.Project, session Session, readOnly bool, fn func(context.Context, Tx) error) error {
	if readOnly {
		if err := r.checkReadCircuit(project.Ref); err != nil {
			return err
		}
	}
	attempts := 1
	if readOnly && r.cfg.ReadRetryAttempts > 0 {
		attempts += r.cfg.ReadRetryAttempts
	}
	for attempt := 0; attempt < attempts; attempt++ {
		err := r.withTxOnce(ctx, project, session, readOnly, fn)
		if err == nil {
			if readOnly {
				r.recordReadSuccess(project.Ref)
			}
			return nil
		}
		if !readOnly {
			return err
		}
		if !isTransientReadError(err) {
			r.recordReadSuccess(project.Ref)
			return err
		}
		r.recordReadFailure(project.Ref)
		if attempt == attempts-1 {
			return err
		}
		if !r.takeRetryBudget() {
			r.metrics.retrySuppressed.Add(1)
			return err
		}
		r.metrics.readRetries.Add(1)
		if shouldResetPool(err) {
			r.pools.Reset(project.Ref)
		}
		if !sleepCtx(ctx, r.retryDelay(attempt)) {
			return ctx.Err()
		}
	}
	return nil
}

func (r *PGXRunner) withTxOnce(ctx context.Context, project multiproject.Project, session Session, readOnly bool, fn func(context.Context, Tx) error) error {
	conn, release, err := r.acquireConnection(ctx, project)
	if err != nil {
		return err
	}
	defer release()

	mode := pgx.ReadWrite
	if readOnly {
		mode = pgx.ReadOnly
	}
	options := pgx.TxOptions{AccessMode: mode}
	if iso, ok := pgxIsolationLevel(session.IsolationLevel); ok {
		options.IsoLevel = iso
	}
	tx, err := conn.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	ended := false
	defer func() {
		if !ended {
			_ = tx.Rollback(ctx)
		}
	}()

	if err := r.applySession(ctx, tx, project, session); err != nil {
		return err
	}
	if err := fn(ctx, txAdapter{Tx: tx}); err != nil {
		return err
	}
	if session.Rollback {
		if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
			return err
		}
		if err := tx.Rollback(ctx); err != nil {
			return err
		}
		ended = true
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	ended = true
	return nil
}

func (r *PGXRunner) WithSchemaTx(ctx context.Context, project multiproject.Project, fn func(context.Context, Tx) error) error {
	conn, release, err := r.acquireConnection(ctx, project)
	if err != nil {
		return err
	}
	defer release()

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	ended := false
	defer func() {
		if !ended {
			_ = tx.Rollback(ctx)
		}
	}()
	if err := fn(ctx, txAdapter{Tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	ended = true
	return nil
}

func (r *PGXRunner) acquireConnection(ctx context.Context, project multiproject.Project) (*pgxpool.Conn, func(), error) {
	started := time.Now()
	r.metrics.acquireWaiting.Add(1)
	defer func() {
		r.metrics.acquireWaiting.Add(-1)
		r.metrics.acquireTotal.Add(1)
		r.metrics.acquireDurationNanos.Add(uint64(time.Since(started)))
	}()

	acquireCtx := ctx
	cancel := func() {}
	if r.cfg.PoolAcquireTimeout > 0 {
		acquireCtx, cancel = context.WithTimeout(ctx, r.cfg.PoolAcquireTimeout)
	}
	defer cancel()

	globalAcquired := false
	if r.globalSlots != nil {
		select {
		case r.globalSlots <- struct{}{}:
			globalAcquired = true
		case <-acquireCtx.Done():
			return nil, nil, r.acquireError(ctx, acquireCtx, "global database concurrency limit reached")
		}
	}
	releaseGlobal := func() {
		if globalAcquired {
			<-r.globalSlots
		}
	}

	lease, err := r.pools.Get(acquireCtx, project)
	if err != nil {
		releaseGlobal()
		r.recordAcquireError(err)
		return nil, nil, err
	}
	conn, err := lease.Pool().Acquire(acquireCtx)
	if err != nil {
		lease.Release()
		releaseGlobal()
		if errors.Is(acquireCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			err = r.acquireError(ctx, acquireCtx, "tenant database pool acquire timed out")
		} else {
			r.recordAcquireError(err)
		}
		return nil, nil, err
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			conn.Release()
			lease.Release()
			releaseGlobal()
		})
	}
	return conn, release, nil
}

func (r *PGXRunner) acquireError(parent, acquireCtx context.Context, message string) error {
	r.metrics.acquireFailures.Add(1)
	if errors.Is(acquireCtx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
		r.metrics.acquireTimeouts.Add(1)
		r.metrics.overloadRejections.Add(1)
		return &AvailabilityError{
			Code:       "PGRST_GO_POOL_TIMEOUT",
			Message:    message,
			RetryAfter: time.Second,
			Cause:      context.DeadlineExceeded,
		}
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	return acquireCtx.Err()
}

func (r *PGXRunner) recordAcquireError(err error) {
	r.metrics.acquireFailures.Add(1)
	var unavailable *AvailabilityError
	if errors.As(err, &unavailable) {
		r.metrics.overloadRejections.Add(1)
	}
}

func (r *PGXRunner) checkReadCircuit(ref string) error {
	if r.cfg.ReadRetryCircuitFailures <= 0 || r.cfg.ReadRetryCircuitOpen <= 0 {
		return nil
	}
	now := time.Now()
	r.retryMu.Lock()
	state, ok := r.circuits[ref]
	if ok && !state.openUntil.IsZero() && !now.Before(state.openUntil) {
		delete(r.circuits, ref)
		ok = false
	}
	r.retryMu.Unlock()
	if !ok || state.openUntil.IsZero() {
		return nil
	}
	r.metrics.circuitRejections.Add(1)
	return &AvailabilityError{
		Code:       "PGRST_GO_DB_CIRCUIT_OPEN",
		Message:    "tenant database circuit is open",
		RetryAfter: time.Until(state.openUntil),
	}
}

func (r *PGXRunner) recordReadSuccess(ref string) {
	r.retryMu.Lock()
	delete(r.circuits, ref)
	r.retryMu.Unlock()
}

func (r *PGXRunner) recordReadFailure(ref string) {
	if r.cfg.ReadRetryCircuitFailures <= 0 || r.cfg.ReadRetryCircuitOpen <= 0 {
		return
	}
	r.retryMu.Lock()
	state := r.circuits[ref]
	state.failures++
	if state.failures >= r.cfg.ReadRetryCircuitFailures {
		state.openUntil = time.Now().Add(r.cfg.ReadRetryCircuitOpen)
	}
	r.circuits[ref] = state
	r.retryMu.Unlock()
}

func (r *PGXRunner) takeRetryBudget() bool {
	if r.cfg.ReadRetryBudgetPerSec <= 0 {
		return false
	}
	now := time.Now()
	r.retryMu.Lock()
	defer r.retryMu.Unlock()
	if r.retryWindow.IsZero() || now.Sub(r.retryWindow) >= time.Second {
		r.retryWindow = now
		r.retryUsed = 0
	}
	if r.retryUsed >= r.cfg.ReadRetryBudgetPerSec {
		return false
	}
	r.retryUsed++
	return true
}

func (r *PGXRunner) retryDelay(attempt int) time.Duration {
	delay := r.cfg.ReadRetryBackoff
	for i := 0; i < attempt && i < 6; i++ {
		delay *= 2
	}
	if r.cfg.ReadRetryJitter > 0 {
		delay += time.Duration(time.Now().UnixNano() % (int64(r.cfg.ReadRetryJitter) + 1))
	}
	return delay
}

func isTransientReadError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var unavailable *AvailabilityError
	if errors.As(err, &unavailable) {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if strings.HasPrefix(pgErr.Code, "08") {
			return true
		}
		switch pgErr.Code {
		case "40001", "40P01", "57P01", "57P02", "57P03":
			return true
		default:
			return false
		}
	}
	if pgconn.SafeToRetry(err) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && (netErr.Timeout() || netErr.Temporary())
}

func shouldResetPool(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.HasPrefix(pgErr.Code, "08") || strings.HasPrefix(pgErr.Code, "57P0")
	}
	return pgconn.SafeToRetry(err)
}

func pgxIsolationLevel(raw string) (pgx.TxIsoLevel, bool) {
	switch strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "_", " ")) {
	case "":
		return "", false
	case "serializable":
		return pgx.Serializable, true
	case "repeatable read":
		return pgx.RepeatableRead, true
	case "read committed":
		return pgx.ReadCommitted, true
	case "read uncommitted":
		return pgx.ReadUncommitted, true
	default:
		return "", false
	}
}

func (r *PGXRunner) applySession(ctx context.Context, tx pgx.Tx, project multiproject.Project, session Session) error {
	claimsJSON, err := json.Marshal(session.Claims)
	if err != nil {
		return err
	}
	sql, args := sessionSettingsSQL(session, string(claimsJSON), project.Ref, localSearchPath(project.Schemas, r.cfg.DBExtraSearchPath), r.cfg.AppSettings)
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return err
	}
	if r.cfg.TenantGuardSQL != "" {
		if _, err := tx.Exec(ctx, r.cfg.TenantGuardSQL); err != nil {
			return err
		}
	}
	if r.cfg.PreRequestSQL != "" {
		if _, err := tx.Exec(ctx, r.cfg.PreRequestSQL); err != nil {
			return err
		}
	}
	return nil
}

// sessionSettingsSQL sets the request GUCs, app settings, timezone and finally
// the role in one statement, in that order, as PostgREST does with
// set_config('role', ...), instead of one round trip per setting.
func sessionSettingsSQL(session Session, claimsJSON, tenantID, searchPath string, appSettings map[string]string) (string, []any) {
	var b strings.Builder
	b.WriteString(`
select
  set_config('request.jwt.claims', $1, true),
  set_config('request.jwt.claim.role', $2, true),
  set_config('request.method', $3, true),
  set_config('request.path', $4, true),
  set_config('request.headers', $5, true),
  set_config('request.cookies', $6, true),
  set_config('app.settings.tenant_id', $7, true),
  set_config('search_path', $8, true)`)
	args := []any{claimsJSON, session.Role, session.Method, session.Path, session.HeadersJSON, session.CookiesJSON, tenantID, searchPath}
	keys := make([]string, 0, len(appSettings))
	for key := range appSettings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "app.settings."+key, appSettings[key])
		fmt.Fprintf(&b, ",\n  set_config($%d, $%d, true)", len(args)-1, len(args))
	}
	if session.Timezone != "" {
		args = append(args, session.Timezone)
		fmt.Fprintf(&b, ",\n  set_config('timezone', $%d, true)", len(args))
	}
	args = append(args, session.Role)
	fmt.Fprintf(&b, ",\n  set_config('role', $%d, true)", len(args))
	return b.String(), args
}

func localSearchPath(schemas, extra []string) string {
	seen := map[string]bool{}
	parts := make([]string, 0, len(schemas)+len(extra))
	for _, schema := range append(append([]string{}, schemas...), extra...) {
		if schema == "" || seen[schema] {
			continue
		}
		seen[schema] = true
		parts = append(parts, pgx.Identifier{schema}.Sanitize())
	}
	return strings.Join(parts, ", ")
}

func (r *PGXRunner) Close() {
	if r != nil && r.pools != nil {
		r.pools.Close()
	}
}

func (r *PGXRunner) PoolCount() int {
	if r == nil || r.pools == nil {
		return 0
	}
	return r.pools.Size()
}

func (r *PGXRunner) Metrics() RunnerMetrics {
	if r == nil || r.pools == nil {
		return RunnerMetrics{}
	}
	pools := r.pools.Stats()
	return RunnerMetrics{
		CachedPools:             pools.CachedPools,
		ActivePoolLeases:        pools.ActiveLeases,
		PoolConnectionsTotal:    pools.ConnectionsTotal,
		PoolConnectionsAcquired: pools.ConnectionsAcquired,
		PoolConnectionsIdle:     pools.ConnectionsIdle,
		PoolEvictionsTotal:      pools.EvictionsTotal,
		AcquireWaiting:          r.metrics.acquireWaiting.Load(),
		AcquireTotal:            r.metrics.acquireTotal.Load(),
		AcquireFailuresTotal:    r.metrics.acquireFailures.Load(),
		AcquireTimeoutsTotal:    r.metrics.acquireTimeouts.Load(),
		AcquireDurationSeconds:  float64(r.metrics.acquireDurationNanos.Load()) / float64(time.Second),
		OverloadRejectionsTotal: r.metrics.overloadRejections.Load(),
		ReadRetriesTotal:        r.metrics.readRetries.Load(),
		RetrySuppressedTotal:    r.metrics.retrySuppressed.Load(),
		CircuitRejectionsTotal:  r.metrics.circuitRejections.Load(),
	}
}

type txAdapter struct {
	pgx.Tx
}

func (t txAdapter) Query(ctx context.Context, sql string, args ...any) (Rows, error) {
	return t.Tx.Query(ctx, sql, args...)
}

func (t txAdapter) QueryRow(ctx context.Context, sql string, args ...any) Row {
	return t.Tx.QueryRow(ctx, sql, args...)
}

type TenantPoolEntry struct {
	pool     *pgxpool.Pool
	dsn      string
	lastUsed time.Time
	active   int
	retiring bool
}

type PoolLease struct {
	owner *TenantPools
	entry *TenantPoolEntry
	once  sync.Once
}

func (l *PoolLease) Pool() *pgxpool.Pool {
	if l == nil || l.entry == nil {
		return nil
	}
	return l.entry.pool
}

func (l *PoolLease) Release() {
	if l == nil || l.owner == nil || l.entry == nil {
		return
	}
	l.once.Do(func() {
		l.owner.release(l.entry)
	})
}

type TenantPools struct {
	mu        sync.Mutex
	cfg       config.Config
	entries   map[string]*TenantPoolEntry
	evictions atomic.Uint64
}

type TenantPoolStats struct {
	CachedPools         int64
	ActiveLeases        int64
	ConnectionsTotal    int64
	ConnectionsAcquired int64
	ConnectionsIdle     int64
	EvictionsTotal      uint64
}

func NewTenantPools(cfg config.Config) *TenantPools {
	return &TenantPools{cfg: cfg, entries: make(map[string]*TenantPoolEntry)}
}

func (p *TenantPools) Get(ctx context.Context, project multiproject.Project) (*PoolLease, error) {
	now := time.Now()
	var closeAfterUnlock []*pgxpool.Pool
	p.mu.Lock()
	if ent := p.entries[project.Ref]; ent != nil {
		if ent.dsn == project.DSN && !ent.retiring {
			if err := p.canLeaseLocked(ent); err != nil {
				p.mu.Unlock()
				return nil, err
			}
			ent.lastUsed = now
			ent.active++
			p.mu.Unlock()
			return &PoolLease{owner: p, entry: ent}, nil
		}
		closeAfterUnlock = append(closeAfterUnlock, p.retireLocked(project.Ref, ent)...)
	}
	closeAfterUnlock = append(closeAfterUnlock, p.evictLocked(now)...)
	p.mu.Unlock()
	closePools(closeAfterUnlock)
	closeAfterUnlock = nil

	poolCfg, err := pgxpool.ParseConfig(project.DSN)
	if err != nil {
		return nil, fmt.Errorf("parse project dsn: %w", err)
	}
	ConfigurePool(poolCfg, p.cfg)
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	if ent := p.entries[project.Ref]; ent != nil {
		if ent.dsn == project.DSN && !ent.retiring {
			if err := p.canLeaseLocked(ent); err != nil {
				p.mu.Unlock()
				closePool(pool)
				return nil, err
			}
			ent.lastUsed = now
			ent.active++
			p.mu.Unlock()
			closePool(pool)
			return &PoolLease{owner: p, entry: ent}, nil
		}
		closeAfterUnlock = append(closeAfterUnlock, p.retireLocked(project.Ref, ent)...)
	}
	ent := &TenantPoolEntry{pool: pool, dsn: project.DSN, lastUsed: now, active: 1}
	p.entries[project.Ref] = ent
	closeAfterUnlock = append(closeAfterUnlock, p.evictLocked(now)...)
	p.mu.Unlock()
	closePools(closeAfterUnlock)
	return &PoolLease{owner: p, entry: ent}, nil
}

func (p *TenantPools) canLeaseLocked(ent *TenantPoolEntry) error {
	limit := int(p.cfg.PoolMaxConns) + p.cfg.PoolMaxWaiters
	if limit > 0 && ent.active >= limit {
		return &AvailabilityError{
			Code:       "PGRST_GO_POOL_QUEUE_FULL",
			Message:    "tenant database pool queue is full",
			RetryAfter: time.Second,
		}
	}
	return nil
}

func closePool(pool *pgxpool.Pool) {
	if pool != nil {
		pool.Close()
	}
}

func closePools(pools []*pgxpool.Pool) {
	for _, pool := range pools {
		closePool(pool)
	}
}

func ConfigurePool(poolCfg *pgxpool.Config, cfg config.Config) {
	poolCfg.MaxConns = cfg.PoolMaxConns
	poolCfg.MinConns = 0
	poolCfg.MaxConnIdleTime = cfg.PoolMaxIdle
	poolCfg.MaxConnLifetime = cfg.PoolMaxLifetime
	// PgBouncer transaction pooling cannot safely retain named prepared
	// statements across logical client sessions.
	poolCfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	poolCfg.ConnConfig.StatementCacheCapacity = 0
	poolCfg.ConnConfig.DescriptionCacheCapacity = 0
}

func (p *TenantPools) Reset(ref string) {
	p.mu.Lock()
	ent := p.entries[ref]
	if ent == nil || ent.retiring || ent.pool == nil {
		p.mu.Unlock()
		return
	}
	ent.active++
	pool := ent.pool
	lease := &PoolLease{owner: p, entry: ent}
	p.mu.Unlock()
	pool.Reset()
	lease.Release()
}

func (p *TenantPools) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	var closeAfterUnlock []*pgxpool.Pool
	for ref, ent := range p.entries {
		closeAfterUnlock = append(closeAfterUnlock, p.retireLocked(ref, ent)...)
	}
	p.mu.Unlock()
	closePools(closeAfterUnlock)
}

func (p *TenantPools) Size() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

func (p *TenantPools) Stats() TenantPoolStats {
	if p == nil {
		return TenantPoolStats{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	stats := TenantPoolStats{
		CachedPools:    int64(len(p.entries)),
		EvictionsTotal: p.evictions.Load(),
	}
	for _, ent := range p.entries {
		if ent == nil {
			continue
		}
		stats.ActiveLeases += int64(ent.active)
		if ent.pool == nil {
			continue
		}
		poolStats := ent.pool.Stat()
		stats.ConnectionsTotal += int64(poolStats.TotalConns())
		stats.ConnectionsAcquired += int64(poolStats.AcquiredConns())
		stats.ConnectionsIdle += int64(poolStats.IdleConns())
	}
	return stats
}

func (p *TenantPools) release(ent *TenantPoolEntry) {
	now := time.Now()
	p.mu.Lock()
	if ent.active > 0 {
		ent.active--
	}
	ent.lastUsed = now
	var closeAfterUnlock []*pgxpool.Pool
	if ent.retiring {
		if ent.active == 0 && ent.pool != nil {
			closeAfterUnlock = append(closeAfterUnlock, ent.pool)
			ent.pool = nil
		}
	} else {
		closeAfterUnlock = append(closeAfterUnlock, p.evictLocked(now)...)
	}
	p.mu.Unlock()
	closePools(closeAfterUnlock)
}

func (p *TenantPools) retireLocked(ref string, ent *TenantPoolEntry) []*pgxpool.Pool {
	if ent == nil {
		delete(p.entries, ref)
		return nil
	}
	if current := p.entries[ref]; current == ent {
		delete(p.entries, ref)
	}
	ent.retiring = true
	if ent.active == 0 && ent.pool != nil {
		pool := ent.pool
		ent.pool = nil
		return []*pgxpool.Pool{pool}
	}
	return nil
}

func (p *TenantPools) evictLocked(now time.Time) []*pgxpool.Pool {
	var closeAfterUnlock []*pgxpool.Pool
	for ref, ent := range p.entries {
		if ent.active == 0 && p.cfg.PoolMaxIdle > 0 && now.Sub(ent.lastUsed) > p.cfg.PoolMaxIdle {
			closeAfterUnlock = append(closeAfterUnlock, p.retireLocked(ref, ent)...)
			p.evictions.Add(1)
		}
	}
	for p.cfg.PoolMaxEntries > 0 && len(p.entries) > p.cfg.PoolMaxEntries {
		var oldestRef string
		var oldest time.Time
		for ref, ent := range p.entries {
			if ent.active > 0 || ent.retiring {
				continue
			}
			if oldestRef == "" || ent.lastUsed.Before(oldest) {
				oldestRef = ref
				oldest = ent.lastUsed
			}
		}
		if oldestRef == "" {
			break
		}
		closeAfterUnlock = append(closeAfterUnlock, p.retireLocked(oldestRef, p.entries[oldestRef])...)
		p.evictions.Add(1)
	}
	return closeAfterUnlock
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
