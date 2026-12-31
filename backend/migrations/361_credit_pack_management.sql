ALTER TABLE credit_packs
    ADD COLUMN assigned_by BIGINT REFERENCES users(id),
    ADD COLUMN assignment_days INTEGER CHECK (assignment_days BETWEEN 1 AND 36500),
    ADD COLUMN revoked_at TIMESTAMPTZ,
    ADD COLUMN reset_epoch BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN total_reset_epoch BIGINT NOT NULL DEFAULT 0,
    ALTER COLUMN purchase_id TYPE VARCHAR(160),
    ALTER COLUMN balance_after DROP NOT NULL,
    DROP CONSTRAINT credit_packs_price_check,
    ADD CONSTRAINT credit_packs_source CHECK (
        (assigned_by IS NULL AND assignment_days IS NULL AND price > 0 AND balance_after IS NOT NULL)
        OR (assigned_by IS NOT NULL AND assignment_days IS NOT NULL AND price = 0 AND balance_after IS NULL)
    );
