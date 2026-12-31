CREATE TABLE credit_pack_plans (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL CHECK (btrim(name) <> ''),
    price NUMERIC(20,8) NOT NULL CHECK (price > 0),
    total NUMERIC(20,8) NOT NULL CHECK (total > price),
    daily_limit NUMERIC(20,8) NOT NULL CHECK (daily_limit >= 0),
    monthly_limit NUMERIC(20,8) NOT NULL CHECK (monthly_limit >= 0),
    validity_days INTEGER NOT NULL CHECK (validity_days BETWEEN 1 AND 36500),
    purchase_limit INTEGER NOT NULL CHECK (purchase_limit >= 0),
    issuance_limit INTEGER NOT NULL CHECK (issuance_limit >= 0),
    issued BIGINT NOT NULL DEFAULT 0 CHECK (issued >= 0 AND (issuance_limit = 0 OR issued <= issuance_limit)),
    group_ids BIGINT[] NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    revision BIGINT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE credit_packs (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id),
    plan_id BIGINT NOT NULL REFERENCES credit_pack_plans(id),
    revision BIGINT NOT NULL,
    purchase_id VARCHAR(128) NOT NULL,
    name VARCHAR(100) NOT NULL,
    price NUMERIC(20,8) NOT NULL CHECK (price > 0),
    balance_after NUMERIC(20,8) NOT NULL CHECK (balance_after >= 0),
    total NUMERIC(20,8) NOT NULL CHECK (total > price),
    daily_limit NUMERIC(20,8) NOT NULL CHECK (daily_limit >= 0),
    monthly_limit NUMERIC(20,8) NOT NULL CHECK (monthly_limit >= 0),
    group_ids BIGINT[] NOT NULL,
    starts_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at > starts_at),
    used NUMERIC(22,10) NOT NULL DEFAULT 0 CHECK (used BETWEEN 0 AND total),
    day_start TIMESTAMPTZ NOT NULL,
    month_start TIMESTAMPTZ NOT NULL,
    daily_used NUMERIC(22,10) NOT NULL DEFAULT 0 CHECK (daily_used >= 0 AND (daily_limit = 0 OR daily_used <= daily_limit)),
    monthly_used NUMERIC(22,10) NOT NULL DEFAULT 0 CHECK (monthly_used >= 0 AND (monthly_limit = 0 OR monthly_used <= monthly_limit)),
    UNIQUE (user_id, purchase_id)
);

CREATE INDEX credit_packs_purchase_idx ON credit_packs (user_id, plan_id);
CREATE INDEX credit_packs_active_idx ON credit_packs (user_id, expires_at, id) WHERE used < total;
