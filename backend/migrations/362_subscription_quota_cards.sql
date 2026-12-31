-- 362_subscription_quota_cards.sql stores one nontransferable reset per recipient
-- and issue command. Existing grants need no backfill. Older servers ignore these
-- cards, whose expiry remains fixed even while redemption is unavailable.

CREATE TABLE IF NOT EXISTS subscription_quota_cards (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id),
    issued_by BIGINT NOT NULL REFERENCES users(id),
    issue_key VARCHAR(128) NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('all', 'subscription', 'credit_pack')),
    grant_id BIGINT,
    reset_total BOOLEAN NOT NULL DEFAULT FALSE,
    issued_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at > issued_at),
    used_at TIMESTAMPTZ,
    CHECK ((kind = 'all' AND grant_id IS NULL) OR
           (kind <> 'all' AND grant_id IS NOT NULL AND grant_id > 0)),
    CHECK (kind <> 'subscription' OR NOT reset_total),
    CHECK (used_at IS NULL OR (used_at >= issued_at AND used_at < expires_at)),
    UNIQUE (issued_by, issue_key, user_id)
);

CREATE INDEX IF NOT EXISTS subscription_quota_cards_available_idx
    ON subscription_quota_cards (user_id, expires_at, id) WHERE used_at IS NULL;
