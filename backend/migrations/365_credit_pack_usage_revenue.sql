-- 365_credit_pack_usage_revenue.sql records paid pack purchases and separates
-- their revenue from later allowance consumption. Purchase events share the
-- issuing transaction, and usage normalization covers every SQL insert path.
-- A fixed transaction timestamp bounds the historical repair to 24 hours.
-- Stop older application processes before upgrading because purchase events
-- have no execution provider or API key.

ALTER TABLE usage_logs ALTER COLUMN provider_id DROP NOT NULL;
ALTER TABLE usage_logs DROP CONSTRAINT usage_logs_source_attribution_check;
ALTER TABLE usage_logs ADD CONSTRAINT usage_logs_source_attribution_check CHECK (
    (request_source = 'user' AND user_id IS NOT NULL AND billing_user_id IS NOT NULL
        AND api_key_id IS NOT NULL AND provider_id IS NOT NULL AND system_usage IS NULL)
    OR (request_source IN ('group_probe', 'provider_test', 'scheduled_test', 'quota_probe')
        AND user_id IS NULL AND billing_user_id IS NULL AND api_key_id IS NULL
        AND provider_id IS NOT NULL AND team_id IS NULL AND subscription_id IS NULL
        AND actual_cost = 0 AND subscription_amount_usd = 0
        AND balance_amount_usd = 0 AND system_usage IS NOT NULL)
    OR (request_source = 'credit_pack_purchase' AND user_id IS NOT NULL
        AND billing_user_id IS NOT NULL AND billing_user_id = user_id
        AND api_key_id IS NULL AND provider_id IS NULL
        AND team_id IS NULL AND subscription_id IS NULL AND system_usage IS NULL
        AND actual_cost > 0 AND balance_amount_usd = actual_cost
        AND subscription_amount_usd = 0 AND total_cost = 0
        AND provider_stats_cost IS NOT NULL AND provider_stats_cost = 0
        AND input_tokens = 0 AND output_tokens = 0
        AND cache_creation_tokens = 0 AND cache_read_tokens = 0)
) NOT VALID;
ALTER TABLE usage_logs VALIDATE CONSTRAINT usage_logs_source_attribution_check;

-- usage_credit_pack_revenue derives cash charges from committed allocations.
-- Summing the other sources makes normalization idempotent for mixed funding.
-- Failed or zero-charge records retain their recorded value, and legacy rows
-- without pack evidence retain their recorded fee. Provider costs are separate.
CREATE FUNCTION usage_credit_pack_revenue(recorded NUMERIC, allocations JSONB)
RETURNS NUMERIC LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN recorded > 0 AND EXISTS (
        SELECT 1 FROM jsonb_array_elements(allocations) a
        WHERE a->>'type' = 'credit_pack' AND (a->>'amount_usd')::numeric > 0
    ) THEN GREATEST(0, COALESCE((
        SELECT SUM((a->>'amount_usd')::numeric)
        FROM jsonb_array_elements(allocations) a WHERE a->>'type' <> 'credit_pack'
    ), 0)) ELSE recorded END
$$;

-- usage_normalize_credit_pack_revenue changes the analytical fee after funding
-- has committed. The original allocation evidence remains available for audits
-- and allowance display; no balance, quota, or provider amount is written here.
CREATE FUNCTION usage_normalize_credit_pack_revenue()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.request_source = 'user' THEN
        NEW.actual_cost := usage_credit_pack_revenue(NEW.actual_cost, NEW.billing_allocations);
    END IF;
    RETURN NEW;
END
$$;
CREATE TRIGGER usage_credit_pack_revenue_before_insert
BEFORE INSERT ON usage_logs FOR EACH ROW EXECUTE FUNCTION usage_normalize_credit_pack_revenue();

-- usage_record_credit_pack_purchase writes one event for a paid grant. The
-- grant ID is a durable retry identity independent of keys and providers.
-- Assignments have no cash charge and therefore produce no purchase revenue.
CREATE FUNCTION usage_record_credit_pack_purchase(pack credit_packs)
RETURNS void LANGUAGE sql AS $$
    INSERT INTO usage_logs (user_id, billing_user_id, request_id, billing_key,
        model, requested_model, request_source, billing_mode, actual_cost,
        balance_amount_usd, total_cost, provider_stats_cost, provider_rate_multiplier,
        billing_type, request_type, billing_allocations, created_at)
    SELECT pack.user_id, pack.user_id, 'credit-pack-purchase:' || pack.id,
        'credit-pack-purchase:' || pack.id, pack.name, pack.name,
        'credit_pack_purchase', 'credit_pack_purchase', pack.price, pack.price, 0, 0, 1,
        0, 0, '[]'::jsonb, pack.starts_at
    WHERE pack.assigned_by IS NULL AND pack.price > 0
    ON CONFLICT (request_id) WHERE request_source <> 'user' DO NOTHING
