-- 363_credit_pack_weekly_limits.sql leaves issued grants uncapped and preserves
-- each existing card's target, lifetime permission and redemption deadline.

ALTER TABLE credit_pack_plans
    ADD COLUMN weekly_limit NUMERIC(20,8) NOT NULL DEFAULT 0 CHECK (weekly_limit >= 0);

ALTER TABLE credit_packs
    ADD COLUMN weekly_limit NUMERIC(20,8) NOT NULL DEFAULT 0 CHECK (weekly_limit >= 0),
    ADD COLUMN week_start TIMESTAMPTZ,
    ADD COLUMN weekly_used NUMERIC(22,10) NOT NULL DEFAULT 0
        CHECK (weekly_used >= 0 AND (weekly_limit = 0 OR weekly_used <= weekly_limit)),
    ADD COLUMN weekly_reset_epoch BIGINT NOT NULL DEFAULT 0;

ALTER TABLE subscription_quota_cards
    ADD COLUMN card_type TEXT NOT NULL DEFAULT 'full' CHECK (card_type IN ('full', 'weekly')),
    ADD CONSTRAINT weekly_card_no_lifetime CHECK (card_type <> 'weekly' OR NOT reset_total);
