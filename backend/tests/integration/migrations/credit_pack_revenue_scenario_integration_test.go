//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// credit_pack_revenue_scenario_integration_test.go exercises migrations 365 and
// 366 against PostgreSQL fixtures. Historical purchases and consumption straddle
// the repair window, while balance snapshots and independent provider expenses
// establish which financial observations the upgrade may change.

// TestCreditPackRevenueMigrationWindow supplies paid and assigned packs around
// the exact twenty-four-hour cutoff. The upgrade repairs eligible revenue,
// retains provider costs and balances, and makes repeated purchase recording safe.
func TestCreditPackRevenueMigrationWindow(t *testing.T) {
	const filename = "365_credit_pack_usage_revenue.sql"
	tx := historicalTx(t, filename)
	ctx := t.Context()
	_, err := tx.ExecContext(ctx, `
INSERT INTO users(id,email,password_hash,balance) VALUES(501,'revenue@test.local','fixture',777);
INSERT INTO api_keys(id,user_id,key,name) VALUES(501,501,'revenue-key','revenue');
INSERT INTO providers(id,name,platform,type,credentials) VALUES(501,'revenue','openai','apikey','{}');
INSERT INTO credit_pack_plans(id,name,price,total,daily_limit,monthly_limit,validity_days,purchase_limit,group_ids,issuance_limit,issued)
VALUES(501,'Revenue pack',100,200,0,0,30,0,'{}',0,6);
INSERT INTO credit_packs(user_id,plan_id,revision,purchase_id,name,price,balance_after,total,daily_limit,monthly_limit,
    group_ids,starts_at,expires_at,day_start,month_start,used,assigned_by,assignment_days)
SELECT 501,501,1,label,'Revenue pack',price,CASE WHEN issuer IS NULL THEN 777 END,200,0,0,
    '{}',now()+offset_time,now()+interval '30 days',now(),now(),7,issuer,CASE WHEN issuer IS NOT NULL THEN 30 END
FROM (VALUES
    ('recent',interval '-1 hour',100,NULL::bigint),
    ('at-start',interval '-24 hours',100,NULL::bigint),
    ('before-start',interval '-24 hours -1 microsecond',100,NULL::bigint),
    ('at-end',interval '0 seconds',100,NULL::bigint),
    ('future',interval '1 hour',100,NULL::bigint),
    ('assigned',interval '-2 hours',0,501::bigint)
) packs(label,offset_time,price,issuer);
INSERT INTO usage_logs(user_id,billing_user_id,api_key_id,provider_id,request_id,model,actual_cost,total_cost,
    provider_stats_cost,provider_rate_multiplier,billing_allocations,created_at)
SELECT 501,501,501,501,label,'revenue',fee,2,4,0.1234,allocations::jsonb,now()+offset_time
FROM (VALUES
    ('pack',10,interval '-1 hour','[{"type":"credit_pack","amount_usd":10}]'),
    ('mixed',10,interval '-2 hours','[{"type":"credit_pack","amount_usd":6},{"type":"balance","amount_usd":3},{"type":"subscription","amount_usd":1}]'),
    ('wallet',10,interval '-3 hours','[{"type":"balance","amount_usd":10}]'),
    ('old',10,interval '-24 hours -1 microsecond','[{"type":"credit_pack","amount_usd":10}]'),
    ('boundary',10,interval '-24 hours','[{"type":"credit_pack","amount_usd":10}]'),
    ('current',10,interval '0 seconds','[{"type":"credit_pack","amount_usd":10}]'),
    ('future',10,interval '1 hour','[{"type":"credit_pack","amount_usd":10}]'),
    ('failed',0,interval '-1 hour','[{"type":"credit_pack","amount_usd":10}]'),
    ('legacy',10,interval '-1 hour','[]'),
    ('normalized',4,interval '-1 hour','[{"type":"credit_pack","amount_usd":6},{"type":"balance","amount_usd":3},{"type":"subscription","amount_usd":1}]')
) records(label,fee,offset_time,allocations);
INSERT INTO usage_dashboard_hourly(bucket_start,actual_cost)
SELECT date_trunc('hour',created_at),sum(actual_cost) FROM usage_logs GROUP BY 1;
INSERT INTO usage_dashboard_daily(bucket_date,actual_cost)
SELECT created_at::date,sum(actual_cost) FROM usage_logs GROUP BY 1;
CREATE TEMP TABLE original_revenue_usage AS SELECT id,to_jsonb(u)-'actual_cost' AS value FROM usage_logs u;
`)
	require.NoError(t, err)
	const financialSnapshot = `SELECT jsonb_build_object(
    'users',(SELECT jsonb_agg(to_jsonb(u) ORDER BY id) FROM users u),
    'keys',(SELECT jsonb_agg(to_jsonb(k) ORDER BY id) FROM api_keys k),
    'plans',(SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM credit_pack_plans p),
    'packs',(SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM credit_packs p))::text`
	var before, after string
	require.NoError(t, tx.QueryRowContext(ctx, financialSnapshot).Scan(&before))
	upgrade, err := migrations.FS.ReadFile(filename)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(upgrade))
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, financialSnapshot).Scan(&after))
	require.JSONEq(t, before, after)
	var changed int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM original_revenue_usage o
