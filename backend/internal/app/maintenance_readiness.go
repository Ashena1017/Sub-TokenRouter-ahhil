package app

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/infra/upgrade"
	usagepostgres "github.com/TokenFlux/TokenRouter/internal/usage/postgres"
)

// maintenance_readiness.go connects managed updates with application dependencies
// and the revenue repair worker. The private readiness route becomes reachable
// after application initialization and lifecycle startup, and checks storage plus
// the billing functions required by this build before returning its identity.
//
// A per-process capability prevents public callers from using this operational
// endpoint. The background worker uses the application's SQL pool and is drained
// before that pool closes. Its initial delay and persistent batch cursor keep
// historical work separate from readiness and allow a stopped process to resume
// the same fixed repair window after the next successful startup.

// installManagedMaintenance attaches private readiness and a lifecycle-owned repair worker.
// Call once while assembling the server, before lifecycle registration closes.
// Initialization errors remain visible through startup; later repair errors pause
// the independent job and do not remove serving readiness.
// The private endpoint validates storage, authentication availability, and the
// billing schema before exposing this process's build identity. Its worker owns
// a separate cancellation context and completion channel, allowing shutdown to
// await an in-flight repair before closing the borrowed SQL pool. Registering
// the handler itself does not start either the listener or the worker.
func installManagedMaintenance(server *http.Server, manager *lifecycle.Manager, db *sql.DB, cache *redis.Client) {
	next := server.Handler
	token := os.Getenv("TOKENROUTER_READY_TOKEN")
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__tokenrouter/ready" {
			next.ServeHTTP(w, r)
			return
		}
		if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(r.Header.Get("X-Update-Token"))) != 1 {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := cache.Ping(ctx).Err(); err != nil {
			http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
			return
		}
		var ready bool
		err := db.QueryRowContext(ctx, `SELECT
   EXISTS(SELECT 1 FROM schema_migrations WHERE filename='368_deferred_usage_revenue.sql')
   AND EXISTS(SELECT 1 FROM users WHERE role='admin' AND status='active')
   AND usage_balance_revenue(1,0,0,'[]'::jsonb,0::smallint)=1
   AND usage_credit_pack_revenue(1,'[{"type":"credit_pack","amount_usd":1}]'::jsonb)=0
   AND EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='credit_pack_purchase_usage_after_insert' AND tgenabled='O')
   AND EXISTS(SELECT 1 FROM pg_trigger WHERE tgname='usage_credit_pack_revenue_before_insert' AND tgenabled='O')`).Scan(&ready)
		if err != nil || !ready {
			http.Error(w, "billing or authentication dependencies unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(upgrade.Running)
	})
	worker := usagepostgres.NewRevenueBackfill(db)
	// Lifecycle startup owns cancel and done; shutdown waits for this worker
	// before the later database hook closes resources used by its active transaction.
	var cancel context.CancelFunc
	done := make(chan struct{})
	manager.Register(lifecycle.Hook{
		Name: "RevenueBackfill", StartOrder: 990, StopOrder: shutdownStageProducers,
		Start: func(context.Context) error {
			var workerCtx context.Context
			workerCtx, cancel = context.WithCancel(context.Background())
			go func() { defer close(done); worker.Run(workerCtx) }()
			return nil
		},
		Stop: func(ctx context.Context) error {
			if cancel == nil {
				return nil
			}
			cancel()
			select {
			case <-done:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
}
