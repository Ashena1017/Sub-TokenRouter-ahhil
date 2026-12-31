-- 366_provider_multiplier_precision.sql keeps six decimal places in provider
-- configuration and per-request snapshots. Increasing total precision also
-- retains the existing six-digit integer range. Historical values keep their
-- recorded amount; requests continue to multiply cost by the captured rate,
-- including a zero multiplier producing zero provider expense.

ALTER TABLE providers ALTER COLUMN rate_multiplier TYPE NUMERIC(12,6);
ALTER TABLE usage_logs ALTER COLUMN provider_rate_multiplier TYPE NUMERIC(12,6);