JOIN usage_logs u USING(id) WHERE o.value IS DISTINCT FROM to_jsonb(u)-'actual_cost'`).Scan(&changed))
	require.Zero(t, changed)

	for request, want := range map[string]float64{
		"pack": 0, "mixed": 4, "wallet": 10, "old": 10, "boundary": 0,
		"current": 10, "future": 10, "failed": 0, "legacy": 10, "normalized": 4,
	} {
		var fee float64
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT actual_cost FROM usage_logs WHERE request_id=$1`, request).Scan(&fee))
		require.Equal(t, want, fee, request)
	}
	var purchases int
	var revenue, expense float64
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*),sum(actual_cost),sum(provider_stats_cost)
FROM usage_logs WHERE request_source='credit_pack_purchase'`).Scan(&purchases, &revenue, &expense))
	require.Equal(t, 2, purchases)
	require.Equal(t, 200.0, revenue)
	require.Zero(t, expense)
	var requests int64
	for _, table := range []string{"usage_analytics_hourly", "usage_analytics_daily"} {
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT sum(actual_cost),sum(total_requests) FROM `+table+
			` WHERE request_source='credit_pack_purchase'`).Scan(&revenue, &requests))
		require.Equal(t, 200.0, revenue, table)
		require.Zero(t, requests, table)
	}
	for _, table := range []string{"usage_dashboard_hourly", "usage_dashboard_daily"} {
		var difference float64
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT (SELECT sum(actual_cost) FROM `+table+
			`)-(SELECT sum(actual_cost) FROM usage_logs)`).Scan(&difference))
		require.Zero(t, difference, table)
	}
	_, err = tx.ExecContext(ctx, `SELECT usage_record_credit_pack_purchase(p) FROM credit_packs p WHERE purchase_id IN ('recent','at-start')`)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE request_source='credit_pack_purchase'`).Scan(&purchases))
	require.Equal(t, 2, purchases)
}

// TestProviderMultiplierPrecisionMigration starts with four-place configuration
// and upgrades its storage. Six-place inputs survive database rounding and
// arithmetic, including a zero rate producing exactly zero provider expense.
func TestProviderMultiplierPrecisionMigration(t *testing.T) {
	const filename = "366_provider_multiplier_precision.sql"
	tx := historicalTx(t, filename)
	ctx := t.Context()
	_, err := tx.ExecContext(ctx, `INSERT INTO providers(id,name,platform,type,credentials,rate_multiplier)
VALUES(501,'precision','openai','apikey','{}',0.1234)`)
	require.NoError(t, err)
	upgrade, err := migrations.FS.ReadFile(filename)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(upgrade))
	require.NoError(t, err)
	var rate float64
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT rate_multiplier FROM providers WHERE id=501`).Scan(&rate))
	require.Equal(t, 0.1234, rate)
	for _, test := range []struct {
		input string  // submitted numeric rate
		want  float64 // persisted six-place rate
		cost  float64 // two-unit provider expense
	}{
		{"0.123456", 0.123456, 0.246912},
		{"0.000001", 0.000001, 0.000002},
		{"0.1234565", 0.123457, 0.246914},
		{"0", 0, 0},
	} {
		_, err = tx.ExecContext(ctx, `UPDATE providers SET rate_multiplier=$1 WHERE id=501`, test.input)
		require.NoError(t, err)
		var cost float64
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT rate_multiplier,2*rate_multiplier FROM providers WHERE id=501`).Scan(&rate, &cost))
		require.Equal(t, test.want, rate)
		require.Equal(t, test.cost, cost)
	}
	var sixPlaceColumns int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
WHERE table_schema='public' AND numeric_precision=12 AND numeric_scale=6
AND ((table_name='providers' AND column_name='rate_multiplier')
OR (table_name='usage_logs' AND column_name='provider_rate_multiplier'))`).Scan(&sixPlaceColumns))
	require.Equal(t, 2, sixPlaceColumns)
}
