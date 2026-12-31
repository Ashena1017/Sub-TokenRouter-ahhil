-- 367_usage_balance_revenue.sql adds balance revenue to usage summaries while
-- retaining recorded fees and per-grant deductions for historical displays.
-- Allocations identify cash and prepaid quota independently of actual_cost,
-- which already excludes credit-pack spending. Purchase rows retain their
-- recorded wallet payment, and provider costs remain independently calculated.
--
-- Existing hourly summaries are repaired from retained source rows, then daily
-- summaries inherit those totals. Archived balance-only groups can use their
-- recorded fees. A quota group without complete source evidence retains NULL
-- revenue so reports cannot silently present an incorrect historical profit.
-- Stop application processes before applying this transactional migration.

-- usage_balance_revenue returns the wallet component of a recorded usage row.
-- Allocations take precedence, followed by populated split amounts. Rows from
-- before split storage use their billing category: subscription fees are quota,
-- and balance fees are cash. A missing balance allocation means zero cash even
-- when another funding source contributes a positive recorded fee.
CREATE FUNCTION usage_balance_revenue(
    recorded NUMERIC, balance_amount NUMERIC, quota_amount NUMERIC,
    allocations JSONB, billing_type SMALLINT
) RETURNS NUMERIC LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE
        WHEN COALESCE(jsonb_array_length(allocations), 0) > 0 THEN COALESCE((
            SELECT SUM((source->>'amount_usd')::numeric)
            FROM jsonb_array_elements(allocations) source
            WHERE source->>'type' = 'balance'
        ), 0)
        WHEN balance_amount <> 0 OR quota_amount <> 0 THEN balance_amount
        WHEN billing_type = 1 THEN 0
        ELSE recorded
    END
$$;

ALTER TABLE usage_analytics_hourly ADD COLUMN balance_cost NUMERIC(20,10);
ALTER TABLE usage_analytics_daily ADD COLUMN balance_cost NUMERIC(20,10);

COMMENT ON COLUMN usage_analytics_hourly.balance_cost IS
    'Wallet charges and purchase revenue; NULL when historical funding evidence is incomplete.';
COMMENT ON COLUMN usage_analytics_daily.balance_cost IS
    'Sum of hourly wallet revenue; NULL when any included funding split is unavailable.';

-- Billing category zero identifies balance-only records, including pack purchases
-- and system rows. Their historical recorded fees already supply wallet revenue.
UPDATE usage_analytics_hourly SET balance_cost = actual_cost WHERE billing_type = 0;
UPDATE usage_analytics_daily SET balance_cost = actual_cost WHERE billing_type = 0;

-- Match the application's normalized dimensions. Count and cost agreement prevent
-- a partial retained hour from replacing a complete archived funding total.
WITH totals AS (
    SELECT
        date_trunc('hour', ul.created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start,
        COALESCE(ul.user_id, 0) AS user_id,
        COALESCE(ul.billing_user_id, ul.user_id, 0) AS billing_user_id,
        COALESCE(ul.team_id, 0) AS team_id,
        COALESCE(ul.api_key_id, 0) AS api_key_id,
        COALESCE(ul.group_id, 0) AS group_id,
        COALESCE(NULLIF(TRIM(ul.model), ''), NULLIF(TRIM(ul.requested_model), ''), '') AS requested_model,
        CASE
            WHEN COALESCE(ul.request_type, 0) <> 0 THEN ul.request_type
            WHEN COALESCE(ul.openai_ws_mode, FALSE) THEN 3
            WHEN COALESCE(ul.stream, FALSE) THEN 2
            ELSE 1
        END AS request_type,
        COALESCE(ul.stream, FALSE) AS stream,
        COALESCE(ul.billing_type, 0) AS billing_type,
        COALESCE(NULLIF(ul.billing_mode, ''), CASE
            WHEN COALESCE(ul.video_duration_seconds, 0) > 0 THEN 'video'
            WHEN COALESCE(ul.image_count, 0) > 0 THEN 'image'
            ELSE 'token'
        END) AS billing_mode,
        ul.platform,
        COALESCE(ul.inbound_endpoint, '') AS inbound_endpoint,
        ul.request_source,
        COUNT(*) FILTER (WHERE ul.request_source <> 'credit_pack_purchase') AS total_requests,
        SUM(ul.actual_cost) AS actual_cost,
        SUM(ul.total_cost) AS total_cost,
        SUM(usage_balance_revenue(ul.actual_cost, ul.balance_amount_usd,
            ul.subscription_amount_usd, ul.billing_allocations, ul.billing_type)) AS balance_cost
    FROM usage_logs ul
    GROUP BY 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14
)
UPDATE usage_analytics_hourly hourly SET balance_cost = totals.balance_cost
FROM totals
WHERE (hourly.bucket_start, hourly.user_id, hourly.billing_user_id, hourly.team_id,
       hourly.api_key_id, hourly.group_id, hourly.requested_model, hourly.request_type,
       hourly.stream, hourly.billing_type, hourly.billing_mode, hourly.platform,
       hourly.inbound_endpoint, hourly.request_source) =
      (totals.bucket_start, totals.user_id, totals.billing_user_id, totals.team_id,
       totals.api_key_id, totals.group_id, totals.requested_model, totals.request_type,
       totals.stream, totals.billing_type, totals.billing_mode, totals.platform,
       totals.inbound_endpoint, totals.request_source)
    AND hourly.total_requests = totals.total_requests
    AND hourly.actual_cost = totals.actual_cost
    AND hourly.total_cost = totals.total_cost;

-- Keep unknown hourly revenue visible as unknown at daily granularity. Agreement
-- with daily counts and costs also protects days whose hourly rows were archived.
WITH totals AS (
    SELECT
        (bucket_start AT TIME ZONE 'UTC')::date AS bucket_date,
        user_id, billing_user_id, team_id, api_key_id, group_id, requested_model,
        request_type, stream, billing_type, billing_mode, platform,
        inbound_endpoint, request_source,
        SUM(total_requests) AS total_requests,
        SUM(actual_cost) AS actual_cost,
        SUM(total_cost) AS total_cost,
        CASE WHEN COUNT(*) FILTER (WHERE balance_cost IS NULL) = 0
            THEN SUM(balance_cost) END AS balance_cost
    FROM usage_analytics_hourly
    GROUP BY 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14
)
UPDATE usage_analytics_daily daily SET balance_cost = totals.balance_cost
FROM totals
WHERE (daily.bucket_date, daily.user_id, daily.billing_user_id, daily.team_id,
       daily.api_key_id, daily.group_id, daily.requested_model, daily.request_type,
       daily.stream, daily.billing_type, daily.billing_mode, daily.platform,
       daily.inbound_endpoint, daily.request_source) =
      (totals.bucket_date, totals.user_id, totals.billing_user_id, totals.team_id,
       totals.api_key_id, totals.group_id, totals.requested_model, totals.request_type,
       totals.stream, totals.billing_type, totals.billing_mode, totals.platform,
       totals.inbound_endpoint, totals.request_source)
    AND daily.total_requests = totals.total_requests
    AND daily.actual_cost = totals.actual_cost
    AND daily.total_cost = totals.total_cost;
