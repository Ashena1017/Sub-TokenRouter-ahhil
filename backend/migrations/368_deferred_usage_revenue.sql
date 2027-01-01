-- 368_deferred_usage_revenue.sql prepares bounded revenue repair and current writes.
-- Released migrations remain checksum-addressable while this forward replacement
-- installs their required functions and nullable metrics. Existing source rows
-- are processed by the resumable worker after the application accepts requests.
--
-- Constraint installation checks subsequent writes immediately. Historical
-- validation and revenue repair must not scan usage_logs during service startup.
-- Lock and statement budgets abort this transaction when metadata is busy,
-- leaving its migration record absent so operators can retry the same artifact.
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '5s';

ALTER TABLE usage_logs ALTER COLUMN provider_id DROP NOT NULL;
ALTER TABLE usage_logs DROP CONSTRAINT IF EXISTS usage_logs_source_attribution_check;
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


-- usage_credit_pack_revenue derives cash charges from committed allocations.
-- Summing the other sources makes normalization idempotent for mixed funding.
-- Failed or zero-charge records retain their recorded value, and legacy rows
-- without pack evidence retain their recorded fee. Provider costs are separate.
CREATE OR REPLACE FUNCTION usage_credit_pack_revenue(recorded NUMERIC, allocations JSONB)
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
CREATE OR REPLACE FUNCTION usage_normalize_credit_pack_revenue()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.request_source = 'user' THEN
        NEW.actual_cost := usage_credit_pack_revenue(NEW.actual_cost, NEW.billing_allocations);
    END IF;
    RETURN NEW;
END
$$;
DROP TRIGGER IF EXISTS usage_credit_pack_revenue_before_insert ON usage_logs;
CREATE TRIGGER usage_credit_pack_revenue_before_insert
BEFORE INSERT ON usage_logs FOR EACH ROW EXECUTE FUNCTION usage_normalize_credit_pack_revenue();

-- usage_record_credit_pack_purchase writes one event for a paid grant. The
-- grant ID is a durable retry identity independent of keys and providers.
-- Assignments have no cash charge and therefore produce no purchase revenue.
CREATE OR REPLACE FUNCTION usage_record_credit_pack_purchase(pack credit_packs)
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
CREATE OR REPLACE FUNCTION credit_pack_record_purchase()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    PERFORM usage_record_credit_pack_purchase(NEW);
    RETURN NEW;
END
$$;
DROP TRIGGER IF EXISTS credit_pack_purchase_usage_after_insert ON credit_packs;
CREATE TRIGGER credit_pack_purchase_usage_after_insert
AFTER INSERT ON credit_packs FOR EACH ROW EXECUTE FUNCTION credit_pack_record_purchase();

CREATE OR REPLACE FUNCTION usage_balance_revenue(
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

ALTER TABLE usage_analytics_hourly ADD COLUMN IF NOT EXISTS balance_cost NUMERIC(20,10);
ALTER TABLE usage_analytics_daily ADD COLUMN IF NOT EXISTS balance_cost NUMERIC(20,10);

COMMENT ON COLUMN usage_analytics_hourly.balance_cost IS
    'Wallet charges and purchase revenue; NULL when historical funding evidence is incomplete.';
COMMENT ON COLUMN usage_analytics_daily.balance_cost IS
    'Sum of hourly wallet revenue; NULL when any included funding split is unavailable.';


-- A single durable job fixes the initial repair window once. Batch progress and
-- staged sums commit together, and pause keeps both available for resumption.
CREATE TABLE IF NOT EXISTS usage_revenue_backfill (
    id SMALLINT PRIMARY KEY CHECK (id = 1),
    start_at TIMESTAMPTZ NOT NULL,
    end_at TIMESTAMPTZ NOT NULL,
    phase TEXT NOT NULL DEFAULT 'purchases',
    paused BOOLEAN NOT NULL DEFAULT FALSE,
    cursor_at TIMESTAMPTZ NOT NULL,
    cursor_id BIGINT NOT NULL DEFAULT 0,
    publish_at TIMESTAMPTZ NOT NULL,
    processed BIGINT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS usage_revenue_backfill_hourly
    (LIKE usage_analytics_hourly INCLUDING ALL);
INSERT INTO usage_revenue_backfill (id, start_at, end_at, cursor_at, publish_at)
VALUES (1, NOW() - INTERVAL '24 hours', NOW(), NOW() - INTERVAL '24 hours',
        date_trunc('hour', (NOW() - INTERVAL '24 hours') AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')
ON CONFLICT (id) DO NOTHING;
