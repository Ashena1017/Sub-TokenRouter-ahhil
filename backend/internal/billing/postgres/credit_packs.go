package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// credit_packs.go serializes purchases and usage against the same payer row.
// Sales lock the plan next, so its issuance counter and the buyer's balance
// commit together. Usage reads purchased terms independently of plan edits.

const (
	packGroupNames = `ARRAY(SELECT COALESCE(g.name, '#' || selected.id::text)
		FROM unnest(p.group_ids) WITH ORDINALITY AS selected(id, position)
		LEFT JOIN groups g ON g.id=selected.id AND g.deleted_at IS NULL ORDER BY selected.position)`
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
		SELECT p.id,p.revision,p.name,p.price,p.total,p.daily_limit,p.monthly_limit,p.validity_days,
			p.purchase_limit,p.issuance_limit,p.issued,p.enabled,p.group_ids,`+packGroupNames+`,
			(SELECT count(*) FROM credit_packs c WHERE c.plan_id=p.id AND c.user_id=$1)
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
			&plan.DailyLimit, &plan.MonthlyLimit, &plan.ValidityDays, &plan.PurchaseLimit, &plan.IssuanceLimit, &plan.Issued, &plan.Enabled,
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
	query := `INSERT INTO credit_pack_plans (name,price,total,daily_limit,monthly_limit,validity_days,purchase_limit,enabled,group_ids,issuance_limit)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9::bigint[],$10 WHERE ` + validGroups
	args := []any{
		plan.Name, plan.Price, plan.Total, plan.DailyLimit, plan.MonthlyLimit, plan.ValidityDays,
		plan.PurchaseLimit, plan.Enabled, pq.Array(plan.GroupIDs), plan.IssuanceLimit,
	}
	if plan.ID > 0 {
		query = `UPDATE credit_pack_plans SET name=$1, price=$2, total=$3, daily_limit=$4, monthly_limit=$5,
			validity_days=$6, purchase_limit=$7, enabled=$8, group_ids=$9, revision=revision+1, updated_at=now(),
			issuance_limit=$10 WHERE id=$11 AND revision=$12 AND ($10=0 OR $10>=issued)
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

// Purchase locks the payer before looking up retries and counting personal
// purchases. The plan lock serializes issuance across distinct payers.
func (store *CreditPackStore) Purchase(ctx context.Context, userID int64, input billing.CreditPackPurchase) (int64, error) {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockUsageBillingUser(ctx, tx, userID); err != nil {
		return 0, err
	}
	var id, planID, revision int64
	err = tx.QueryRowContext(ctx, `SELECT id,plan_id,revision FROM credit_packs WHERE user_id=$1 AND purchase_id=$2`,
		userID, input.PurchaseID).Scan(&id, &planID, &revision)
	if err == nil {
		if planID != input.PlanID || revision != input.Revision {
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
		SELECT validity_days, issuance_limit>0 AND issued>=issuance_limit, purchase_limit>0 AND purchase_limit <=
			(SELECT count(*) FROM credit_packs WHERE user_id=$1 AND plan_id=p.id)
		FROM credit_pack_plans p WHERE id=$2 AND revision=$3 AND enabled
		AND cardinality(group_ids)=(SELECT count(*) FROM groups WHERE id=ANY(p.group_ids) AND deleted_at IS NULL)
		FOR UPDATE OF p`, userID, input.PlanID, input.Revision).Scan(&days, &soldOut, &atLimit)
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
	now := store.calendar.Now()
	day, month := packWindows(now)
	err = tx.QueryRowContext(ctx, `
		WITH charged AS (
			UPDATE users u SET balance=u.balance-p.price, updated_at=now()
			FROM credit_pack_plans p WHERE u.id=$1 AND p.id=$2 AND u.balance>=p.price AND u.deleted_at IS NULL
			RETURNING u.balance
		)
		INSERT INTO credit_packs(user_id,plan_id,revision,purchase_id,name,price,balance_after,total,daily_limit,
			monthly_limit,group_ids,starts_at,expires_at,day_start,month_start)
		SELECT $1,p.id,p.revision,$3,p.name,p.price,charged.balance,p.total,p.daily_limit,p.monthly_limit,
			p.group_ids,$4,$5,$6,$7 FROM credit_pack_plans p CROSS JOIN charged WHERE p.id=$2 RETURNING id`,
		userID, input.PlanID, input.PurchaseID, now, now.AddDate(0, 0, days), day, month).Scan(&id)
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

func readCreditPacks(ctx context.Context, db postgresinfra.Queryer, userID int64, groupIDs []int64, now time.Time, lock bool) ([]billing.CreditPack, error) {
	day, month := packWindows(now)
	args := []any{userID, now, day, month}
	columns := `p.name,p.price,p.group_ids,` + packGroupNames
	filter := ` ORDER BY p.id DESC`
	if len(groupIDs) > 0 {
		columns = `''::text,0,'{}'::bigint[],'{}'::text[]`
		filter = ` AND p.starts_at <= $2 AND p.expires_at > $2 AND p.used < p.total
			AND (cardinality(p.group_ids)=0 OR p.group_ids && $5::bigint[]) ORDER BY p.expires_at,p.id`
		args = append(args, pq.Array(groupIDs))
	}
	if lock {
		filter += ` FOR UPDATE OF p`
	}
	rows, err := db.QueryContext(ctx, `
		SELECT p.id,p.plan_id,p.starts_at,p.expires_at,p.total,p.used,p.daily_limit,p.monthly_limit,
			w.daily,w.monthly,CASE WHEN p.starts_at <= $2 AND p.expires_at > $2 THEN
			LEAST(p.total-p.used,NULLIF(p.daily_limit,0)-w.daily,NULLIF(p.monthly_limit,0)-w.monthly) ELSE 0 END,
			`+columns+` FROM credit_packs p CROSS JOIN LATERAL (SELECT
			CASE WHEN p.day_start >= $3 THEN p.daily_used ELSE 0 END AS daily,
			CASE WHEN p.month_start >= $4 THEN p.monthly_used ELSE 0 END AS monthly) w
		WHERE p.user_id=$1`+filter, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	packs := make([]billing.CreditPack, 0)
	for rows.Next() {
		var pack billing.CreditPack
		if err := rows.Scan(&pack.ID, &pack.PlanID, &pack.StartsAt, &pack.ExpiresAt, &pack.Total, &pack.Used,
			&pack.DailyLimit, &pack.MonthlyLimit, &pack.DailyUsed, &pack.MonthlyUsed, &pack.Available,
			&pack.Name, &pack.Price, pq.Array(&pack.GroupIDs), pq.Array(&pack.GroupNames)); err != nil {
			return nil, err
		}
		if len(groupIDs) == 0 || pack.Available > 0 {
			packs = append(packs, pack)
		}
	}
	return packs, rows.Err()
}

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
			monthly_used=CASE WHEN month_start < $3 THEN 0 ELSE monthly_used END + $1,
			day_start=GREATEST(day_start,$2),month_start=GREATEST(month_start,$3) WHERE id=$4`,
			allocation.AmountUSD, day, month, allocation.CreditPackID)
		if err != nil {
			return 0, 0, nil, err
		}
	}
	return plan.Remaining, plan.SubscriptionAmount, plan.Allocations, nil
}

func releaseCreditPack(ctx context.Context, tx *sql.Tx, userID int64, allocation billing.BillingAllocation) error {
	result, err := tx.ExecContext(ctx, `UPDATE credit_packs SET used=used-refund.amount,
		daily_used=daily_used-CASE WHEN day_start=to_timestamp($2) THEN refund.amount ELSE 0 END,
		monthly_used=monthly_used-CASE WHEN month_start=to_timestamp($3) THEN refund.amount ELSE 0 END
		FROM (SELECT $1::numeric(22,10) AS amount) refund
		WHERE id=$4 AND user_id=$5`, allocation.AmountUSD,
		allocation.PackDay, allocation.PackMonth, allocation.CreditPackID, userID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return billing.ErrSubscriptionNotFound
	}
	return err
}
