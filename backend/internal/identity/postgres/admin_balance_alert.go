package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// admin_balance_alert.go stores administrator thresholds and claims low balances
// independently of the account's own mail preferences. A positive threshold
// enables monitoring. Each pass applies the current delivery policy. A balance
// increase across the threshold rearms the row in the wallet transaction, even
// between two polling passes.
//
// Reserving before SMTP prevents a crash after mail acceptance from admitting
// an extra message. No database locks survive the claim. A reported failure can
// release its slot only while its timestamp and ordinal still identify the same
// reservation. An interrupted sender may consume a slot without sending mail.

// AdminBalanceAlertStore uses the shared pool for independent, single-statement operations.
type AdminBalanceAlertStore struct {
	db *sql.DB // Application-owned database pool.
}

// AdminBalanceAlert captures one low wallet observation for the administrator's email.
type AdminBalanceAlert struct {
	UserID     int64  // Monitored account identifier.
	Username   string // Account display name.
	Email      string // Account identification only.
	Balance    string // Exact decimal wallet balance.
	Threshold  string // Exact administrator cutoff.
	SendNumber int    // Notification number in this episode.
	// attemptedAt identifies the claim so an old failure cannot release a
	// newer reservation after a recovery or another polling pass.
	attemptedAt time.Time
}

// NewAdminBalanceAlertStore retains the application pool for alert configuration and delivery.
func NewAdminBalanceAlertStore(db *sql.DB) *AdminBalanceAlertStore {
	return &AdminBalanceAlertStore{db: db}
}

// GetUserBalanceAlert returns zero when a live user has no configured alert.
// The account join distinguishes that default from a deleted or missing user,
// which returns the standard account lookup error.
func (store *AdminBalanceAlertStore) GetUserBalanceAlert(ctx context.Context, userID int64) (float64, error) {
	var threshold float64
	err := store.db.QueryRowContext(ctx, `
		SELECT COALESCE(alert.threshold, 0) FROM users AS account
		LEFT JOIN admin_user_balance_alerts AS alert ON alert.user_id = account.id
		WHERE account.id = $1 AND account.deleted_at IS NULL`, userID).Scan(&threshold)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, billing.ErrUserNotFound
	}
	return threshold, err
}

// SetUserBalanceAlert stores the supplied threshold only for a nondeleted user.
// The shared account lock orders the threshold edit against a concurrent wallet
// update and its recovery trigger. Disabling or moving the threshold down to
// the current balance or lower resets the count and the last attempt time.
// Edits that keep the balance low retain the same delivery history, even
// when the administrator changes the cutoff after reaching the email limit.
func (store *AdminBalanceAlertStore) SetUserBalanceAlert(ctx context.Context, userID int64, threshold float64) error {
	result, err := store.db.ExecContext(ctx, `
		WITH target AS (
			SELECT id, $2::numeric > 0 AND balance < $2::numeric AS low
			FROM users WHERE id = $1 AND deleted_at IS NULL FOR SHARE
		)
		INSERT INTO admin_user_balance_alerts AS alert (user_id, threshold)
		SELECT id, $2 FROM target
		ON CONFLICT (user_id) DO UPDATE SET threshold = EXCLUDED.threshold,
			(send_count, last_attempt_at) = (
				SELECT CASE WHEN low THEN alert.send_count ELSE 0 END,
					CASE WHEN low THEN alert.last_attempt_at END
				FROM target
			)`, userID, threshold)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return billing.ErrUserNotFound
	}
	return err
}

// Claim reserves the oldest due low balance, returning nil when none is ready.
// PostgreSQL compares wallet decimals directly. The shared account lock prevents
// a simultaneous recharge from rearming the row just before this claim replaces
// its timestamp. Locked rows wait for a later poll rather than blocking billing.
//
// The last attempt and count survive changes to the interval and limit. Each
// pass uses its validated policy to decide eligibility from that history. A
// successful send needs no further write. The sender returns an unused slot
// through ReleaseFailed if the mail transport fails.
func (store *AdminBalanceAlertStore) Claim(ctx context.Context, policy billing.AdminBalanceAlertPolicy) (*AdminBalanceAlert, error) {
	var claimed AdminBalanceAlert
	err := store.db.QueryRowContext(ctx, `
		WITH candidate AS (
			SELECT alert.user_id, account.username, account.email, account.balance
			FROM admin_user_balance_alerts AS alert JOIN users AS account ON account.id = alert.user_id
			WHERE alert.threshold > 0 AND alert.send_count < $1
			  AND (alert.last_attempt_at IS NULL OR alert.last_attempt_at <= NOW() - $2 * INTERVAL '1 minute')
			  AND account.deleted_at IS NULL AND account.balance < alert.threshold
			ORDER BY alert.last_attempt_at NULLS FIRST, alert.user_id LIMIT 1
			FOR UPDATE OF alert SKIP LOCKED FOR SHARE OF account SKIP LOCKED
		)
		UPDATE admin_user_balance_alerts AS alert
		SET send_count = alert.send_count + 1, last_attempt_at = clock_timestamp()
		FROM candidate WHERE alert.user_id = candidate.user_id
		RETURNING alert.user_id, COALESCE(candidate.username, ''), COALESCE(candidate.email, ''),
			trim_scale(candidate.balance)::text, trim_scale(alert.threshold)::text,
			alert.send_count, alert.last_attempt_at`, policy.MaxEmails, policy.IntervalMinutes).
		Scan(&claimed.UserID, &claimed.Username, &claimed.Email, &claimed.Balance, &claimed.Threshold,
			&claimed.SendNumber, &claimed.attemptedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &claimed, nil
}

// ReleaseFailed returns a failed SMTP reservation without advancing the scheduled
// retry. Both the ordinal and timestamp must match so repeated failure reports
// and failures from a superseded episode cannot refund another message.
func (store *AdminBalanceAlertStore) ReleaseFailed(ctx context.Context, claimed *AdminBalanceAlert) error {
	_, err := store.db.ExecContext(ctx, `UPDATE admin_user_balance_alerts SET send_count = send_count - 1
		WHERE user_id = $1 AND last_attempt_at = $2 AND send_count = $3`,
		claimed.UserID, claimed.attemptedAt, claimed.SendNumber)
	return err
}