$$;

-- credit_pack_record_purchase couples the event to successful grant insertion.
-- A failure rolls back the wallet debit and the grant together with the event.
CREATE FUNCTION credit_pack_record_purchase()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    PERFORM usage_record_credit_pack_purchase(NEW);
    RETURN NEW;
END
$$;
CREATE TRIGGER credit_pack_purchase_usage_after_insert
AFTER INSERT ON credit_packs FOR EACH ROW EXECUTE FUNCTION credit_pack_record_purchase();

-- Only the analytical rows in this fixed window are repaired. Purchasing a
-- pack does not make unrelated wallet-funded requests eligible for rewriting.
SELECT usage_record_credit_pack_purchase(pack) FROM credit_packs pack
WHERE pack.starts_at >= CURRENT_TIMESTAMP - INTERVAL '24 hours'
    AND pack.starts_at < CURRENT_TIMESTAMP AND pack.assigned_by IS NULL AND pack.price > 0;

UPDATE usage_logs SET actual_cost = usage_credit_pack_revenue(actual_cost, billing_allocations)
WHERE created_at >= CURRENT_TIMESTAMP - INTERVAL '24 hours' AND created_at < CURRENT_TIMESTAMP
    AND request_source = 'user'
    AND actual_cost IS DISTINCT FROM usage_credit_pack_revenue(actual_cost, billing_allocations);

