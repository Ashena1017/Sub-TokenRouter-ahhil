-- 364_subscription_quota_cards_per_grant.sql binds each usable reset card to
-- one issued grant. Site-wide commands can issue several cards to one owner,
-- while retries remain unique per command, catalog and grant identifier.
-- Stop older servers before applying this migration: they can still redeem
-- historical shared records, which the updated application excludes.

ALTER TABLE subscription_quota_cards
    DROP CONSTRAINT subscription_quota_cards_issued_by_issue_key_user_id_key,
    ADD CONSTRAINT subscription_quota_cards_issue_grant_key
        UNIQUE NULLS NOT DISTINCT (issued_by, issue_key, user_id, kind, grant_id);

-- Keep shared records as history and copy only their unspent, unexpired
-- entitlement to grants eligible at the upgrade instant. The original
-- deadline and card type survive; regular subscriptions have no lifetime
-- balance, so their copies never receive the pack-only reset permission.
WITH targets AS (
    SELECT card.user_id, card.issued_by, card.issue_key,
           'subscription'::text AS kind, holding.id AS grant_id,
           false AS reset_total, card.issued_at, card.expires_at, card.card_type
    FROM subscription_quota_cards card
    JOIN users owner ON owner.id = card.user_id AND owner.deleted_at IS NULL
    JOIN user_subscriptions holding ON holding.user_id = card.user_id
    WHERE card.kind = 'all' AND card.used_at IS NULL
      AND card.issued_at <= CURRENT_TIMESTAMP AND card.expires_at > CURRENT_TIMESTAMP
      AND holding.deleted_at IS NULL AND holding.refund_hold_operation_id IS NULL
      AND holding.status IN ('active', 'pending')
      AND holding.starts_at <= CURRENT_TIMESTAMP AND holding.expires_at > CURRENT_TIMESTAMP
      AND (card.card_type = 'full' OR holding.weekly_limit_usd > 0)
    UNION ALL
    SELECT card.user_id, card.issued_by, card.issue_key,
           'credit_pack'::text, holding.id, card.reset_total,
           card.issued_at, card.expires_at, card.card_type
    FROM subscription_quota_cards card
    JOIN users owner ON owner.id = card.user_id AND owner.deleted_at IS NULL
    JOIN credit_packs holding ON holding.user_id = card.user_id
    WHERE card.kind = 'all' AND card.used_at IS NULL
      AND card.issued_at <= CURRENT_TIMESTAMP AND card.expires_at > CURRENT_TIMESTAMP
      AND holding.revoked_at IS NULL
      AND holding.starts_at <= CURRENT_TIMESTAMP AND holding.expires_at > CURRENT_TIMESTAMP
      AND (card.card_type = 'full' OR holding.weekly_limit > 0)
)
INSERT INTO subscription_quota_cards
    (user_id, issued_by, issue_key, kind, grant_id, reset_total, issued_at, expires_at, card_type)
SELECT user_id, issued_by, issue_key, kind, grant_id, reset_total, issued_at, expires_at, card_type
FROM targets
ON CONFLICT (issued_by, issue_key, user_id, kind, grant_id) DO NOTHING;
