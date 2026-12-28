CREATE TABLE admin_user_balance_alerts (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    threshold NUMERIC(20,8) NOT NULL CHECK (threshold >= 0 AND threshold < 1000000000000),
    send_count SMALLINT NOT NULL DEFAULT 0 CHECK (send_count >= 0),
    last_attempt_at TIMESTAMPTZ
);

CREATE INDEX admin_user_balance_alerts_due_idx
    ON admin_user_balance_alerts (last_attempt_at NULLS FIRST, user_id)
    WHERE threshold > 0;

CREATE FUNCTION rearm_admin_user_balance_alert() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    UPDATE admin_user_balance_alerts
    SET send_count = 0, last_attempt_at = NULL
    WHERE user_id = NEW.id AND threshold > 0
      AND OLD.balance < threshold AND NEW.balance >= threshold;
    RETURN NEW;
END;
$$;

CREATE TRIGGER users_rearm_admin_balance_alert
    AFTER UPDATE OF balance ON users
    FOR EACH ROW WHEN (NEW.balance > OLD.balance)
    EXECUTE FUNCTION rearm_admin_user_balance_alert();