-- Repair monetary rollups in the same transaction. Whole affected hours supply
-- the amount so a partially overlapping hour keeps its earlier revenue. Existing
-- performance observations survive; the regular aggregator owns their refresh.
CREATE TEMP TABLE credit_pack_revenue_hours ON COMMIT DROP AS
SELECT DISTINCT date_trunc('hour', created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS hour_start
FROM usage_logs
WHERE created_at >= CURRENT_TIMESTAMP - INTERVAL '24 hours' AND created_at < CURRENT_TIMESTAMP
    AND (request_source = 'credit_pack_purchase'
        OR billing_allocations @> '[{"type":"credit_pack"}]'::jsonb);

INSERT INTO usage_analytics_hourly (bucket_start, user_id, billing_user_id, team_id, api_key_id, group_id, requested_model, request_type, stream, billing_type, billing_mode, platform, inbound_endpoint, request_source, total_requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, provider_cost, total_duration_ms, duration_count, incomplete_cost_requests)
SELECT date_trunc('hour', ul.created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
COALESCE(ul.user_id, 0),
			COALESCE(ul.billing_user_id, ul.user_id, 0),
			COALESCE(ul.team_id, 0),
			COALESCE(ul.api_key_id, 0),
			COALESCE(ul.group_id, 0),
			COALESCE(NULLIF(TRIM(ul.model), ''), NULLIF(TRIM(ul.requested_model), ''), ''),
			CASE
				WHEN COALESCE(ul.request_type, 0) <> 0 THEN ul.request_type
				WHEN COALESCE(ul.openai_ws_mode, FALSE) THEN 3
				WHEN COALESCE(ul.stream, FALSE) THEN 2
				ELSE 1
			END,
			COALESCE(ul.stream, FALSE),
			COALESCE(ul.billing_type, 0),
			COALESCE(
				NULLIF(ul.billing_mode, ''),
				CASE
					WHEN COALESCE(ul.video_duration_seconds, 0) > 0 THEN 'video'
					WHEN COALESCE(ul.image_count, 0) > 0 THEN 'image'
					ELSE 'token'
				END
			),
			ul.platform,
			COALESCE(ul.inbound_endpoint, ''),
			ul.request_source,
    COUNT(*) FILTER (WHERE ul.request_source <> 'credit_pack_purchase'),
    COALESCE(SUM(ul.input_tokens),0), COALESCE(SUM(ul.output_tokens),0),
    COALESCE(SUM(ul.cache_creation_tokens),0), COALESCE(SUM(ul.cache_read_tokens),0),
    COALESCE(SUM(ul.total_cost),0), COALESCE(SUM(ul.actual_cost),0),
    COALESCE(SUM(COALESCE(ul.provider_stats_cost,ul.total_cost)*COALESCE(ul.provider_rate_multiplier,1)),0),
    COALESCE(SUM(ul.duration_ms),0), COUNT(ul.duration_ms),
    COUNT(*) FILTER (WHERE ul.system_usage->>'cost_state' IN ('unknown','partial'))
FROM usage_logs ul
JOIN credit_pack_revenue_hours hours ON ul.created_at >= hours.hour_start
    AND ul.created_at < hours.hour_start + INTERVAL '1 hour'
GROUP BY 1,2,3,4,5,6,7,8,9,10,11,12,13,14
ON CONFLICT (bucket_start, user_id, billing_user_id, team_id, api_key_id, group_id, requested_model, request_type, stream, billing_type, billing_mode, platform, inbound_endpoint, request_source) DO UPDATE SET actual_cost=EXCLUDED.actual_cost;

INSERT INTO usage_analytics_daily (bucket_date, user_id, billing_user_id, team_id, api_key_id, group_id, requested_model, request_type, stream, billing_type, billing_mode, platform, inbound_endpoint, request_source, total_requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, provider_cost, total_duration_ms, duration_count, incomplete_cost_requests)
SELECT (bucket_start AT TIME ZONE 'UTC')::date, user_id, billing_user_id, team_id, api_key_id, group_id, requested_model, request_type, stream, billing_type, billing_mode, platform, inbound_endpoint, request_source,
    SUM(total_requests), SUM(input_tokens), SUM(output_tokens), SUM(cache_creation_tokens), SUM(cache_read_tokens), SUM(total_cost), SUM(actual_cost), SUM(provider_cost), SUM(total_duration_ms), SUM(duration_count), SUM(incomplete_cost_requests)
FROM usage_analytics_hourly
WHERE (bucket_start AT TIME ZONE 'UTC')::date IN
    (SELECT (hour_start AT TIME ZONE 'UTC')::date FROM credit_pack_revenue_hours)
GROUP BY 1,2,3,4,5,6,7,8,9,10,11,12,13,14
ON CONFLICT (bucket_date, user_id, billing_user_id, team_id, api_key_id, group_id, requested_model, request_type, stream, billing_type, billing_mode, platform, inbound_endpoint, request_source) DO UPDATE SET actual_cost=EXCLUDED.actual_cost;

-- Legacy dashboard monetary buckets include purchase revenue. The migration
-- connection timezone supplies local dates; deployments with a different app
-- timezone must run the application's range recomputation before serving traffic.
INSERT INTO usage_dashboard_hourly (bucket_start, total_requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, provider_cost, total_duration_ms, active_users)
SELECT hours.hour_start,
    COUNT(*) FILTER (WHERE ul.request_source='user'),
    COALESCE(SUM(ul.input_tokens) FILTER (WHERE ul.request_source='user'),0),
    COALESCE(SUM(ul.output_tokens) FILTER (WHERE ul.request_source='user'),0),
    COALESCE(SUM(ul.cache_creation_tokens) FILTER (WHERE ul.request_source='user'),0),
    COALESCE(SUM(ul.cache_read_tokens) FILTER (WHERE ul.request_source='user'),0),
    COALESCE(SUM(ul.total_cost),0), COALESCE(SUM(ul.actual_cost),0),
    COALESCE(SUM(COALESCE(ul.provider_stats_cost,ul.total_cost)*COALESCE(ul.provider_rate_multiplier,1)),0),
    COALESCE(SUM(ul.duration_ms) FILTER (WHERE ul.request_source='user'),0),
    COUNT(DISTINCT ul.user_id) FILTER (WHERE ul.request_source='user')
FROM usage_logs ul
JOIN credit_pack_revenue_hours hours ON ul.created_at >= hours.hour_start
    AND ul.created_at < hours.hour_start + INTERVAL '1 hour'
GROUP BY 1
ON CONFLICT (bucket_start) DO UPDATE SET actual_cost=EXCLUDED.actual_cost;

-- Only existing daily buckets are repaired here. New daily buckets are owned
-- by the normal aggregator, which computes distinct active users for each day.
UPDATE usage_dashboard_daily daily SET actual_cost=totals.actual_cost
FROM (
    SELECT bucket_start::date AS day, SUM(actual_cost) AS actual_cost
    FROM usage_dashboard_hourly
    WHERE bucket_start::date IN (SELECT hour_start::date FROM credit_pack_revenue_hours)
    GROUP BY 1
) totals WHERE daily.bucket_date=totals.day;
