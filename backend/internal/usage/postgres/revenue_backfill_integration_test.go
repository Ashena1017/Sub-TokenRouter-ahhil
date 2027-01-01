//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpostgres "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// revenue_backfill_integration_test.go exercises committed repair batches on the
// package's disposable PostgreSQL fixture. Synthetic purchases and old usage
// observations verify fixed bounds, atomic cursor progress, pause, and publication.

// revenueFixture identifies synthetic accounts and the independent fixed repair window.
type revenueFixture struct {
	worker   *RevenueBackfill // isolated fixture job
	user     int64            // synthetic billing user
	key      int64            // synthetic request key
	upstream int64            // synthetic execution provider
	start    time.Time        // inclusive repair endpoint
	end      time.Time        // exclusive repair endpoint
}

// TestRevenueBackfillPreparationPreservesProgress reapplies the bounded schema SQL.
// An existing paused job retains its fixed window and committed cursor, so
// repeated preparation cannot silently broaden or restart historical repairs.
func TestRevenueBackfillPreparationPreservesProgress(t *testing.T) {
	fixture := newRevenueFixture(t)
	require.NoError(t, fixture.worker.step(t.Context()))
	require.NoError(t, fixture.worker.SetPaused(t.Context(), true))
	before, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	raw, err := migrations.FS.ReadFile("368_deferred_usage_revenue.sql")
	require.NoError(t, err)
	tx, err := integrationDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(t.Context(), string(raw))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	after, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, before, after)
	var retired int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM schema_migrations WHERE filename IN ('365_credit_pack_usage_revenue.sql','366_provider_multiplier_precision.sql','367_usage_balance_revenue.sql')").Scan(&retired))
	require.Zero(t, retired)
}

// newRevenueFixture resets only the package's disposable aggregation tables.
// Call sequentially within the integration suite. User cleanup belongs to the
// shared fixture helper, while each scenario installs its own deterministic window.
func newRevenueFixture(t *testing.T) *revenueFixture {
	t.Helper()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &identity.User{Balance: 500})
	key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: user.ID})
	upstream := mustCreateProvider(t, client, &provider.Record{Name: uuid.NewString()})
	start := time.Date(2026, 12, 28, 10, 15, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	_, err := integrationDB.ExecContext(t.Context(), "TRUNCATE usage_revenue_backfill_hourly,usage_analytics_hourly,usage_analytics_daily,usage_dashboard_hourly,usage_dashboard_daily")
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), `UPDATE usage_revenue_backfill SET start_at=$1,end_at=$2,phase='purchases',paused=false,
 cursor_at=$1,cursor_id=0,publish_at=date_trunc('hour',$1::timestamptz),processed=0,last_error='' WHERE id=1`, start, end)
	require.NoError(t, err)
	return &revenueFixture{worker: NewRevenueBackfill(integrationDB), user: user.ID, key: key.ID, upstream: upstream.ID, start: start, end: end}
}

// insertLegacyUsage creates one old observation with unapplied revenue normalization.
// Insert paths still exercise current constraints; an explicit analytical UPDATE
// models the historical fee that predates the insert normalization trigger.
func (f *revenueFixture) insertLegacyUsage(t *testing.T, at time.Time) int64 {
	t.Helper()
	var id int64
	err := integrationDB.QueryRowContext(t.Context(), `INSERT INTO usage_logs
 (user_id,billing_user_id,api_key_id,provider_id,request_id,model,actual_cost,total_cost,
 provider_stats_cost,provider_rate_multiplier,billing_allocations,created_at)
 VALUES($1,$1,$2,$3,$4,'repair-model',3,2,2,1,
 '[{"type":"balance","amount_usd":1},{"type":"credit_pack","amount_usd":2}]',$5) RETURNING id`,
		f.user, f.key, f.upstream, uuid.NewString(), at).Scan(&id)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), "UPDATE usage_logs SET actual_cost=3 WHERE id=$1", id)
	require.NoError(t, err)
	return id
}

// finish advances the independent job until done under a bounded iteration count.
// Each call uses the worker's real transactional batch code; an error remains a
// test failure rather than being hidden by a retry loop or cursor reset.
func (f *revenueFixture) finish(t *testing.T) {
	t.Helper()
	for range 60 {
		state, err := f.worker.Status(t.Context())
		require.NoError(t, err)
		if state.Phase == "done" {
			return
		}
		require.NoError(t, f.worker.step(t.Context()))
	}
	t.Fatal("repair did not finish within its bounded fixture window")
}

