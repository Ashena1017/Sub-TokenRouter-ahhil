package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// credit_packs.go serializes purchases, assignments and usage against the same
// recipient row. Issuance takes the plan lock next, so buyers and administrators
// compete for the same last copy. An administrator can issue an unlisted plan
// but cannot bypass its group validation, current revision or issuance ceiling.
//
// Usage reads issued terms independently of plan edits. A revoked grant remains
// visible to its recipient and still counts toward issuance. Automatic funding
// skips revoked rows and records each window's start and reset sequence on the
// allocation so late refunds cannot erase spending that followed a reset.
// The week advances by 168 elapsed hours from activation or a manual reset,
// independently of calendar changes and the time of the next request.

const (
	// These fragments share the same pack alias, request time and calendar
	// parameters across the catalog, administrator records and funding queries.
	packGroupNames = `ARRAY(SELECT COALESCE(g.name, '#' || selected.id::text)
		FROM unnest(p.group_ids) WITH ORDINALITY AS selected(id, position)
		LEFT JOIN groups g ON g.id=selected.id AND g.deleted_at IS NULL ORDER BY selected.position)`
	packWindowUsage = `CROSS JOIN LATERAL (SELECT
		CASE WHEN p.day_start >= $3 THEN p.daily_used ELSE 0 END AS daily,
		date_bin(INTERVAL '168 hours', GREATEST($2, COALESCE(p.week_start,p.starts_at)),
			COALESCE(p.week_start,p.starts_at)) AS week_start,
		CASE WHEN p.week_start + INTERVAL '168 hours' > $2 THEN p.weekly_used ELSE 0 END AS weekly,
		CASE WHEN p.month_start >= $4 THEN p.monthly_used ELSE 0 END AS monthly) w`
	packAvailable = `CASE WHEN p.revoked_at IS NULL AND p.starts_at <= $2 AND p.expires_at > $2 THEN
		LEAST(p.total-p.used,NULLIF(p.daily_limit,0)-w.daily,NULLIF(p.weekly_limit,0)-w.weekly,
			NULLIF(p.monthly_limit,0)-w.monthly) ELSE 0 END`
)

type CreditPackStore struct {
	db       *sql.DB
	calendar timezone.Calendar
}

func NewCreditPackStore(db *sql.DB, calendar timezone.Calendar) *CreditPackStore {
	return &CreditPackStore{db: db, calendar: calendar}
}

