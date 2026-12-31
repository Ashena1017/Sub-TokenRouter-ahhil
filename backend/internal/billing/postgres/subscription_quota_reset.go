package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
)

// subscription_quota_reset.go resets active grants and issues optional resets
// to their owners. The administrator's immediate command locks recipients in
// account order. Card issuance writes one card per eligible grant, including
// multiple grants owned by the same user. Weekly cards require a positive
// weekly limit. Each card expires one calendar month after its issuance.
//
// Redemption locks the payer before changing the card or its grants. The card
// supplies one target, period selection and lifetime permission. Historical
// shared cards cannot be redeemed. A failed or empty reset rolls back the
// claim. A weekly card advances the pack's weekly sequence alone, so
// outstanding reservations can still release other usage.

const (
	// These predicates take a common observation time in $1, including grants
	// whose allowance is exhausted and queued subscriptions whose start has arrived.
	activeRegularGrant = `deleted_at IS NULL AND refund_hold_operation_id IS NULL
		AND status IN ('active','pending') AND starts_at <= $1 AND expires_at > $1`
	activePackGrant     = `revoked_at IS NULL AND starts_at <= $1 AND expires_at > $1`
	activeRegularOwners = `SELECT user_id FROM user_subscriptions WHERE ` + activeRegularGrant
	activePackOwners    = `SELECT user_id FROM credit_packs WHERE ` + activePackGrant
	activeGrantOwners   = activeRegularOwners + ` UNION ` + activePackOwners

	// Pack weeks restart at the command time. Only full resets advance the
	// day/month sequence, and only explicit permission advances the lifetime marker.
	resetRegularUsage = `UPDATE user_subscriptions SET daily_usage_usd=0, weekly_usage_usd=0,
		monthly_usage_usd=0, daily_window_start=$2, weekly_window_start=$2, monthly_window_start=$2, updated_at=$1`
	resetPackWeek  = `UPDATE credit_packs SET weekly_used=0, week_start=$1, weekly_reset_epoch=weekly_reset_epoch+1`
	usedPackWeek   = `weekly_limit>0 AND week_start + INTERVAL '168 hours' > $1 AND weekly_used>0`
	resetPackUsage = resetPackWeek + `, daily_used=0, monthly_used=0, day_start=$2, month_start=$3,
		used=CASE WHEN $4 THEN 0 ELSE used END, reset_epoch=reset_epoch+1,
		total_reset_epoch=CASE WHEN $4 THEN reset_epoch+1 ELSE total_reset_epoch END`
)

// ResetAllQuotas applies one atomic statement to both catalogs. The owner
// selection follows the payer-first locking order used for settlement. Both
// updates recheck their grant's lifecycle so a concurrent revocation cannot
// turn into a reset. A deadlock aborts the statement, so each retry starts
// with a fresh snapshot and a new pair of calendar anchors. The returned
// counts include active grants whose usage was already zero.
func (store *CreditPackStore) ResetAllQuotas(ctx context.Context, resetTotal bool) (billing.QuotaResetResult, error) {
	const query = `WITH owners AS MATERIALIZED (
		SELECT id FROM users WHERE deleted_at IS NULL AND id IN (` + activeGrantOwners + `)
		ORDER BY id FOR NO KEY UPDATE
	), regular AS (` + resetRegularUsage + `
		WHERE user_id IN (SELECT id FROM owners) AND ` + activeRegularGrant + ` RETURNING 1
	), packs AS (` + resetPackUsage + `
		WHERE user_id IN (SELECT id FROM owners) AND ` + activePackGrant + ` RETURNING 1
	) SELECT (SELECT count(*) FROM regular), (SELECT count(*) FROM packs)`
	return postgresinfra.RetryDeadlock(ctx, "reset_all_subscription_quotas", 0, func() (billing.QuotaResetResult, error) {
		now := store.calendar.Now()
		day, month := packWindows(now)
		var result billing.QuotaResetResult
		err := store.db.QueryRowContext(ctx, query, now, day, month, resetTotal).Scan(&result.Subscriptions, &result.CreditPacks)
		return result, err
	})
}