// TestRevenueBackfillWindowPauseAndIdempotency repairs old mixed-funded requests.
// Exact endpoints, pause and resume, repeated completion, provider expenses,
// and the untouched financial balance are asserted against committed database rows.
func TestRevenueBackfillWindowPauseAndIdempotency(t *testing.T) {
	fixture := newRevenueFixture(t)
	before := fixture.insertLegacyUsage(t, fixture.start.Add(-time.Minute))
	inside := fixture.insertLegacyUsage(t, fixture.start)
	after := fixture.insertLegacyUsage(t, fixture.end)
	require.NoError(t, fixture.worker.SetPaused(t.Context(), true))
	state, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.NoError(t, fixture.worker.step(t.Context()))
	paused, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, state.CursorID, paused.CursorID)
	require.Equal(t, state.Processed, paused.Processed)
	require.NoError(t, fixture.worker.SetPaused(t.Context(), false))
	fixture.finish(t)
	for id, want := range map[int64]float64{before: 3, inside: 1, after: 3} {
		var actual, cost float64
		require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT actual_cost,provider_stats_cost FROM usage_logs WHERE id=$1", id).Scan(&actual, &cost))
		require.Equal(t, want, actual)
		require.Equal(t, 2.0, cost)
	}
	var wallet, cost, balance float64
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT SUM(balance_cost),SUM(provider_cost) FROM usage_analytics_hourly WHERE user_id=$1", fixture.user).Scan(&wallet, &cost))
	require.Equal(t, 3.0, wallet)
	require.Equal(t, 6.0, cost)
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT balance FROM users WHERE id=$1", fixture.user).Scan(&balance))
	require.Equal(t, 500.0, balance)
	done, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.NoError(t, fixture.worker.step(t.Context()))
	repeated, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, done, repeated)
	require.Equal(t, fixture.start, repeated.StartAt)
	require.Equal(t, fixture.end, repeated.EndAt)
}

// TestRevenueBackfillBatchRollbackAndResume fails a batch behind a held row lock.
// The failed transaction must leave cursor and staging unchanged, and releasing
// the fixture lock must permit exactly the same rows to complete once.
func TestRevenueBackfillBatchRollbackAndResume(t *testing.T) {
	fixture := newRevenueFixture(t)
	id := fixture.insertLegacyUsage(t, fixture.start.Add(time.Hour))
	require.NoError(t, fixture.worker.step(t.Context()))
	before, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	tx, err := integrationDB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(t.Context(), "SELECT id FROM usage_logs WHERE id=$1 FOR UPDATE", id)
	require.NoError(t, err)
	require.Error(t, fixture.worker.step(t.Context()))
	after, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, before, after)
	var staged int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM usage_revenue_backfill_hourly").Scan(&staged))
	require.Zero(t, staged)
	require.NoError(t, tx.Rollback())
	fixture.finish(t)
}

// TestRevenueBackfillBatchesHighDensityHour splits more than one thousand source rows.
// Reconstructing the worker after the first batch must retain its committed
// cursor and publish the complete hour only after all remaining rows are accumulated.
func TestRevenueBackfillBatchesHighDensityHour(t *testing.T) {
	fixture := newRevenueFixture(t)
	_, err := integrationDB.ExecContext(t.Context(), `INSERT INTO usage_logs
 (user_id,billing_user_id,api_key_id,provider_id,request_id,model,actual_cost,total_cost,created_at)
 SELECT $1,$1,$2,$3,'batch-'||($1::bigint)::text||'-'||n,'dense-model',1,0.5,$4::timestamptz
 FROM generate_series(1,2101) n`, fixture.user, fixture.key, fixture.upstream, fixture.start.Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, fixture.worker.step(t.Context()))
	require.NoError(t, fixture.worker.step(t.Context()))
	first, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1000, first.Processed)
	var published int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM usage_analytics_hourly").Scan(&published))
	require.Zero(t, published)
	fixture.worker = NewRevenueBackfill(integrationDB)
	fixture.finish(t)
	var requests int64
	var cash float64
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT SUM(total_requests),SUM(balance_cost) FROM usage_analytics_hourly WHERE user_id=$1", fixture.user).Scan(&requests, &cash))
	require.EqualValues(t, 2101, requests)
	require.Equal(t, 2101.0, cash)
}

