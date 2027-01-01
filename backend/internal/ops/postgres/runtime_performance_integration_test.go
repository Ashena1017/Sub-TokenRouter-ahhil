//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// runtime_performance_integration_test.go checks bounded runtime-history reads
// against an operator-supplied disposable PostgreSQL database. The fixture owns
// its connection pool and creates a temporary metrics table, so cleanup closes
// the session after all assertions and reports any close failure.

// TestRuntimeHistoryOfflinePostgres validates the migration and real bounded SQL query.
// It requires an explicitly named disposable database, creates only a temporary table,
// and measures one full history read without accessing production configuration or data.
func TestRuntimeHistoryOfflinePostgres(t *testing.T) {
	dsn := os.Getenv("TOKENROUTER_OFFLINE_PG_DSN")
	if dsn == "" {
		t.Skip("isolated offline database not configured")
	}
	require.Contains(t, dsn, "dbname=tokenrouter_perf_offline")
	require.Contains(t, dsn, "host=/tmp/tokenrouter-perf-")
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var name string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name))
	require.Equal(t, "tokenrouter_perf_offline", name)
	_, err = db.ExecContext(ctx, `CREATE TEMP TABLE ops_system_metrics (id bigserial PRIMARY KEY, created_at timestamptz NOT NULL, window_minutes int NOT NULL DEFAULT 1, platform text, group_id bigint)`)
	require.NoError(t, err)
	migration, err := os.ReadFile("../../../migrations/358_ops_runtime_metrics.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	point := &ops.RuntimePoint{At: start}
	zero := 0.0
	percentile := 12.0
	point.Values[0] = &zero
	point.Values[9] = &percentile
	_, err = db.ExecContext(ctx, "INSERT INTO ops_system_metrics(created_at,runtime_metrics) VALUES($1,$2)", start, runtimeArray(point))
	require.NoError(t, err)
	store := &Store{db: db}
	points, err := store.RuntimeHistory(ctx, start, start.Add(2*time.Minute), 60)
	require.NoError(t, err)
	require.Len(t, points, 2)
	require.Equal(t, 0.0, *points[0].Values[0])
	require.Nil(t, points[0].Values[1])
	require.Nil(t, points[1].Values[0])
	_, err = db.ExecContext(ctx, "TRUNCATE ops_system_metrics")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO ops_system_metrics(created_at,runtime_metrics) SELECT $1::timestamptz + i * interval '1 minute', ARRAY[1,2,3,4,5,6,7,8,9,10+(i%2),11+(i%2),12,13,14]::double precision[] FROM generate_series(0,43199) i`, start)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "CREATE INDEX ON ops_system_metrics(created_at)")
	require.NoError(t, err)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	began := time.Now()
	points, err = store.RuntimeHistory(ctx, start, start.Add(30*24*time.Hour), 1860)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.LessOrEqual(t, len(points), 1440)
	for _, p := range points {
		require.Equal(t, 11.0, *p.Values[9])
		require.Equal(t, 12.0, *p.Values[10])
	}
	t.Logf("history_points=%d query_elapsed=%s allocated_bytes=%d", len(points), time.Since(began), after.TotalAlloc-before.TotalAlloc)
	require.LessOrEqual(t, after.TotalAlloc-before.TotalAlloc, uint64(3<<20))
	queryCtx, stop := context.WithCancel(ctx)
	stop()
	_, err = store.RuntimeHistory(queryCtx, start, start.Add(time.Hour), 60)
	require.Error(t, err)
	_, err = store.RuntimeHistory(ctx, start, start.Add(31*24*time.Hour), 3600)
	require.Error(t, err)
	cleanup := &CleanupStore{db: db}
	require.NoError(t, cleanup.ClearRuntimeMetrics(ctx, start.Add(time.Hour), 1000, time.Millisecond))
	var expired, retained int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FILTER (WHERE runtime_metrics IS NULL), count(*) FILTER (WHERE runtime_metrics IS NOT NULL) FROM ops_system_metrics").Scan(&expired, &retained))
	require.Equal(t, 60, expired)
	require.Equal(t, 43140, retained)
	require.NotContains(t, strings.ToLower(string(migration)), "drop")
}