// IssueResetCards records one card per eligible grant at the instant of issuance.
// A targeted command derives the owner from the specified table and row.
// Site-wide issuance includes each active grant, even when one account owns
// several grants. Weekly cards require a weekly limit. The command key and
// grant identity prevent duplicate cards on an interrupted reply's retry. Deadlines
// keep the local time of issue on the corresponding day of the next month,
// using its last day when the day of issue does not occur in that month.
func (store *CreditPackStore) IssueResetCards(ctx context.Context, issuer int64, key string, input billing.ResetCardIssue) (int64, error) {
	if issuer <= 0 || key == "" || !input.Valid() {
		return 0, billing.ErrCreditPackInvalid
	}
	if input.CardType == "" {
		input.CardType = billing.ResetCardFull
	}
	regular := `SELECT user_id, 'subscription'::text AS kind, id AS grant_id FROM user_subscriptions WHERE ` + activeRegularGrant
	packs := `SELECT user_id, 'credit_pack'::text AS kind, id AS grant_id FROM credit_packs WHERE ` + activePackGrant
	if input.CardType == billing.ResetCardWeekly {
		regular += ` AND weekly_limit_usd>0`
		packs += ` AND weekly_limit>0`
	}
	targets := regular + ` UNION ALL ` + packs
	now := store.calendar.Now()
	lastDay := time.Date(now.Year(), now.Month()+2, 0, 0, 0, 0, 0, now.Location()).Day()
	expires := time.Date(now.Year(), now.Month()+1, min(now.Day(), lastDay),
		now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), now.Location())
	result, err := store.db.ExecContext(ctx, `WITH targets AS (`+targets+`)
		INSERT INTO subscription_quota_cards(user_id,kind,grant_id,issued_by,issue_key,reset_total,issued_at,expires_at,card_type)
		SELECT target.user_id,target.kind,target.grant_id,$4,$5,
			CASE WHEN target.kind='credit_pack' THEN $6 ELSE false END,$1,$7,$8
		FROM targets target JOIN users owner ON owner.id=target.user_id
		WHERE owner.deleted_at IS NULL AND ($2='all' OR target.kind=$2)
			AND ($3::bigint=0 OR target.grant_id=$3)
		ON CONFLICT (issued_by,issue_key,user_id,kind,grant_id) DO NOTHING`,
		now, input.Kind, input.GrantID, issuer, key, input.ResetTotal, expires, input.CardType)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ResetCards loads unspent cards for the authenticated owner, earliest deadline
// first. The catalog joins each target in its own namespace and retains the
// grant number if the display name is unavailable. Legacy shared records stay
// available to historical queries but cannot appear as usable cards.
func (store *CreditPackStore) ResetCards(ctx context.Context, userID int64) ([]billing.ResetCard, error) {
	rows, err := store.db.QueryContext(ctx, `
		SELECT card.id, card.kind, COALESCE(card.grant_id,0), COALESCE(pack.name,plan.name,''),
			card.card_type, card.reset_total, card.issued_at, card.expires_at
		FROM subscription_quota_cards card
		LEFT JOIN credit_packs pack ON card.kind='credit_pack' AND pack.id=card.grant_id AND pack.user_id=card.user_id
		LEFT JOIN user_subscriptions sub ON card.kind='subscription' AND sub.id=card.grant_id AND sub.user_id=card.user_id
		LEFT JOIN subscription_plans plan ON plan.id=sub.plan_id
		WHERE card.user_id=$1 AND card.used_at IS NULL AND card.issued_at <= $2 AND card.expires_at > $2
			AND card.kind IN ('subscription','credit_pack') AND card.grant_id>0
		ORDER BY card.expires_at, card.id`, userID, store.calendar.Now())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cards := make([]billing.ResetCard, 0)
	for rows.Next() {
		var card billing.ResetCard
		if err := rows.Scan(&card.ID, &card.Kind, &card.GrantID, &card.PlanName,
			&card.CardType, &card.ResetTotal, &card.IssuedAt, &card.ExpiresAt); err != nil {
			return nil, err
		}
		cards = append(cards, card)
	}
	return cards, rows.Err()
}

// UseResetCard spends a card only when at least one active grant has usage
// that its owner can recover. The payer lock serializes this change with
// settlement and other redemptions. Checking the deadline after acquiring that
// lock prevents a waiting request from using an expired card. The conditional
// claim and selected update share a transaction so another request cannot spend
// the same card twice, even when the response is lost. Only cards bound to
// one grant can be claimed; legacy shared identifiers are unavailable.
func (store *CreditPackStore) UseResetCard(ctx context.Context, userID, cardID int64) (billing.QuotaResetResult, error) {
	var result billing.QuotaResetResult
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockUsageBillingUser(ctx, tx, userID); err != nil {
		return result, err
	}
	now := store.calendar.Now()
	var card billing.ResetCard
	err = tx.QueryRowContext(ctx, `UPDATE subscription_quota_cards SET used_at=$1
		WHERE id=$2 AND user_id=$3 AND used_at IS NULL AND issued_at <= $1 AND expires_at > $1
			AND kind IN ('subscription','credit_pack') AND grant_id>0
		RETURNING kind, COALESCE(grant_id,0), card_type, reset_total`, now, cardID, userID).
		Scan(&card.Kind, &card.GrantID, &card.CardType, &card.ResetTotal)
	if errors.Is(err, sql.ErrNoRows) {
		return result, billing.ErrResetCardUnavailable
	}
	if err != nil {
		return result, err
	}
	if card.Kind == "subscription" {
		result.Subscriptions, err = resetUsedSubscriptions(ctx, tx, now, userID, card)
		if err != nil {
			return billing.QuotaResetResult{}, err
		}
	}
	if card.Kind == "credit_pack" {
		result.CreditPacks, err = resetUsedPacks(ctx, tx, now, userID, card)
		if err != nil {
			return billing.QuotaResetResult{}, err
		}
	}
	if result.Subscriptions == 0 && result.CreditPacks == 0 {
		return result, billing.ErrNoResettableUsage
	}
	if err := tx.Commit(); err != nil {
		return billing.QuotaResetResult{}, err
	}
	return result, nil
}

