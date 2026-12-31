package postgres

import (
	"context"
	"database/sql"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// credit_pack_management.go reads a single administrator timeline and updates
// individual pack grants. A pack ID and a regular subscription ID can coincide.
// The timeline retains both rows, scopes plan filters by kind and orders ties
// by kind and grant ID before applying the page boundary. The pack name comes
// from the issued snapshot even when the seller later renames the plan.
//
// Maintenance writes target the pack table directly. Conditional updates check
// the latest state under the row lock used by settlement. Resets advance the
// generation captured on new holds, even during the same calendar day.

const (
	// The shared filter serves both the paginated query and the count for a
	// page beyond the last record. Status follows UserSubscription.EffectiveStatus.
	subscriptionRecords = `WITH grants AS (
		SELECT 'subscription'::text AS kind, s.id, s.user_id, s.plan_id, s.starts_at, s.expires_at,
			s.created_at, s.updated_at, s.assigned_by, s.deleted_at AS revoked_at,
			CASE WHEN s.deleted_at IS NOT NULL THEN 'revoked'
				WHEN s.expires_at <= $2 THEN 'expired'
				WHEN s.refund_hold_operation_id IS NOT NULL THEN 'suspended'
				WHEN s.starts_at > $2 THEN 'pending'
				WHEN s.status='suspended' THEN 'suspended' ELSE 'active' END AS status,
			s.daily_limit_usd, s.weekly_limit_usd, s.monthly_limit_usd,
			s.daily_usage_usd, s.weekly_usage_usd, s.monthly_usage_usd,
			s.daily_window_start, s.weekly_window_start, s.monthly_window_start,
			NULL::text AS pack_name, 0::numeric AS total, 0::numeric AS used, 0::numeric AS available
		FROM user_subscriptions s
		UNION ALL
		SELECT 'credit_pack', p.id, p.user_id, p.plan_id, p.starts_at, p.expires_at,
			p.starts_at, p.starts_at, p.assigned_by, p.revoked_at,
			CASE WHEN p.revoked_at IS NOT NULL THEN 'revoked' WHEN p.expires_at <= $2 THEN 'expired'
				WHEN p.starts_at > $2 THEN 'pending' ELSE 'active' END,
			p.daily_limit, NULL, p.monthly_limit, w.daily, 0, w.monthly, NULL, NULL, NULL,
			p.name, p.total, p.used, ` + packAvailable + `
		FROM credit_packs p ` + packWindowUsage + `
	), matching AS (
		SELECT * FROM grants WHERE ($1::bigint=0 OR user_id=$1) AND ($5::text='' OR kind=$5)
			AND ($6::bigint=0 OR plan_id=$6) AND ($7::text='' OR status=$7)
	)`
)

// Records filters and sorts both sources in PostgreSQL. The window count
// shares the snapshot of the returned rows and precedes pagination. An empty
// page after the first may still have earlier matches and needs a separate
// count. Recipient and regular plan labels are fetched for the selected page
// only. A missing account leaves the historical grant visible under its ID.
func (store *CreditPackStore) Records(ctx context.Context, filter billing.SubscriptionRecordFilter) ([]billing.SubscriptionRecord, int64, error) {
	now := store.calendar.Now()
	day, month := packWindows(now)
	args := []any{filter.UserID, now, day, month, filter.Kind, filter.PlanID, filter.Status}
	column := "created_at"
	switch filter.SortBy {
	case "expires_at", "starts_at", "status":
		column = filter.SortBy
	}
	direction := " DESC"
	if filter.SortOrder == "asc" {
		direction = " ASC"
	}
	order := ` ORDER BY records.` + column + direction + `, records.kind, records.id` + direction
	query := subscriptionRecords + `, selected AS (
		SELECT records.*, count(*) OVER () AS matches FROM matching records` + order + ` LIMIT $8 OFFSET $9
	)
	SELECT records.matches, records.kind, records.id, records.user_id, records.plan_id,
		records.starts_at, records.expires_at, records.created_at, records.updated_at,
		records.assigned_by, records.revoked_at, records.status,
		records.daily_limit_usd, records.weekly_limit_usd, records.monthly_limit_usd,
		records.daily_usage_usd, records.weekly_usage_usd, records.monthly_usage_usd,
		records.daily_window_start, records.weekly_window_start, records.monthly_window_start,
		records.total, records.used, records.available, COALESCE(records.pack_name, plan.name, ''),
		COALESCE(recipient.email,''), COALESCE(recipient.username,'')
	FROM selected records
	LEFT JOIN subscription_plans plan ON records.kind='subscription' AND plan.id=records.plan_id
	LEFT JOIN users recipient ON recipient.id=records.user_id AND recipient.deleted_at IS NULL` + order
	rows, err := store.db.QueryContext(ctx, query, append(args, filter.Limit(), filter.Offset())...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var total int64
	records := make([]billing.SubscriptionRecord, 0, filter.Limit())
	for rows.Next() {
		var record billing.SubscriptionRecord
		grant := &record.Grant
		if err := rows.Scan(&total, &record.Kind, &grant.ID, &grant.UserID, &grant.PlanID,
			&grant.StartsAt, &grant.ExpiresAt, &grant.CreatedAt, &grant.UpdatedAt,
			&record.AssignedBy, &grant.DeletedAt, &grant.Status,
			&grant.DailyLimitUSD, &grant.WeeklyLimitUSD, &grant.MonthlyLimitUSD,
			&grant.DailyUsageUSD, &grant.WeeklyUsageUSD, &grant.MonthlyUsageUSD,
			&grant.DailyWindowStart, &grant.WeeklyWindowStart, &grant.MonthlyWindowStart,
			&record.Total, &record.Used, &record.Available, &record.PlanName, &record.Email, &record.Username); err != nil {
			return nil, 0, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(records) == 0 && filter.Offset() > 0 {
		err = store.db.QueryRowContext(ctx, subscriptionRecords+` SELECT count(*) FROM matching`, args...).Scan(&total)
	}
	return records, total, err
}

// Manage applies one conditional update and returns the grant owner's ID.
// Adjustments replace the remaining duration in local calendar days, including
// on expired grants. Revocation keeps both the original expiry and issuance
// count. A reset starts new daily and monthly counters in the current windows.
// Advancing the full reset marker is optional because a window reset leaves
// the original lifetime charges eligible for release.
func (store *CreditPackStore) Manage(ctx context.Context, packID int64, change billing.CreditPackChange) (int64, error) {
	now := store.calendar.Now()
	var query string
	args := []any{packID}
	switch change.Action {
	case "validity":
		query = `UPDATE credit_packs SET expires_at=$2 WHERE id=$1 AND revoked_at IS NULL AND starts_at<$2`
		args = append(args, now.AddDate(0, 0, change.Days))
	case "reset":
		day, month := packWindows(now)
		query = `UPDATE credit_packs SET daily_used=0, monthly_used=0, day_start=$2, month_start=$3,
			used=CASE WHEN $4 THEN 0 ELSE used END, reset_epoch=reset_epoch+1,
			total_reset_epoch=CASE WHEN $4 THEN reset_epoch+1 ELSE total_reset_epoch END
			WHERE id=$1 AND revoked_at IS NULL AND starts_at<=$5 AND expires_at>$5`
		args = append(args, day, month, change.ResetTotal, now)
	case "revoke":
		query = `UPDATE credit_packs SET revoked_at=$2 WHERE id=$1 AND revoked_at IS NULL AND expires_at>$2`
		args = append(args, now)
	case "restore":
		query = `UPDATE credit_packs SET revoked_at=NULL WHERE id=$1 AND revoked_at IS NOT NULL`
	default:
		return 0, billing.ErrCreditPackInvalid
	}
	var userID int64
	err := store.db.QueryRowContext(ctx, query+` RETURNING user_id`, args...).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, billing.ErrCreditPackChanged
	}
	return userID, err
}