// TestRevenueBackfillPurchaseAndMismatch adds a missing historical paid-purchase event.
// Repeating its batch must preserve one event and the charged wallet. Conflicting
// archived aggregate evidence must abort publication without advancing its cursor.
func TestRevenueBackfillPurchaseAndMismatch(t *testing.T) {
	fixture := newRevenueFixture(t)
	at := fixture.start.Add(time.Hour)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return at })
	packs := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, calendar)}
	plan, err := packs.Save(t.Context(), billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: "repair purchase", Price: 100, Total: 500}, ValidityDays: 30, Enabled: true})
	require.NoError(t, err)
	id, err := packs.Purchase(t.Context(), fixture.user, billing.CreditPackPurchase{PlanID: plan, Revision: 1, PurchaseID: uuid.NewString()})
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), "DELETE FROM usage_logs WHERE request_source='credit_pack_purchase' AND user_id=$1", fixture.user)
	require.NoError(t, err)
	require.NoError(t, fixture.worker.step(t.Context()))
	var count int
	var cost, cash float64
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT COUNT(*),SUM(actual_cost),SUM(provider_stats_cost) FROM usage_logs WHERE request_id='credit-pack-purchase:'||$1::text", id).Scan(&count, &cash, &cost))
	require.Equal(t, 1, count)
	require.Equal(t, 100.0, cash)
	require.Zero(t, cost)
	var wallet float64
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT balance FROM users WHERE id=$1", fixture.user).Scan(&wallet))
	require.Equal(t, 400.0, wallet)
	fixture.insertLegacyUsage(t, at)
	for range 3 {
		require.NoError(t, fixture.worker.step(t.Context()))
	}
	_, err = integrationDB.ExecContext(t.Context(), `INSERT INTO usage_analytics_hourly
 SELECT * FROM usage_revenue_backfill_hourly WHERE request_source='user';
 UPDATE usage_analytics_hourly SET total_requests=999,balance_cost=NULL WHERE request_source='user'`)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), "UPDATE usage_revenue_backfill SET publish_at=$1 WHERE id=1", at.Truncate(time.Hour))
	require.NoError(t, err)
	before, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.ErrorContains(t, fixture.worker.step(t.Context()), "aggregate evidence changed")
	after, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, before, after)
	var unknown sql.NullFloat64
	require.NoError(t, integrationDB.QueryRowContext(context.Background(), "SELECT balance_cost FROM usage_analytics_hourly WHERE request_source='user'").Scan(&unknown))
	require.False(t, unknown.Valid)
}

// TestRevenueBackfillMissingGroupPreservesPublishedHistory removes one source dimension.
// A retained aggregate with no matching raw evidence must stop publication and
// retain its existing amount instead of accepting the surviving partial hour.
func TestRevenueBackfillMissingGroupPreservesPublishedHistory(t *testing.T) {
	fixture := newRevenueFixture(t)
	at := fixture.start.Add(time.Hour)
	fixture.insertLegacyUsage(t, at)
	for range 3 {
		require.NoError(t, fixture.worker.step(t.Context()))
	}
	_, err := integrationDB.ExecContext(t.Context(), `INSERT INTO usage_analytics_hourly SELECT * FROM usage_revenue_backfill_hourly;
 UPDATE usage_analytics_hourly SET requested_model='retained-deleted-group',actual_cost=73,balance_cost=NULL`)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), "UPDATE usage_revenue_backfill SET publish_at=$1 WHERE id=1", at.Truncate(time.Hour))
	require.NoError(t, err)
	before, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.ErrorContains(t, fixture.worker.step(t.Context()), "aggregate evidence missing")
	after, err := fixture.worker.Status(t.Context())
	require.NoError(t, err)
	require.Equal(t, before, after)
	var amount float64
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT actual_cost FROM usage_analytics_hourly WHERE requested_model='retained-deleted-group'").Scan(&amount))
	require.Equal(t, 73.0, amount)
}
