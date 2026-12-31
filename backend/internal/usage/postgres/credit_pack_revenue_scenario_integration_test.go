//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpostgres "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// credit_pack_revenue_scenario_integration_test.go covers credit-pack issuance,
// usage_log_repo_insert.go, and both analytics aggregation paths. Purchases pass
// through the billing store, consumption passes through the usage repository,
// and reports compare live rows with rebuilt buckets for the same user.

// TestCreditPackRevenueReports exercises two paid grants, an idempotent retry,
// and mixed consumption with six-place provider rates. Purchase events add
// revenue but no model requests, and zero-rate observations add no provider cost.
func TestCreditPackRevenueReports(t *testing.T) {
	client := testEntClient(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	end := start.Add(24 * time.Hour)
	now := start.Add(time.Hour)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	user := mustCreateUser(t, client, &identity.User{Balance: 500})
	key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: user.ID})
	rate := 0.123456
	upstream := mustCreateProvider(t, client, &provider.Record{Name: uuid.NewString(), RateMultiplier: &rate})
	packs := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, calendar)}
	plan, err := packs.Save(ctx, billing.CreditPackPlan{
		CreditPackTerms: billing.CreditPackTerms{Name: "Revenue fixture", Price: 100, Total: 500},
		ValidityDays:    30, Enabled: true,
	})
	require.NoError(t, err)
	purchase := billing.CreditPackPurchase{PlanID: plan, Revision: 1, PurchaseID: uuid.NewString()}
	first, err := packs.Purchase(ctx, user.ID, purchase)
	require.NoError(t, err)
	retry, err := packs.Purchase(ctx, user.ID, purchase)
	require.NoError(t, err)
	require.Equal(t, first, retry)
	purchase.PurchaseID = uuid.NewString()
	second, err := packs.Purchase(ctx, user.ID, purchase)
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	var balance float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, user.ID).Scan(&balance))
	require.Equal(t, 300.0, balance)

	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	// Roll back analytical buckets before the shared fixture removes users. This
	// also releases scenario rows that deliberately bypass actual allowance debits.
	t.Cleanup(func() { _ = tx.Rollback() })
	repo := NewUsageLogRepositoryWithSQL(client, tx, calendar)
	t.Cleanup(repo.StopUsageBatchers)
	pack := billing.BillingAllocation{Type: billing.BillingAllocationTypeCreditPack, CreditPackID: first, AmountUSD: 3}
	for _, test := range []struct {
		name        string                      // consumption fixture identity
		allocations []billing.BillingAllocation // recorded committed funding
		charged     float64                     // total settled amount
		fee         float64                     // reported revenue amount
		multiplier  float64                     // provider billing snapshot
	}{
		{"pack", []billing.BillingAllocation{pack}, 3, 0, rate},
		{"two-packs", []billing.BillingAllocation{
			{Type: billing.BillingAllocationTypeCreditPack, CreditPackID: first, AmountUSD: 2},
			{Type: billing.BillingAllocationTypeCreditPack, CreditPackID: second, AmountUSD: 1},
		}, 3, 0, rate},
		{"mixed", []billing.BillingAllocation{
			{Type: billing.BillingAllocationTypeCreditPack, CreditPackID: first, AmountUSD: 2},
			{Type: billing.BillingAllocationTypeBalance, AmountUSD: 0.75},
			{Type: billing.BillingAllocationTypeSubscription, AmountUSD: 0.25},
		}, 3, 1, rate},
		{"wallet", []billing.BillingAllocation{{Type: billing.BillingAllocationTypeBalance, AmountUSD: 3}}, 3, 3, rate},
		{"failed", []billing.BillingAllocation{pack}, 0, 0, rate},
		{"legacy", nil, 3, 3, rate},
		{"zero-rate", []billing.BillingAllocation{pack}, 3, 0, 0},
	} {
		base := 4.0
		row := &usage.UsageLog{
			RequestID: uuid.NewString(), RequestSource: usage.SourceUser,
			UserID: user.ID, BillingUserID: user.ID, APIKeyID: key.ID, ProviderID: upstream.ID,
			Model: test.name, Platform: "openai", ActualCost: test.charged, TotalCost: 2,
			ProviderStatsCost: &base, ProviderRateMultiplier: &test.multiplier, RateMultiplier: 1,
			BillingAllocations: test.allocations, CreatedAt: now, InputTokens: 10, OutputTokens: 2,
		}
		inserted, err := repo.Create(ctx, row)
		require.NoError(t, err, test.name)
		require.True(t, inserted)
		var fee, storedRate, providerBase float64
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT actual_cost,provider_rate_multiplier,provider_stats_cost
FROM usage_logs WHERE id=$1`, row.ID).Scan(&fee, &storedRate, &providerBase))
		require.Equal(t, test.fee, fee, test.name)
		require.Equal(t, test.multiplier, storedRate)
		require.Equal(t, 4.0, providerBase)
	}
	zero := 0.0
	inserted, err := repo.Create(ctx, &usage.UsageLog{
		RequestID: uuid.NewString(), RequestSource: usage.SourceProviderTest,
		ProviderID: upstream.ID, Model: "zero-system", Platform: "openai",
		ProviderRateMultiplier: &zero, CreatedAt: now,
		SystemUsage: &usage.SystemUsage{Outcome: "failed", UsageState: "missing", CostState: "calculated"},
	})
	require.NoError(t, err)
	require.True(t, inserted)
	filters := usage.UsageLogFilters{StartTime: &start, EndTime: &end, ExactTotal: true}
	for _, aggregated := range []bool{false, true} {
		if aggregated {
			aggregation := NewAggregationStoreWithSQL(tx, calendar)
			require.NoError(t, aggregation.AggregateUsageAnalyticsRange(ctx, start, end))
			_, err = tx.ExecContext(ctx, `UPDATE usage_analytics_aggregation_state
SET live_watermark=$1,coverage_start=$2,source_oldest_at=$2 WHERE id=1`, end, start)
			require.NoError(t, err)
			repo.preAggregation = preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60}})
		}
		for _, want := range []struct {
			source   string  // selected report source
			requests int64   // measured model request count
			fee      float64 // reported customer revenue
			cost     float64 // reported provider expense
		}{
			{"all", 8, 207, 2.962944},
			{usage.SourceUser, 7, 207, 2.962944},
			{usage.SourceCreditPackPurchase, 0, 200, 0},
			{"system", 1, 0, 0},
		} {
			filters.RequestSource = want.source
			stats, err := repo.GetStatsWithFilters(ctx, filters)
			require.NoError(t, err)
			require.Equal(t, want.requests, stats.TotalRequests, want.source, aggregated)
			require.Equal(t, want.fee, stats.TotalActualCost, want.source, aggregated)
			require.NotNil(t, stats.TotalProviderCost)
			require.InDelta(t, want.cost, *stats.TotalProviderCost, 1e-9, want.source, aggregated)
			require.Zero(t, stats.IncompleteCostRequests)
		}
	}
	filters.RequestSource, filters.UserID = usage.SourceUser, user.ID
	rows, page, err := repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, filters)
	require.NoError(t, err)
	require.Len(t, rows, 9)
	require.EqualValues(t, 9, page.Total)
	purchaseCount := 0
	for _, row := range rows {
		if row.RequestSource == usage.SourceCreditPackPurchase {
			purchaseCount++
			require.Zero(t, row.APIKeyID)
			require.Zero(t, row.ProviderID)
			require.Equal(t, 100.0, row.ActualCost)
			require.NotNil(t, row.ProviderStatsCost)
			require.Zero(t, *row.ProviderStatsCost)
		}
	}
	require.Equal(t, 2, purchaseCount)
	counts, err := repo.GetBatchUserUsageCounts(ctx, []int64{user.ID}, start, end)
	require.NoError(t, err)
	require.EqualValues(t, 7, counts[user.ID].Requests)
	require.EqualValues(t, 84, counts[user.ID].Tokens)
	filters.APIKeyID = key.ID
	rows, _, err = repo.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, filters)
	require.NoError(t, err)
	require.Len(t, rows, 7)
}
