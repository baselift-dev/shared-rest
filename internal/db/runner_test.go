package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/verdent/shared-rest/internal/config"
	"github.com/verdent/shared-rest/internal/multiproject"
)

func TestConfigurePoolDisablesPreparedStatementCaches(t *testing.T) {
	poolCfg, err := pgxpool.ParseConfig("postgres://user:pass@example.com:5432/tenant_demo")
	if err != nil {
		t.Fatal(err)
	}
	ConfigurePool(poolCfg, config.Config{
		PoolMaxConns:    3,
		PoolMaxIdle:     time.Minute,
		PoolMaxLifetime: 10 * time.Minute,
	})
	if poolCfg.MaxConns != 3 || poolCfg.MinConns != 0 {
		t.Fatalf("pool sizing not applied: max=%d min=%d", poolCfg.MaxConns, poolCfg.MinConns)
	}
	if poolCfg.ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec {
		t.Fatalf("query mode = %v", poolCfg.ConnConfig.DefaultQueryExecMode)
	}
	if poolCfg.ConnConfig.StatementCacheCapacity != 0 || poolCfg.ConnConfig.DescriptionCacheCapacity != 0 {
		t.Fatalf("statement caches should be disabled: stmt=%d desc=%d",
			poolCfg.ConnConfig.StatementCacheCapacity,
			poolCfg.ConnConfig.DescriptionCacheCapacity)
	}
}

func TestSessionSettingsSetRoleLastInOneStatement(t *testing.T) {
	session := Session{Role: "anon", Method: "GET", Path: "/tasks", HeadersJSON: "{}", CookiesJSON: "{}"}
	sql, args := sessionSettingsSQL(session, `{"role":"anon"}`, "demo", "public", nil)
	if !strings.HasSuffix(sql, "set_config('search_path', $8, true),\n  set_config('role', $9, true)") || len(args) != 9 || args[8] != "anon" {
		t.Fatalf("sql = %s args = %#v", sql, args)
	}

	session.Timezone = "UTC"
	sql, args = sessionSettingsSQL(session, `{"role":"anon"}`, "demo", "public", map[string]string{"b": "2", "a": "1"})
	want := "set_config('search_path', $8, true),\n  set_config($9, $10, true),\n  set_config($11, $12, true),\n  set_config('timezone', $13, true),\n  set_config('role', $14, true)"
	if !strings.HasSuffix(sql, want) {
		t.Fatalf("sql = %s", sql)
	}
	wantArgs := []any{"app.settings.a", "1", "app.settings.b", "2", "UTC", "anon"}
	for i, want := range wantArgs {
		if args[8+i] != want {
			t.Fatalf("args = %#v", args)
		}
	}
}

