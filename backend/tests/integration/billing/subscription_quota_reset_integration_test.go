//go:build integration

package billing_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpostgres "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// subscription_quota_reset_integration_test.go exercises both grant families
// in the migrated billing database. A clock beyond ordinary fixture lifetimes
// isolates the site-wide commands and makes the last day of February an exact
// redemption deadline in the configured zone.

// TestCreditPackQuotaResets issues site-wide and targeted cards across two
// accounts. It checks recipient deduplication, month-end expiry, competing
// claims, empty resets and the separate lifetime permission against stored usage.
func TestCreditPackQuotaResets(t *testing.T) {
	ctx := t.Context()
	zone := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2299, 1, 31, 1, 5, 0, 0, zone)
	calendar := timezone.NewCalendarWithClock(zone, func() time.Time { return now })
	store := billingpostgres.NewCreditPackStore(integrationDB, calendar)
	service := billing.CreditPacks{Store: store}
	admin, _ := packBuyer(t, 0)
	owner, _ := packBuyer(t, 30)
	other, _ := packBuyer(t, 0)
	planID, err := service.Save(ctx, billing.CreditPackPlan{
		CreditPackTerms: billing.CreditPackTerms{Name: "Test", Price: 5, Total: 10, DailyLimit: 4, MonthlyLimit: 8},
		ValidityDays:    45, Enabled: true,
	})
	require.NoError(t, err)
	packID, err := service.Purchase(ctx, owner, billing.CreditPackPurchase{PlanID: planID, Revision: 1, PurchaseID: uuid.NewString()})
	require.NoError(t, err)
	assignment := billing.CreditPackAssignment{UserID: other, PlanID: planID, Revision: 1, ValidityDays: 45}
	otherID, err := service.Assign(ctx, admin, uuid.NewString(), assignment)
	require.NoError(t, err)
	revoked, err := service.Assign(ctx, admin, uuid.NewString(), assignment)
	require.NoError(t, err)
	require.NoError(t, service.Manage(ctx, revoked, billing.CreditPackChange{Action: "revoke"}))
	_, err = integrationDB.ExecContext(ctx, `UPDATE credit_packs SET daily_used=2,monthly_used=3,used=4 WHERE plan_id=$1`, planID)
	require.NoError(t, err)
	client := testEntClient(t)
	regularPlan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), Price: 2, ValidityDays: 45, ValidityUnit: "day"})
	day := calendar.StartOfDay(now)
	regular := mustCreateSubscription(t, client, &billing.UserSubscription{
		UserID: owner, PlanID: regularPlan.ID, StartsAt: day, ExpiresAt: now.AddDate(0, 0, 45),
		DailyLimitUSD: float64Ptr(5), DailyUsageUSD: 3, DailyWindowStart: &day,
	})
	for _, status := range []string{"suspended", "pending", "expired"} {
		userID, _ := packBuyer(t, 0)
		grant := &billing.UserSubscription{UserID: userID, PlanID: regularPlan.ID, Status: status, StartsAt: day, ExpiresAt: now.AddDate(0, 0, 45)}
		if status == "pending" {
			grant.StartsAt = now.Add(time.Hour)
		}
		if status == "expired" {
			grant.ExpiresAt = now
		}
		mustCreateSubscription(t, client, grant)
	}
	batch := billing.ResetCardIssue{Confirm: true, Kind: "all"}
	key := uuid.NewString()
	issued, err := store.IssueResetCards(ctx, admin, key, batch)
	require.NoError(t, err)
	require.Equal(t, int64(2), issued)
	issued, err = store.IssueResetCards(ctx, admin, key, batch)
	require.NoError(t, err)
	require.Zero(t, issued)
	cards, err := store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Len(t, cards, 1)
	require.Equal(t, billing.ResetCardFull, cards[0].CardType)
	deadline := time.Date(2299, 2, 28, 1, 5, 0, 0, zone)
	require.True(t, deadline.Equal(cards[0].ExpiresAt))
	_, err = store.UseResetCard(ctx, other, cards[0].ID)
	require.ErrorIs(t, err, billing.ErrResetCardUnavailable)
	target := billing.ResetCardIssue{Confirm: true, Kind: "credit_pack", GrantID: packID, ResetTotal: true}
	issued, err = store.IssueResetCards(ctx, admin, uuid.NewString(), target)
	require.NoError(t, err)
	require.Equal(t, int64(1), issued)
	cards, err = store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Len(t, cards, 2)
	require.Equal(t, packID, cards[1].GrantID)
	require.Equal(t, "Test", cards[1].PlanName)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, useErr := store.UseResetCard(ctx, owner, cards[1].ID)
			results <- useErr
		}()
	}
	first, second := <-results, <-results
	require.True(t, first == nil && errors.Is(second, billing.ErrResetCardUnavailable) ||
		second == nil && errors.Is(first, billing.ErrResetCardUnavailable), "%v, %v", first, second)
	result, err := store.UseResetCard(ctx, owner, cards[0].ID)
	require.NoError(t, err)
	require.Equal(t, billing.QuotaResetResult{Subscriptions: 1}, result)
	issued, err = store.IssueResetCards(ctx, admin, uuid.NewString(), billing.ResetCardIssue{Confirm: true, Kind: "subscription", GrantID: regular.ID})
	require.NoError(t, err)
	require.Equal(t, int64(1), issued)
	cards, err = store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Len(t, cards, 1)
	_, err = store.UseResetCard(ctx, owner, cards[0].ID)
	require.ErrorIs(t, err, billing.ErrNoResettableUsage)
	remaining, err := store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Equal(t, cards, remaining)
	_, err = integrationDB.ExecContext(ctx, `UPDATE user_subscriptions SET daily_usage_usd=1,weekly_usage_usd=2,monthly_usage_usd=3 WHERE id=$1`, regular.ID)
	require.NoError(t, err)
	result, err = store.ResetAllQuotas(ctx, false)
	require.NoError(t, err)
	require.Equal(t, billing.QuotaResetResult{Subscriptions: 1, CreditPacks: 2}, result)
	var valid bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_usage_usd=0 AND weekly_usage_usd=0 AND monthly_usage_usd=0
		AND daily_window_start=$2 AND weekly_window_start=$2 AND monthly_window_start=$2 FROM user_subscriptions WHERE id=$1`, regular.ID, day).Scan(&valid))
	require.True(t, valid)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT used=4 AND daily_used=0 AND monthly_used=0 AND reset_epoch=1 AND total_reset_epoch=0
		FROM credit_packs WHERE id=$1`, otherID).Scan(&valid))
	require.True(t, valid)
	result, err = store.ResetAllQuotas(ctx, true)
	require.NoError(t, err)
	require.Equal(t, int64(2), result.CreditPacks)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT used=0 AND reset_epoch=2 AND total_reset_epoch=2 FROM credit_packs WHERE id=$1`, otherID).Scan(&valid))
	require.True(t, valid)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT used=4 AND daily_used=2 AND reset_epoch=0 FROM credit_packs WHERE id=$1`, revoked).Scan(&valid))
	require.True(t, valid)
	now = deadline
	_, err = store.UseResetCard(ctx, owner, cards[0].ID)
	require.ErrorIs(t, err, billing.ErrResetCardUnavailable)
	cards, err = store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Empty(t, cards)
}