// resetUsedPacks applies a claimed card to one active credit pack.
// A period reset requires current usage under a positive limit and remaining
// lifetime credit. A card that restores lifetime credit can also recover a
// depleted grant or one whose earlier usage falls outside the current periods.
//
// A weekly card restarts only the seven-day period. Retaining the other reset
// markers lets outstanding reservations release their daily and monthly usage.
func resetUsedPacks(ctx context.Context, tx *sql.Tx, now time.Time, userID int64, card billing.ResetCard) (int64, error) {
	day, month := packWindows(now)
	query := resetPackUsage + ` WHERE ` + activePackGrant + `
		AND user_id=$5 AND id=$6 AND (
			($4 AND used>0) OR (used<total AND (
				(daily_limit>0 AND day_start >= $2 AND daily_used>0) OR
				(` + usedPackWeek + `) OR
				(monthly_limit>0 AND month_start >= $3 AND monthly_used>0)
			))
		)`
	args := []any{now, day, month, card.ResetTotal, userID, card.GrantID}
	if card.CardType == billing.ResetCardWeekly {
		query = resetPackWeek + ` WHERE ` + activePackGrant + `
			AND user_id=$2 AND id=$3 AND used<total AND ` + usedPackWeek
		args = []any{now, userID, card.GrantID}
	}
	updated, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return updated.RowsAffected()
}

// resetUsedSubscriptions checks locked regular grants with the settlement
// window rules. Persisted amounts can describe an earlier period, and expiry
// can also prevent an automatic refresh. Only effective usage against a finite
// allowance justifies spending a card. The caller owns the payer lock and transaction.
// The stored grant identifier is matched together with its owner, so another
// purchase of the same plan cannot be selected. Returning zero leaves the
// caller responsible for rolling back its card claim.
func resetUsedSubscriptions(ctx context.Context, tx *sql.Tx, now time.Time, userID int64, card billing.ResetCard) (int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, starts_at, expires_at,
		daily_window_start, weekly_window_start, monthly_window_start,
		daily_limit_usd, weekly_limit_usd, monthly_limit_usd, daily_usage_usd, weekly_usage_usd, monthly_usage_usd
		FROM user_subscriptions WHERE `+activeRegularGrant+`
		AND user_id=$2 AND id=$3 FOR UPDATE`, now, userID, card.GrantID)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var grant billing.SettlementSubscription
		if err := rows.Scan(&grant.ID, &grant.StartsAt, &grant.ExpiresAt,
			&grant.DailyWindowStart, &grant.WeeklyWindowStart, &grant.MonthlyWindowStart,
			&grant.DailyLimitUSD, &grant.WeeklyLimitUSD, &grant.MonthlyLimitUSD,
			&grant.DailyUsageUSD, &grant.WeeklyUsageUSD, &grant.MonthlyUsageUSD); err != nil {
			return 0, err
		}
		grant = billing.NormalizeSettlementSubscription(grant, now)
		weekly := billing.PositiveSubscriptionLimit(grant.WeeklyLimitUSD) && grant.WeeklyUsageUSD > 0
		other := (billing.PositiveSubscriptionLimit(grant.DailyLimitUSD) && grant.DailyUsageUSD > 0) ||
			(billing.PositiveSubscriptionLimit(grant.MonthlyLimitUSD) && grant.MonthlyUsageUSD > 0)
		if weekly || (card.CardType == billing.ResetCardFull && other) {
			ids = append(ids, grant.ID)
		}
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return 0, err
	}
	windowStart, _ := packWindows(now)
	query := resetRegularUsage
	if card.CardType == billing.ResetCardWeekly {
		query = `UPDATE user_subscriptions SET weekly_usage_usd=0, weekly_window_start=$2, updated_at=$1`
		windowStart = now
	}
	updated, err := tx.ExecContext(ctx, query+` WHERE user_id=$3 AND id=ANY($4)`, now, windowStart, userID, pq.Array(ids))
	if err != nil {
		return 0, err
	}
	return updated.RowsAffected()
}