func TestTenantPoolsReplacesPoolWhenProjectDSNChanges(t *testing.T) {
	pools := NewTenantPools(config.Config{
		PoolMaxConns:    1,
		PoolMaxEntries:  10,
		PoolMaxWaiters:  1,
		PoolMaxIdle:     time.Hour,
		PoolMaxLifetime: time.Hour,
	})
	defer pools.Close()
	ctx := context.Background()
	project := multiproject.Project{
		Ref: "demo",
		DSN: "postgres://user:pass@127.0.0.1:1/tenant_demo?sslmode=disable",
	}
	first, err := pools.Get(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	again, err := pools.Get(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if again.Pool() != first.Pool() {
		t.Fatal("same project DSN should reuse the existing pool")
	}
	again.Release()

	project.DSN = "postgres://user:pass@127.0.0.1:1/tenant_demo_v2?sslmode=disable"
	second, err := pools.Get(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if second.Pool() == first.Pool() {
		t.Fatal("changed project DSN should replace the cached pool")
	}
	second.Release()
	first.Release()
	if pools.Size() != 1 {
		t.Fatalf("pool count = %d", pools.Size())
	}
}

func TestTenantPoolsDoNotEvictActiveLeases(t *testing.T) {
	pools := NewTenantPools(config.Config{
		PoolMaxConns:    1,
		PoolMaxEntries:  2,
		PoolMaxIdle:     time.Hour,
		PoolMaxLifetime: time.Hour,
	})
	defer pools.Close()
	ctx := context.Background()

	leases := make([]*PoolLease, 0, 3)
	for _, ref := range []string{"one", "two", "three"} {
		lease, err := pools.Get(ctx, multiproject.Project{
			Ref: ref,
			DSN: "postgres://user:pass@127.0.0.1:1/tenant_" + ref + "?sslmode=disable",
		})
		if err != nil {
			t.Fatal(err)
		}
		if lease.Pool() == nil {
			t.Fatalf("lease for %s has no pool", ref)
		}
		leases = append(leases, lease)
	}
	if got := pools.Size(); got != 3 {
		t.Fatalf("all-active pools should temporarily exceed cap: got %d want 3", got)
	}

	leases[0].Release()
	if got := pools.Size(); got != 2 {
		t.Fatalf("pool count should converge after release: got %d want 2", got)
	}
	leases[1].Release()
	leases[2].Release()
}

func TestTenantPoolWaiterLimitRejectsWithoutClosingActiveLeases(t *testing.T) {
	pools := NewTenantPools(config.Config{
		PoolMaxConns:    1,
		PoolMaxWaiters:  1,
		PoolMaxEntries:  1,
		PoolMaxIdle:     time.Hour,
		PoolMaxLifetime: time.Hour,
	})
	defer pools.Close()
	project := multiproject.Project{Ref: "demo", DSN: "postgres://user:pass@127.0.0.1:1/demo?sslmode=disable"}
	first, err := pools.Get(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second, err := pools.Get(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	if _, err := pools.Get(context.Background(), project); err == nil {
		t.Fatal("expected the third lease to be rejected")
	} else {
		var unavailable *AvailabilityError
		if !errors.As(err, &unavailable) || unavailable.Code != "PGRST_GO_POOL_QUEUE_FULL" {
			t.Fatalf("queue error = %#v", err)
		}
	}
}

func TestTransientReadErrorClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "connection exception", err: &pgconn.PgError{Code: "08006"}, want: true},
		{name: "serialization", err: &pgconn.PgError{Code: "40001"}, want: true},
		{name: "admin shutdown", err: &pgconn.PgError{Code: "57P01"}, want: true},
		{name: "unknown database", err: &pgconn.PgError{Code: "3D000"}, want: false},
		{name: "undefined table", err: &pgconn.PgError{Code: "42P01"}, want: false},
		{name: "permission", err: &pgconn.PgError{Code: "42501"}, want: false},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
		{name: "overload", err: &AvailabilityError{Code: "PGRST_GO_POOL_TIMEOUT", Message: "timeout"}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTransientReadError(tc.err); got != tc.want {
				t.Fatalf("isTransientReadError(%v) = %v want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestRetryBudgetAndCircuitBreakerAreBounded(t *testing.T) {
	runner := NewRunner(config.Config{
		PoolMaxConns:             1,
		ReadRetryBudgetPerSec:    2,
		ReadRetryCircuitFailures: 2,
		ReadRetryCircuitOpen:     time.Minute,
	})
	defer runner.Close()
	if !runner.takeRetryBudget() || !runner.takeRetryBudget() || runner.takeRetryBudget() {
		t.Fatal("retry budget did not enforce its per-second cap")
	}
	runner.recordReadFailure("demo")
	if err := runner.checkReadCircuit("demo"); err != nil {
		t.Fatalf("circuit opened before threshold: %v", err)
	}
	runner.recordReadFailure("demo")
	err := runner.checkReadCircuit("demo")
	var unavailable *AvailabilityError
	if !errors.As(err, &unavailable) || unavailable.Code != "PGRST_GO_DB_CIRCUIT_OPEN" {
		t.Fatalf("open circuit error = %#v", err)
	}
	runner.recordReadSuccess("demo")
	if err := runner.checkReadCircuit("demo"); err != nil {
		t.Fatalf("successful request should close circuit: %v", err)
	}
}

func TestLocalSearchPathUsesRequestSchemaThenExtraPath(t *testing.T) {
	got := localSearchPath(
		[]string{"api", "public", "api"},
		[]string{"extensions", "public", "MixedCase"},
	)
	want := `"api", "public", "extensions", "MixedCase"`
	if got != want {
		t.Fatalf("search path = %q want %q", got, want)
	}
}

func TestPGXIsolationLevel(t *testing.T) {
	cases := []struct {
		raw  string
		want pgx.TxIsoLevel
		ok   bool
	}{
		{"", "", false},
		{"serializable", pgx.Serializable, true},
		{"repeatable_read", pgx.RepeatableRead, true},
		{"repeatable read", pgx.RepeatableRead, true},
		{"read_committed", pgx.ReadCommitted, true},
		{"read uncommitted", pgx.ReadUncommitted, true},
		{"unsupported", "", false},
	}
	for _, tc := range cases {
		got, ok := pgxIsolationLevel(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("pgxIsolationLevel(%q) = %q,%v want %q,%v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}