// TestCreditPackWeeklyCards distinguishes card effects from grant scope. An
// account with both grant kinds gets one weekly card, an uncapped owner none.
func TestCreditPackWeeklyCards(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2301, 3, 16, 8, 0, 0, 0, time.UTC)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	store := billingpostgres.NewCreditPackStore(integrationDB, calendar)
	service := billing.CreditPacks{Store: store}
	admin, _ := packBuyer(t, 0)
	owner, _ := packBuyer(t, 20)
	other, _ := packBuyer(t, 20)
	issuePack := func(userID int64, weekly float64) int64 {
		t.Helper()
		planID, err := service.Save(ctx, billing.CreditPackPlan{
			CreditPackTerms: billing.CreditPackTerms{Name: "Week", Price: 5, Total: 10, DailyLimit: 4, WeeklyLimit: weekly, MonthlyLimit: 8},
			ValidityDays:    45, Enabled: true,
		})
		require.NoError(t, err)
		packID, err := service.Purchase(ctx, userID, billing.CreditPackPurchase{PlanID: planID, Revision: 1, PurchaseID: uuid.NewString()})
		require.NoError(t, err)
		return packID
	}
	packID := issuePack(owner, 6)
	uncapped := issuePack(other, 0)
	client := testEntClient(t)
	plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), Price: 2, ValidityDays: 45, ValidityUnit: "day"})
	day := calendar.StartOfDay(now)
	regular := mustCreateSubscription(t, client, &billing.UserSubscription{
		UserID: owner, PlanID: plan.ID, StartsAt: day, ExpiresAt: now.AddDate(0, 0, 45),
		DailyLimitUSD: float64Ptr(5), DailyUsageUSD: 1, DailyWindowStart: &day,
		WeeklyLimitUSD: float64Ptr(6), WeeklyUsageUSD: 2, WeeklyWindowStart: &day,
		MonthlyLimitUSD: float64Ptr(8), MonthlyUsageUSD: 3, MonthlyWindowStart: &day,
	})
	_, err := integrationDB.ExecContext(ctx, `UPDATE credit_packs SET daily_used=1, weekly_used=2, monthly_used=3, used=4 WHERE id=$1`, packID)
	require.NoError(t, err)
	issued, err := store.IssueResetCards(ctx, admin, uuid.NewString(), billing.ResetCardIssue{
		Confirm: true, Kind: "credit_pack", GrantID: uncapped, CardType: billing.ResetCardWeekly,
	})
	require.NoError(t, err)
	require.Zero(t, issued)
	issued, err = store.IssueResetCards(ctx, admin, uuid.NewString(), billing.ResetCardIssue{
		Confirm: true, Kind: "all", CardType: billing.ResetCardWeekly,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), issued)
	cards, err := store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Len(t, cards, 1)
	require.Equal(t, billing.ResetCardWeekly, cards[0].CardType)
	now = now.Add(time.Hour)
	result, err := store.UseResetCard(ctx, owner, cards[0].ID)
	require.NoError(t, err)
	require.Equal(t, billing.QuotaResetResult{Subscriptions: 1, CreditPacks: 1}, result)
	var valid bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_usage_usd=1 AND weekly_usage_usd=0 AND monthly_usage_usd=3
		AND daily_window_start=$2 AND weekly_window_start=$3 AND monthly_window_start=$2 FROM user_subscriptions WHERE id=$1`, regular.ID, day, now).Scan(&valid))
	require.True(t, valid)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_used=1 AND weekly_used=0 AND monthly_used=3 AND used=4
		AND week_start=$2 AND weekly_reset_epoch=1 AND reset_epoch=0 FROM credit_packs WHERE id=$1`, packID, now).Scan(&valid))
	require.True(t, valid)
	_, err = integrationDB.ExecContext(ctx, `UPDATE credit_packs SET weekly_used=1 WHERE id=$1`, packID)
	require.NoError(t, err)
	_, err = store.IssueResetCards(ctx, admin, uuid.NewString(), billing.ResetCardIssue{Confirm: true, Kind: "all"})
	require.NoError(t, err)
	cards, err = store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Len(t, cards, 1)
	require.Equal(t, billing.ResetCardFull, cards[0].CardType)
	result, err = store.UseResetCard(ctx, owner, cards[0].ID)
	require.NoError(t, err)
	require.Equal(t, billing.QuotaResetResult{Subscriptions: 1, CreditPacks: 1}, result)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_used=0 AND weekly_used=0 AND monthly_used=0 AND used=4
		AND weekly_reset_epoch=2 AND reset_epoch=1 FROM credit_packs WHERE id=$1`, packID).Scan(&valid))
	require.True(t, valid)
}