// Plans includes unlisted and orphaned offers for administrators. Buyers see
// sold-out offers but cannot select plans that refer to deleted groups.
func (store *CreditPackStore) Plans(ctx context.Context, userID int64) ([]billing.CreditPackPlan, error) {
	rows, err := store.db.QueryContext(ctx, `
		SELECT p.id,p.revision,p.name,p.price,p.total,p.daily_limit,p.weekly_limit,p.monthly_limit,p.validity_days,
			p.purchase_limit,p.issuance_limit,p.issued,p.enabled,p.group_ids,`+packGroupNames+`,
			(SELECT count(*) FROM credit_packs c WHERE c.plan_id=p.id AND c.user_id=$1 AND c.assigned_by IS NULL)
		FROM credit_pack_plans p WHERE $1=0 OR (p.enabled AND cardinality(p.group_ids)=
			(SELECT count(*) FROM groups WHERE id=ANY(p.group_ids) AND deleted_at IS NULL)) ORDER BY p.id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	plans := make([]billing.CreditPackPlan, 0)
	for rows.Next() {
		var plan billing.CreditPackPlan
		if err := rows.Scan(&plan.ID, &plan.Revision, &plan.Name, &plan.Price, &plan.Total,
			&plan.DailyLimit, &plan.WeeklyLimit, &plan.MonthlyLimit, &plan.ValidityDays,
			&plan.PurchaseLimit, &plan.IssuanceLimit, &plan.Issued, &plan.Enabled,
			pq.Array(&plan.GroupIDs), pq.Array(&plan.GroupNames), &plan.Purchased); err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	return plans, rows.Err()
}

// Save checks the revision and issuance floor in the write statement. Unlisting
// can retain a deleted group ID so it cannot silently widen the plan's scope.
func (store *CreditPackStore) Save(ctx context.Context, plan billing.CreditPackPlan) (int64, error) {
	validGroups := `cardinality($9::bigint[])=(SELECT count(*) FROM groups WHERE id=ANY($9) AND deleted_at IS NULL)`
	query := `INSERT INTO credit_pack_plans (name,price,total,daily_limit,monthly_limit,validity_days,purchase_limit,enabled,group_ids,issuance_limit,weekly_limit)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9::bigint[],$10,$11 WHERE ` + validGroups
	args := []any{
		plan.Name, plan.Price, plan.Total, plan.DailyLimit, plan.MonthlyLimit, plan.ValidityDays,
		plan.PurchaseLimit, plan.Enabled, pq.Array(plan.GroupIDs), plan.IssuanceLimit, plan.WeeklyLimit,
	}
	if plan.ID > 0 {
		query = `UPDATE credit_pack_plans SET name=$1, price=$2, total=$3, daily_limit=$4, monthly_limit=$5,
			validity_days=$6, purchase_limit=$7, enabled=$8, group_ids=$9, revision=revision+1, updated_at=now(),
			issuance_limit=$10, weekly_limit=$11 WHERE id=$12 AND revision=$13 AND ($10=0 OR $10>=issued)
			AND ((NOT $8 AND group_ids=$9) OR ` + validGroups + `)`
		args = append(args, plan.ID, plan.Revision)
	}
	query += ` RETURNING id`
	var id int64
	err := store.db.QueryRowContext(ctx, query, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if plan.ID > 0 {
			return 0, billing.ErrCreditPackChanged
		}
		return 0, billing.ErrCreditPackGroup
	}
	return id, err
}

// Purchase requests a paid grant at the selected plan's default duration.
// The buyer cannot supply an administrator identity or override the terms.
func (store *CreditPackStore) Purchase(ctx context.Context, userID int64, input billing.CreditPackPurchase) (int64, error) {
	return store.issue(ctx, userID, input, 0, 0)
}

// Assign scopes the retry key to the issuer. The leading character falls
// outside the purchase key alphabet, keeping free grants distinct from payments
// even when both callers choose the same request key for the same recipient.
func (store *CreditPackStore) Assign(ctx context.Context, adminID int64, key string, input billing.CreditPackAssignment) (int64, error) {
	if adminID <= 0 || input.ValidityDays <= 0 {
		return 0, billing.ErrCreditPackInvalid
	}
	request := billing.CreditPackPurchase{
		PlanID: input.PlanID, Revision: input.Revision, PurchaseID: "@" + strconv.FormatInt(adminID, 10) + ":" + key,
	}
	return store.issue(ctx, input.UserID, request, adminID, input.ValidityDays)
}

// issue serializes both grant sources under the recipient lock. A replay must
// match the original plan, revision and duration override, even after a later
// validity adjustment. The plan lock then serializes the global issuance check
// across recipients. A paid grant requires a successful debit and counts prior
// purchases across all revisions. A manual grant skips both steps and stores
// its issuer together with the issued terms in the same transaction. The
// credit_pack_purchase_usage_after_insert database trigger records paid purchases
// in usage_logs; a failed event insertion rolls back the debit and issued grant.
func (store *CreditPackStore) issue(ctx context.Context, userID int64, input billing.CreditPackPurchase, adminID int64, overrideDays int) (int64, error) {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockUsageBillingUser(ctx, tx, userID); err != nil {
		return 0, err
	}
	var id, planID, revision int64
	var priorDays int
	err = tx.QueryRowContext(ctx, `SELECT id,plan_id,revision,COALESCE(assignment_days,0)
		FROM credit_packs WHERE user_id=$1 AND purchase_id=$2`,
		userID, input.PurchaseID).Scan(&id, &planID, &revision, &priorDays)
	if err == nil {
		if planID != input.PlanID || revision != input.Revision || priorDays != overrideDays {
			return 0, billing.ErrCreditPackChanged
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	var days int
	var atLimit, soldOut bool
	err = tx.QueryRowContext(ctx, `
		SELECT validity_days, issuance_limit>0 AND issued>=issuance_limit, NOT $4 AND purchase_limit>0 AND purchase_limit <=
			(SELECT count(*) FROM credit_packs WHERE user_id=$1 AND plan_id=p.id AND assigned_by IS NULL)
		FROM credit_pack_plans p WHERE id=$2 AND revision=$3 AND (enabled OR $4)
		AND cardinality(group_ids)=(SELECT count(*) FROM groups WHERE id=ANY(p.group_ids) AND deleted_at IS NULL)
		FOR UPDATE OF p`, userID, input.PlanID, input.Revision, adminID > 0).Scan(&days, &soldOut, &atLimit)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, billing.ErrCreditPackChanged
	}
	if err != nil {
		return 0, err
	}
	if atLimit {
		return 0, billing.ErrCreditPackLimit
	}
	if soldOut {
		return 0, billing.ErrCreditPackSoldOut
	}
	if adminID > 0 {
		days = overrideDays
	}
	now := store.calendar.Now()
	day, month := packWindows(now)
	// Require a returned balance for every purchase. Assignments never execute
	// a wallet update, including when the recipient already has a negative balance.
	err = tx.QueryRowContext(ctx, `
		WITH charged AS (
			UPDATE users u SET balance=u.balance-p.price, updated_at=now()
			FROM credit_pack_plans p WHERE $8::bigint=0 AND u.id=$1 AND p.id=$2 AND u.balance>=p.price AND u.deleted_at IS NULL
			RETURNING u.balance
		)
		INSERT INTO credit_packs(user_id,plan_id,revision,purchase_id,name,price,balance_after,total,daily_limit,
			weekly_limit,monthly_limit,group_ids,starts_at,expires_at,day_start,week_start,month_start,assigned_by,assignment_days)
		SELECT $1,p.id,p.revision,$3,p.name,CASE WHEN $8=0 THEN p.price ELSE 0 END,(SELECT balance FROM charged),
			p.total,p.daily_limit,p.weekly_limit,p.monthly_limit,p.group_ids,$4,$5,$6,$4,$7,NULLIF($8,0),NULLIF($9::integer,0)
		FROM credit_pack_plans p WHERE p.id=$2 AND ($8<>0 OR EXISTS(SELECT 1 FROM charged)) RETURNING id`,
		userID, input.PlanID, input.PurchaseID, now, now.AddDate(0, 0, days), day, month, adminID, overrideDays).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, billing.ErrInsufficientBalance
	}
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE credit_pack_plans SET issued=issued+1 WHERE id=$1`, input.PlanID); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (store *CreditPackStore) Owned(ctx context.Context, userID int64) ([]billing.CreditPack, error) {
	return readCreditPacks(ctx, store.db, userID, nil, store.calendar.Now(), false)
}

// AvailableCreditPacks accepts the final group for consumption and a set of
// candidate groups for a composite model listing. Empty scope grants no credit.
func (store *CreditPackStore) AvailableCreditPacks(ctx context.Context, userID int64, groupIDs ...int64) ([]billing.CreditPack, error) {
	if userID <= 0 || len(groupIDs) == 0 {
		return nil, nil
	}
	for _, groupID := range groupIDs {
		if groupID <= 0 {
			return nil, nil
		}
	}
	return readCreditPacks(ctx, store.db, userID, groupIDs, store.calendar.Now(), false)
}

func packWindows(now time.Time) (time.Time, time.Time) {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return day, day.AddDate(0, 0, 1-day.Day())
}

// readCreditPacks includes all historical grants for the owner when no group
// is supplied. A funding query instead restricts rows to currently active
// grants matching one of the supplied groups and discards exhausted windows.
// Settlement requests row locks in the same expiry order used for debiting.
// Catalog reads expose the source but omit the administrator's identity, which
// belongs to the administrator records endpoint.
func readCreditPacks(ctx context.Context, db postgresinfra.Queryer, userID int64, groupIDs []int64, now time.Time, lock bool) ([]billing.CreditPack, error) {
	day, month := packWindows(now)
	args := []any{userID, now, day, month}
	columns := `p.name,p.price,p.group_ids,` + packGroupNames
	filter := ` ORDER BY p.id DESC`
	if len(groupIDs) > 0 {
		columns = `''::text,0,'{}'::bigint[],'{}'::text[]`
		filter = ` AND p.revoked_at IS NULL AND p.starts_at <= $2 AND p.expires_at > $2 AND p.used < p.total
			AND (cardinality(p.group_ids)=0 OR p.group_ids && $5::bigint[]) ORDER BY p.expires_at,p.id`
		args = append(args, pq.Array(groupIDs))
	}
	if lock {
		filter += ` FOR UPDATE OF p`
	}
	rows, err := db.QueryContext(ctx, `
		SELECT p.id,p.plan_id,p.starts_at,p.expires_at,p.total,p.used,p.daily_limit,p.weekly_limit,p.monthly_limit,
			w.daily,w.weekly,w.monthly,w.week_start,p.weekly_reset_epoch,`+packAvailable+`,
			p.assigned_by IS NOT NULL,p.revoked_at,p.reset_epoch,
			`+columns+` FROM credit_packs p `+packWindowUsage+`
		WHERE p.user_id=$1`+filter, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	packs := make([]billing.CreditPack, 0)
	for rows.Next() {
		var pack billing.CreditPack
		if err := rows.Scan(&pack.ID, &pack.PlanID, &pack.StartsAt, &pack.ExpiresAt, &pack.Total, &pack.Used,
			&pack.DailyLimit, &pack.WeeklyLimit, &pack.MonthlyLimit, &pack.DailyUsed, &pack.WeeklyUsed, &pack.MonthlyUsed,
			&pack.WeekStart, &pack.WeeklyResetEpoch, &pack.Available,
			&pack.Granted, &pack.RevokedAt, &pack.ResetEpoch,
			&pack.Name, &pack.Price, pq.Array(&pack.GroupIDs), pq.Array(&pack.GroupNames)); err != nil {
			return nil, err
		}
		nextWeek := pack.WeekStart.Add(billing.SubscriptionWeeklyWindow)
		if pack.WeeklyLimit > 0 && pack.RevokedAt == nil && nextWeek.Before(pack.ExpiresAt) {
			pack.WeeklyResetAt = &nextWeek
		}
		if len(groupIDs) == 0 || pack.Available > 0 {
			packs = append(packs, pack)
		}
	}
	return packs, rows.Err()
}

// allocateCreditPacks debits eligible grants in the caller's settlement transaction.
// The plan returns any uncovered cost on its original pricing basis for the
// remaining funding sources. A debit advances elapsed windows and includes its
// own charge in each counter.
//
// Each pack has its own seven-day schedule. The allocation records the effective
// week read under the row lock so both the debit and any subsequent release use
// the same start, even when settlement follows several weeks of inactivity.
func allocateCreditPacks(ctx context.Context, tx *sql.Tx, cmd *billing.UsageBillingCommand, now time.Time, amount float64) (float64, float64, []billing.BillingAllocation, error) {
	if cmd.APIKeyBillingMode != billing.APIKeyBillingModeAuto || cmd.UserID <= 0 || cmd.GroupID == nil || *cmd.GroupID <= 0 || amount <= 0 {
		return amount, 0, nil, nil
	}
	rate := 1.0
	if billing.UsesBaseAmount(cmd) {
		rate = billing.NonNegativeRate(cmd.BalanceRateMultiplier)
	}
	if rate == 0 {
		return amount, 0, nil, nil
	}
	packs, err := readCreditPacks(ctx, tx, cmd.UserID, []int64{*cmd.GroupID}, now, true)
	if err != nil || len(packs) == 0 {
		return amount, 0, nil, err
	}
	day, month := packWindows(now)
	plan, err := billing.AllocateCreditPacks(packs, amount, rate, day, month)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, allocation := range plan.Allocations {
		_, err := tx.ExecContext(ctx, `UPDATE credit_packs SET used=used+$1,
			daily_used=CASE WHEN day_start < $2 THEN 0 ELSE daily_used END + $1,
			weekly_used=CASE WHEN week_start=$5 THEN weekly_used ELSE 0 END + $1,
			monthly_used=CASE WHEN month_start < $3 THEN 0 ELSE monthly_used END + $1,
			day_start=GREATEST(day_start,$2),week_start=$5,month_start=GREATEST(month_start,$3) WHERE id=$4`,
			allocation.AmountUSD, day, month, allocation.CreditPackID, time.UnixMicro(allocation.PackWeek))
		if err != nil {
			return 0, 0, nil, err
		}
	}
	return plan.Remaining, plan.SubscriptionAmount, plan.Allocations, nil
}

// releaseCreditPack refunds counters that still include the reservation. Day
// and month share a reset sequence. A weekly card advances a separate sequence
// so the old reservation can still be released from the other periods, even
// when the reset and reservation share a timestamp.
//
// The lifetime counter accepts releases until a reset restores the grant's
// total credit. Revocation prevents new spending but still permits release of
// an outstanding reservation.
func releaseCreditPack(ctx context.Context, tx *sql.Tx, userID int64, allocation billing.BillingAllocation) error {
	result, err := tx.ExecContext(ctx, `UPDATE credit_packs SET
		used=used-CASE WHEN total_reset_epoch<=$6 THEN refund.amount ELSE 0 END,
		daily_used=daily_used-CASE WHEN reset_epoch=$6 AND day_start=to_timestamp($2) THEN refund.amount ELSE 0 END,
		weekly_used=weekly_used-CASE WHEN week_start=$7 AND weekly_reset_epoch=$8 THEN refund.amount ELSE 0 END,
		monthly_used=monthly_used-CASE WHEN reset_epoch=$6 AND month_start=to_timestamp($3) THEN refund.amount ELSE 0 END
		FROM (SELECT $1::numeric(22,10) AS amount) refund
		WHERE id=$4 AND user_id=$5`, allocation.AmountUSD,
		allocation.PackDay, allocation.PackMonth, allocation.CreditPackID, userID, allocation.PackEpoch,
		time.UnixMicro(allocation.PackWeek), allocation.PackWeekEpoch)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return billing.ErrSubscriptionNotFound
	}
	return err
}
