//go:build integration

package billing_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpostgres "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// credit_packs_integration_test.go exercises purchase, assignment and metering
// on PostgreSQL. Each scenario isolates its buyers and plans in the shared
// database and checks the persisted balances and usage after the commands.

// TestCreditPackPurchaseUsageAtomicity rejects a purchase event at persistence.
// The wallet, grant, and issuance counter roll back together; a later retry
// succeeds once, while an administrative assignment adds no purchase revenue.
func TestCreditPackPurchaseUsageAtomicity(t *testing.T) {
	ctx := t.Context()
	store := billingpostgres.NewCreditPackStore(integrationDB, timezone.NewCalendar(time.UTC))
	service := billing.CreditPacks{Store: store}
	userID, _ := packBuyer(t, 500)
	planID, err := service.Save(ctx, billing.CreditPackPlan{
		CreditPackTerms: billing.CreditPackTerms{Name: "Atomic purchase", Price: 100, Total: 200},
		ValidityDays:    30, Enabled: true,
	})
	require.NoError(t, err)
	purchase := billing.CreditPackPurchase{PlanID: planID, Revision: 1, PurchaseID: uuid.NewString()}
	// A database check fails inside the purchase trigger, after the wallet debit.
	// Restrict it to this buyer and remove it even if an assertion interrupts the case.
	constraint := fmt.Sprintf("ALTER TABLE usage_logs ADD CONSTRAINT reject_purchase_fixture CHECK (request_source <> 'credit_pack_purchase' OR user_id <> %d) NOT VALID", userID)
	_, err = integrationDB.ExecContext(ctx, constraint)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, cleanupErr := integrationDB.ExecContext(context.Background(), "ALTER TABLE usage_logs DROP CONSTRAINT IF EXISTS reject_purchase_fixture")
		require.NoError(t, cleanupErr)
	})
	_, err = service.Purchase(ctx, userID, purchase)
	require.Error(t, err)
	var balance float64
	var issued, grants, records int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance,
    (SELECT issued FROM credit_pack_plans WHERE id=$2),
    (SELECT count(*) FROM credit_packs WHERE user_id=$1),
    (SELECT count(*) FROM usage_logs WHERE user_id=$1)
FROM users WHERE id=$1`, userID, planID).Scan(&balance, &issued, &grants, &records))
	require.Equal(t, 500.0, balance)
	require.Zero(t, issued)
	require.Zero(t, grants)
	require.Zero(t, records)
	_, err = integrationDB.ExecContext(ctx, "ALTER TABLE usage_logs DROP CONSTRAINT reject_purchase_fixture")
	require.NoError(t, err)
	grant, err := service.Purchase(ctx, userID, purchase)
	require.NoError(t, err)
	repeated, err := service.Purchase(ctx, userID, purchase)
	require.NoError(t, err)
	require.Equal(t, grant, repeated)
	_, err = store.Assign(ctx, userID, uuid.NewString(), billing.CreditPackAssignment{
		UserID: userID, PlanID: planID, Revision: 1, ValidityDays: 30,
	})
	require.NoError(t, err)
	var revenue, cost float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT count(*),sum(actual_cost),sum(provider_stats_cost)
FROM usage_logs WHERE user_id=$1`, userID).Scan(&records, &revenue, &cost))
	require.Equal(t, 1, records)
	require.Equal(t, 100.0, revenue)
	require.Zero(t, cost)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	require.Equal(t, 400.0, balance)
}

func packBuyer(t *testing.T, balance float64) (int64, int64) {
	t.Helper()
	var userID, keyID int64
	require.NoError(t, integrationDB.QueryRow(`INSERT INTO users(email,password_hash,balance) VALUES($1,'test',$2) RETURNING id`, uuid.NewString()+"@test.local", balance).Scan(&userID))
	require.NoError(t, integrationDB.QueryRow(`INSERT INTO api_keys(user_id,key,name) VALUES($1,$2,'credit-pack') RETURNING id`, userID, uuid.NewString()).Scan(&keyID))
	return userID, keyID
}

func TestCreditPackIssuance(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, timezone.NewCalendar(time.UTC))}
	plan := billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: "Limited", Price: 10, Total: 20}, ValidityDays: 30, IssuanceLimit: 1, Enabled: true}
	id, err := service.Save(ctx, plan)
	require.NoError(t, err)
	purchase := billing.CreditPackPurchase{PlanID: id, Revision: 1, PurchaseID: uuid.NewString()}
	poor, _ := packBuyer(t, 9)
	_, err = service.Purchase(ctx, poor, purchase)
	require.ErrorIs(t, err, billing.ErrInsufficientBalance)
	const buyers = 10
	results := make(chan error, buyers)
	start := make(chan struct{})
	var users []int64
	for range buyers {
		userID, _ := packBuyer(t, 10)
		users = append(users, userID)
		go func() {
			<-start
			_, err := service.Purchase(ctx, userID, purchase)
			results <- err
		}()
	}
	close(start)
	successes := 0
	for range buyers {
		if err := <-results; err == nil {
			successes++
		} else {
			require.ErrorIs(t, err, billing.ErrCreditPackSoldOut)
		}
	}
	require.Equal(t, 1, successes)
	var issued, count int
	var balance float64
	require.NoError(t, integrationDB.QueryRow(`SELECT issued, (SELECT count(*) FROM credit_packs WHERE plan_id=$1) FROM credit_pack_plans WHERE id=$1`, id).Scan(&issued, &count))
	require.Equal(t, 1, issued)
	require.Equal(t, 1, count)
	for _, userID := range users {
		packs, err := service.Store.Owned(ctx, userID)
		require.NoError(t, err)
		require.NoError(t, integrationDB.QueryRow(`SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
		if len(packs) == 0 {
			require.Equal(t, 10.0, balance)
			continue
		}
		require.Zero(t, balance)
		replay, err := service.Purchase(ctx, userID, purchase)
		require.NoError(t, err)
		require.Equal(t, packs[0].ID, replay)
	}
}

func TestCreditPackSettlement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var groupID int64
	require.NoError(t, integrationDB.QueryRow(`INSERT INTO groups(name) VALUES($1) RETURNING id`, uuid.NewString()).Scan(&groupID))
	now := time.Date(2027, 1, 30, 18, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	calendar := timezone.NewCalendarWithClock(now.Location(), func() time.Time { return now })
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, calendar)}
	userID, keyID := packBuyer(t, 50)
	plan := billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: "Daily", Price: 5, Total: 10, DailyLimit: 4, MonthlyLimit: 6, GroupIDs: []int64{groupID}}, ValidityDays: 30, PurchaseLimit: 1, Enabled: true}
	id, err := service.Save(ctx, plan)
	require.NoError(t, err)
	purchase := billing.CreditPackPurchase{PlanID: id, Revision: 1, PurchaseID: uuid.NewString()}
	packID, err := service.Purchase(ctx, userID, purchase)
	require.NoError(t, err)
	purchase.PurchaseID = uuid.NewString()
	_, err = service.Purchase(ctx, userID, purchase)
	require.ErrorIs(t, err, billing.ErrCreditPackLimit)
	plans, err := service.Store.Plans(ctx, userID)
	require.NoError(t, err)
	found := false
	for _, current := range plans {
		if current.ID == id {
			found = true
			require.Equal(t, 1, current.Purchased)
			require.Equal(t, int64(1), current.Issued)
			require.Len(t, current.GroupNames, 1)
		}
	}
	require.True(t, found)
	plan.ID, plan.Revision, plan.Enabled, plan.Total = id, 1, false, 40
	_, err = service.Save(ctx, plan)
	require.NoError(t, err)
	_, err = service.Purchase(ctx, userID, purchase)
	require.ErrorIs(t, err, billing.ErrCreditPackChanged)
	store := newSettlementFixtureWithCalendar(integrationDB, calendar)
	charge := func(group int64, mode string, wantPack, wantBalance float64) {
		t.Helper()
		command := &billing.UsageBillingCommand{
			RequestID: uuid.NewString(), UserID: userID, APIKeyID: keyID, GroupID: &group,
			APIKeyBillingMode: mode, BaseAmountUSD: 3, BalanceRateMultiplier: 2, SubscriptionRateMultiplier: 1,
		}
		result, err := store.Apply(ctx, command)
		require.NoError(t, err)
		require.True(t, result.Applied)
		require.Equal(t, wantPack, result.SubscriptionAmountUSD)
		require.Equal(t, wantBalance, result.BalanceAmountUSD)
		if wantPack > 0 {
			require.Equal(t, packID, result.BillingAllocations[0].CreditPackID)
			require.Equal(t, billing.BillingAllocationTypeCreditPack, result.BillingAllocations[0].Type)
		}
		replay, err := store.Apply(ctx, command)
		require.NoError(t, err)
		require.False(t, replay.Applied)
	}
	charge(groupID+1, "auto", 0, 6)
	charge(groupID, "balance", 0, 6)
	charge(groupID, "auto", 4, 2)
	charge(groupID, "auto", 0, 6)
	now = now.Add(7 * time.Hour)
	charge(groupID, "auto", 2, 4)
	now = now.AddDate(0, 0, 1)
	charge(groupID, "auto", 4, 2)
	now = now.AddDate(0, 0, 1)
	charge(groupID, "auto", 0, 6)
	packs, err := service.Store.Owned(ctx, userID)
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.Equal(t, 10.0, packs[0].Used)
	require.Equal(t, 10.0, packs[0].Total)
	require.Zero(t, packs[0].Available)
	var balance float64
	require.NoError(t, integrationDB.QueryRow(`SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	require.Equal(t, 13.0, balance)
}

// TestCreditPackWeeklySettlement crosses a month boundary and a seven-day
// boundary independently. An edit to the offer cannot change the purchased cap.
func TestCreditPackWeeklySettlement(t *testing.T) {
	ctx := t.Context()
	start := time.Date(2027, 1, 30, 18, 11, 13, 123456000, time.FixedZone("UTC+8", 8*3600))
	now := start
	calendar := timezone.NewCalendarWithClock(now.Location(), func() time.Time { return now })
	store := billingpostgres.NewCreditPackStore(integrationDB, calendar)
	service := billing.CreditPacks{Store: store}
	owner, keyID := packBuyer(t, 50)
	plan := billing.CreditPackPlan{
		CreditPackTerms: billing.CreditPackTerms{Name: "Weekly", Price: 5, Total: 30, WeeklyLimit: 4},
		ValidityDays:    30, Enabled: true,
	}
	id, err := service.Save(ctx, plan)
	require.NoError(t, err)
	packID, err := service.Purchase(ctx, owner, billing.CreditPackPurchase{PlanID: id, Revision: 1, PurchaseID: uuid.NewString()})
	require.NoError(t, err)
	plan.ID, plan.Revision, plan.WeeklyLimit = id, 1, 7
	_, err = service.Save(ctx, plan)
	require.NoError(t, err)
	plans, err := store.Plans(ctx, owner)
	require.NoError(t, err)
	updated := slices.IndexFunc(plans, func(offer billing.CreditPackPlan) bool {
		return offer.ID == id
	})
	require.NotEqual(t, -1, updated)
	require.Equal(t, 7.0, plans[updated].WeeklyLimit)
	settlement := newSettlementFixtureWithCalendar(integrationDB, calendar)
	groupID := int64(1)
	charge := func(cost, fromPack float64) {
		t.Helper()
		result, err := settlement.Apply(ctx, &billing.UsageBillingCommand{
			UserID: owner, APIKeyID: keyID, RequestID: uuid.NewString(), GroupID: &groupID, BillableAmountUSD: cost,
		})
		require.NoError(t, err)
		require.Equal(t, fromPack, result.SubscriptionAmountUSD)
		require.Equal(t, cost-fromPack, result.BalanceAmountUSD)
	}
	charge(3, 3)
	now = start.Add(48 * time.Hour)
	charge(3, 1)
	issued, err := store.IssueResetCards(ctx, owner, uuid.NewString(), billing.ResetCardIssue{
		Confirm: true, Kind: "credit_pack", GrantID: packID, CardType: billing.ResetCardWeekly,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), issued)
	cards, err := store.ResetCards(ctx, owner)
	require.NoError(t, err)
	require.Len(t, cards, 1)
	now = start.Add(168*time.Hour - time.Microsecond)
	charge(1, 0)
	available, err := store.AvailableCreditPacks(ctx, owner, groupID)
	require.NoError(t, err)
	require.Empty(t, available)
	now = now.Add(time.Microsecond)
	_, err = store.UseResetCard(ctx, owner, cards[0].ID)
	require.ErrorIs(t, err, billing.ErrNoResettableUsage)
	available, err = store.AvailableCreditPacks(ctx, owner, groupID)
	require.NoError(t, err)
	require.Len(t, available, 1)
	require.Equal(t, 4.0, available[0].Available)
	require.Equal(t, 4.0, available[0].WeeklyLimit)
	require.Zero(t, available[0].WeeklyUsed)
	require.Equal(t, 1.0, available[0].MonthlyUsed)
	require.True(t, available[0].WeeklyResetAt.Equal(start.Add(336*time.Hour)))
	now = start.Add(16 * 24 * time.Hour)
	charge(2, 2)
	owned, err := store.Owned(ctx, owner)
	require.NoError(t, err)
	require.True(t, owned[0].WeeklyResetAt.Equal(start.Add(21*24*time.Hour)))
	require.Equal(t, 2.0, owned[0].WeeklyUsed)
	_, err = store.UseResetCard(ctx, owner, cards[0].ID)
	require.NoError(t, err)
	owned, err = store.Owned(ctx, owner)
	require.NoError(t, err)
	require.True(t, owned[0].WeeklyResetAt.Equal(now.Add(168*time.Hour)))
	require.Zero(t, owned[0].WeeklyUsed)
	require.Equal(t, 2.0, owned[0].DailyUsed)
	require.Equal(t, 3.0, owned[0].MonthlyUsed)
	require.Equal(t, 6.0, owned[0].Used)
}

func TestCreditPackConcurrentBuyer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, timezone.NewCalendar(time.UTC))}
	userID, keyID := packBuyer(t, 40)
	id, err := service.Save(ctx, billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: "One", Price: 2, Total: 5}, ValidityDays: 1, PurchaseLimit: 1, Enabled: true})
	require.NoError(t, err)
	results := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := service.Purchase(ctx, userID, billing.CreditPackPurchase{PlanID: id, Revision: 1, PurchaseID: uuid.NewString()})
			results <- err
		}()
	}
	limited := 0
	for range 8 {
		if err := <-results; errors.Is(err, billing.ErrCreditPackLimit) {
			limited++
		} else {
			require.NoError(t, err)
		}
	}
	require.Equal(t, 7, limited)
	store := newSettlementFixture(integrationDB)
	groupID := int64(1)
	for index := range 8 {
		go func() {
			_, err := store.Apply(ctx, &billing.UsageBillingCommand{RequestID: fmt.Sprintf("pack-%d-%d", userID, index), UserID: userID, APIKeyID: keyID, GroupID: &groupID, BillableAmountUSD: 1})
			results <- err
		}()
	}
	for range 8 {
		require.NoError(t, <-results)
	}
	var balance, used float64
	require.NoError(t, integrationDB.QueryRow(`SELECT u.balance,p.used FROM users u JOIN credit_packs p ON u.id=p.user_id WHERE u.id=$1`, userID).Scan(&balance, &used))
	require.Equal(t, 35.0, balance)
	require.Equal(t, 5.0, used)
}

func TestCreditPackIssuanceChanges(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, calendar)}
	userID, _ := packBuyer(t, 10)
	plan := billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: "Unlimited", Price: 1, Total: 2}, ValidityDays: 1, Enabled: true}
	id, err := service.Save(ctx, plan)
	require.NoError(t, err)
	input := billing.CreditPackPurchase{PlanID: id, Revision: 1, PurchaseID: "credit-pack-9-1:1-try-1"}
	first, err := service.Purchase(ctx, userID, input)
	require.NoError(t, err)
	input.PurchaseID = "credit-pack-9-1:1-try-2"
	_, err = service.Purchase(ctx, userID, input)
	require.NoError(t, err)
	now = now.AddDate(0, 0, 1)
	available, err := service.Store.AvailableCreditPacks(ctx, userID, 1)
	require.NoError(t, err)
	require.Empty(t, available)
	plan.ID, plan.Revision, plan.IssuanceLimit = id, 1, 1
	_, err = service.Save(ctx, plan)
	require.ErrorIs(t, err, billing.ErrCreditPackChanged)
	plan.IssuanceLimit = 2
	_, err = service.Save(ctx, plan)
	require.NoError(t, err)
	input.PurchaseID = "credit-pack-9-1:1-try-3"
	_, err = service.Purchase(ctx, userID, input)
	require.ErrorIs(t, err, billing.ErrCreditPackChanged)
	input.Revision = 2
	_, err = service.Purchase(ctx, userID, input)
	require.ErrorIs(t, err, billing.ErrCreditPackSoldOut)
	plan.Revision, plan.IssuanceLimit = 2, 0
	_, err = service.Save(ctx, plan)
	require.NoError(t, err)
	input.Revision = 3
	_, err = service.Purchase(ctx, userID, input)
	require.NoError(t, err)
	input.PurchaseID = "credit-pack-9-1:1-try-1"
	_, err = service.Purchase(ctx, userID, input)
	require.ErrorIs(t, err, billing.ErrCreditPackChanged)
	input.Revision = 1
	replayed, err := service.Purchase(ctx, userID, input)
	require.NoError(t, err)
	require.Equal(t, first, replayed)
	var issued int
	var balance float64
	require.NoError(t, integrationDB.QueryRow(`SELECT issued,(SELECT balance FROM users WHERE id=$2) FROM credit_pack_plans WHERE id=$1`, id, userID).Scan(&issued, &balance))
	require.Equal(t, 3, issued)
	require.Equal(t, 7.0, balance)
}

func TestCreditPackFundingOrder(t *testing.T) {
	ctx := t.Context()
	calendar := timezone.NewCalendar(time.UTC)
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, calendar)}
	store := newSettlementFixtureWithCalendar(integrationDB, calendar)
	userID, keyID := packBuyer(t, 20)
	groupID := int64(5)
	buy := func(days int) int64 {
		t.Helper()
		plan := billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: uuid.NewString(), Price: 1, Total: 2}, ValidityDays: days, Enabled: true}
		id, err := service.Save(ctx, plan)
		require.NoError(t, err)
		packID, err := service.Purchase(ctx, userID, billing.CreditPackPurchase{PlanID: id, Revision: 1, PurchaseID: uuid.NewString()})
		require.NoError(t, err)
		return packID
	}
	later, sooner := buy(30), buy(7)
	client := testEntClient(t)
	plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), Price: 3, ValidityDays: 30, ValidityUnit: "day", DailyLimitUSD: float64Ptr(3)})
	window := calendar.StartOfDay(calendar.Now())
	grant := mustCreateSubscription(t, client, &billing.UserSubscription{UserID: userID, PlanID: plan.ID, DailyWindowStart: &window, DailyLimitUSD: float64Ptr(3)})
	pinned, err := store.Apply(ctx, &billing.UsageBillingCommand{
		UserID: userID, APIKeyID: keyID, GroupID: &groupID,
		RequestID: uuid.NewString(), BillableAmountUSD: 1, APIKeyBillingMode: billing.APIKeyBillingModeSubscription, PreferredSubscriptionID: &grant.ID,
	})
	require.NoError(t, err)
	require.Len(t, pinned.BillingAllocations, 1)
	require.Equal(t, billing.BillingAllocationTypeSubscription, pinned.BillingAllocations[0].Type)
	result, err := store.Apply(ctx, &billing.UsageBillingCommand{
		UserID: userID, APIKeyID: keyID, GroupID: &groupID,
		RequestID: uuid.NewString(), BaseAmountUSD: 5, BalanceRateMultiplier: 2, SubscriptionRateMultiplier: 1,
	})
	require.NoError(t, err)
	require.Len(t, result.BillingAllocations, 4)
	require.Equal(t, sooner, result.BillingAllocations[0].CreditPackID)
	require.Equal(t, later, result.BillingAllocations[1].CreditPackID)
	require.Equal(t, &grant.ID, result.BillingAllocations[2].SubscriptionID)
	require.Equal(t, billing.BillingAllocationTypeBalance, result.BillingAllocations[3].Type)
	require.Equal(t, 6.0, result.SubscriptionAmountUSD)
	require.Equal(t, 2.0, result.BalanceAmountUSD)
}

// TestCreditPackManualAssignment issues a grant before and after a purchase.
// Both use the same inventory but only the purchase debits the wallet and
// consumes the buyer's remaining purchase allowance.
func TestCreditPackManualAssignment(t *testing.T) {
	ctx := t.Context()
	store := billingpostgres.NewCreditPackStore(integrationDB, timezone.NewCalendar(time.UTC))
	service := billing.CreditPacks{Store: store}
	adminID, _ := packBuyer(t, 0)
	userID, _ := packBuyer(t, 10)
	plan := billing.CreditPackPlan{
		CreditPackTerms: billing.CreditPackTerms{Name: "Shared stock", Price: 4, Total: 10},
		ValidityDays:    30, PurchaseLimit: 1, IssuanceLimit: 3, Enabled: true,
	}
	planID, err := service.Save(ctx, plan)
	require.NoError(t, err)
	request := billing.CreditPackAssignment{UserID: userID, PlanID: planID, Revision: 1, ValidityDays: 8}
	key := uuid.NewString()
	first, err := service.Assign(ctx, adminID, key, request)
	require.NoError(t, err)
	replay, err := service.Assign(ctx, adminID, key, request)
	require.NoError(t, err)
	require.Equal(t, first, replay)
	conflict := request
	conflict.ValidityDays++
	_, err = service.Assign(ctx, adminID, key, conflict)
	require.ErrorIs(t, err, billing.ErrCreditPackChanged)
	check := func(issued int64, purchased int, balance float64) {
		t.Helper()
		plans, err := store.Plans(ctx, userID)
		require.NoError(t, err)
		var actual float64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&actual))
		require.Equal(t, balance, actual)
		for _, candidate := range plans {
			if candidate.ID == planID {
				require.Equal(t, issued, candidate.Issued)
				require.Equal(t, purchased, candidate.Purchased)
				return
			}
		}
		t.Fatal("missing credit pack plan")
	}
	check(1, 0, 10)
	purchase := billing.CreditPackPurchase{PlanID: planID, Revision: 1, PurchaseID: key}
	paid, err := service.Purchase(ctx, userID, purchase)
	require.NoError(t, err)
	require.NotEqual(t, first, paid)
	check(2, 1, 6)
	purchase.PurchaseID = uuid.NewString()
	_, err = service.Purchase(ctx, userID, purchase)
	require.ErrorIs(t, err, billing.ErrCreditPackLimit)
	_, err = service.Assign(ctx, adminID, uuid.NewString(), request)
	require.NoError(t, err)
	require.NoError(t, service.Manage(ctx, first, billing.CreditPackChange{Action: "revoke"}))
	require.NoError(t, service.Manage(ctx, paid, billing.CreditPackChange{Action: "revoke"}))
	_, err = service.Assign(ctx, adminID, uuid.NewString(), request)
	require.ErrorIs(t, err, billing.ErrCreditPackSoldOut)
	check(3, 1, 6)
}

// TestCreditPackLastCopyRace overlaps a wallet purchase with a grant for a
// different recipient. The shared plan lock must admit exactly one applicant.
func TestCreditPackLastCopyRace(t *testing.T) {
	ctx := t.Context()
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, timezone.NewCalendar(time.UTC))}
	adminID, _ := packBuyer(t, 0)
	buyer, _ := packBuyer(t, 10)
	recipient, _ := packBuyer(t, 0)
	planID, err := service.Save(ctx, billing.CreditPackPlan{
		CreditPackTerms: billing.CreditPackTerms{Name: "Last copy", Price: 2, Total: 3},
		ValidityDays:    1, IssuanceLimit: 1, Enabled: true,
	})
	require.NoError(t, err)
	results := make(chan error, 2)
	go func() {
		_, err := service.Purchase(ctx, buyer, billing.CreditPackPurchase{PlanID: planID, Revision: 1, PurchaseID: uuid.NewString()})
		results <- err
	}()
	go func() {
		_, err := service.Assign(ctx, adminID, uuid.NewString(), billing.CreditPackAssignment{UserID: recipient, PlanID: planID, Revision: 1, ValidityDays: 1})
		results <- err
	}()
	require.ElementsMatch(t, []error{nil, billing.ErrCreditPackSoldOut}, []error{<-results, <-results})
	var issued, count int
	var balance, paid float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT p.issued,count(*),u.balance,sum(c.price)
		FROM credit_pack_plans p JOIN credit_packs c ON c.plan_id=p.id JOIN users u ON u.id=$2
		WHERE p.id=$1 GROUP BY p.issued,u.balance`, planID, buyer).Scan(&issued, &count, &balance, &paid))
	require.Equal(t, 1, issued)
	require.Equal(t, 1, count)
	require.Equal(t, 10-paid, balance)
}

// TestCreditPackAdministration combines grants from both sources, including a
// nonpublic plan. It checks paging, filtering, source attribution, quota usage,
// revocation, restoration and renewal against the same persisted record.
func TestCreditPackAdministration(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	store := billingpostgres.NewCreditPackStore(integrationDB, calendar)
	service := billing.CreditPacks{Store: store}
	userID, keyID := packBuyer(t, 0)
	adminID, _ := packBuyer(t, 0)
	plan := billing.CreditPackPlan{
		CreditPackTerms: billing.CreditPackTerms{Name: "Private", Price: 3, Total: 12, DailyLimit: 4, WeeklyLimit: 6, MonthlyLimit: 8},
		ValidityDays:    30,
	}
	planID, err := service.Save(ctx, plan)
	require.NoError(t, err)
	request := billing.CreditPackAssignment{UserID: userID, PlanID: planID, Revision: 1, ValidityDays: 7}
	id, err := service.Assign(ctx, adminID, uuid.NewString(), request)
	require.NoError(t, err)
	client := testEntClient(t)
	regular := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), Price: 2, ValidityDays: 30, ValidityUnit: "day"})
	mustCreateSubscription(t, client, &billing.UserSubscription{UserID: userID, PlanID: regular.ID})
	groupID := int64(1)
	_, err = newSettlementFixtureWithCalendar(integrationDB, calendar).Apply(ctx, &billing.UsageBillingCommand{
		UserID: userID, APIKeyID: keyID, GroupID: &groupID, RequestID: uuid.NewString(), BillableAmountUSD: 2,
	})
	require.NoError(t, err)
	filter := billing.SubscriptionRecordFilter{UserID: userID}
	filter.PageSize = 1
	var kinds []string
	for page := 1; page <= 3; page++ {
		filter.Page = page
		records, total, err := store.Records(ctx, filter)
		require.NoError(t, err)
		require.Equal(t, int64(2), total)
		if page == 3 {
			require.Empty(t, records)
			break
		}
		require.Len(t, records, 1)
		kinds = append(kinds, records[0].Kind)
	}
	require.ElementsMatch(t, []string{"subscription", "credit_pack"}, kinds)
	filter = billing.SubscriptionRecordFilter{UserID: userID, PlanID: planID, Kind: "credit_pack", Status: "active"}
	records, total, err := store.Records(ctx, filter)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, records, 1)
	row := records[0]
	require.Equal(t, id, row.Grant.ID)
	require.Equal(t, &adminID, row.AssignedBy)
	require.Equal(t, "Private", row.PlanName)
	require.Equal(t, 12.0, row.Total)
	require.Equal(t, 2.0, row.Used)
	require.Equal(t, 2.0, row.Available)
	require.Equal(t, 2.0, row.Grant.DailyUsageUSD)
	require.Equal(t, 6.0, *row.Grant.WeeklyLimitUSD)
	require.Equal(t, 2.0, row.Grant.WeeklyUsageUSD)
	require.True(t, now.Equal(*row.Grant.WeeklyWindowStart))
	require.Equal(t, 2.0, row.Grant.MonthlyUsageUSD)
	require.True(t, now.AddDate(0, 0, 7).Equal(row.Grant.ExpiresAt))
	require.NoError(t, service.Manage(ctx, id, billing.CreditPackChange{Action: "revoke"}))
	available, err := store.AvailableCreditPacks(ctx, userID, groupID)
	require.NoError(t, err)
	require.Empty(t, available)
	owned, err := store.Owned(ctx, userID)
	require.NoError(t, err)
	require.Len(t, owned, 1)
	require.True(t, owned[0].Granted)
	require.Zero(t, owned[0].Price)
	require.NotNil(t, owned[0].RevokedAt)
	require.Nil(t, owned[0].WeeklyResetAt)
	require.Zero(t, owned[0].Available)
	filter.Status = "revoked"
	_, total, err = store.Records(ctx, filter)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.ErrorIs(t, service.Manage(ctx, id, billing.CreditPackChange{Action: "reset"}), billing.ErrCreditPackChanged)
	require.NoError(t, service.Manage(ctx, id, billing.CreditPackChange{Action: "restore"}))
	now = now.AddDate(0, 0, 8)
	available, err = store.AvailableCreditPacks(ctx, userID, groupID)
	require.NoError(t, err)
	require.Empty(t, available)
	require.NoError(t, service.Manage(ctx, id, billing.CreditPackChange{Action: "validity", Days: 2}))
	available, err = store.AvailableCreditPacks(ctx, userID, groupID)
	require.NoError(t, err)
	require.Len(t, available, 1)
	require.True(t, now.AddDate(0, 0, 2).Equal(available[0].ExpiresAt))
	require.Nil(t, available[0].WeeklyResetAt)
	require.Equal(t, 4.0, available[0].Available)
}

// TestCreditPackTaskReleaseAcrossWindows releases reservations after calendar,
// weekly and manual resets. Each release must leave fresh spending intact and
// refund the original charge in every counter that still includes it.
func TestCreditPackTaskReleaseAcrossWindows(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2027, 1, 31, 23, 0, 0, 0, time.UTC)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, calendar)}
	store := newSettlementFixtureWithCalendar(integrationDB, calendar)
	userID, keyID := packBuyer(t, 10)
	groupID := int64(5)
	plan := billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: "Reserved", Price: 3, Total: 6, DailyLimit: 5, WeeklyLimit: 4, MonthlyLimit: 6}, ValidityDays: 30, Enabled: true}
	id, err := service.Save(ctx, plan)
	require.NoError(t, err)
	_, err = service.Purchase(ctx, userID, billing.CreditPackPurchase{PlanID: id, Revision: 1, PurchaseID: uuid.NewString()})
	require.NoError(t, err)
	reserve := func() billing.TaskFundsCommand {
		t.Helper()
		runID := "crun_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		insertCreativeAllowanceTestRun(t, runID, userID, keyID, now)
		command := billing.TaskFundsCommand{
			RequestID: creative.CreativeHoldRequestID(runID), APIKeyID: keyID, UserID: userID, ActorUserID: userID,
			GroupID: &groupID, HoldAmount: 2, ReservedAt: now, Task: creative.FundingReference(runID),
		}
		result, err := store.Reserve(ctx, &command)
		require.NoError(t, err)
		require.Equal(t, 2.0, result.SubscriptionAmountUSD)
		command.RequestFingerprint = ""
		command.AllowanceReserved = true
		command.SubscriptionHoldAllocations = billing.SubscriptionHoldAllocations(result.BillingAllocations)
		require.Len(t, command.SubscriptionHoldAllocations, 1)
		return command
	}
	previous := reserve()
	now = now.Add(2 * time.Hour)
	current := reserve()
	previous.RequestID = creative.CreativeReleaseRequestID(previous.Task.ID)
	_, err = store.Release(ctx, &previous)
	require.NoError(t, err)
	replay, err := store.Release(ctx, &previous)
	require.NoError(t, err)
	require.False(t, replay.Applied)
	current.RequestID = creative.CreativeCaptureRequestID(current.Task.ID)
	current.ActualAmount = 0.25
	captured, err := store.Capture(ctx, &current)
	require.NoError(t, err)
	require.Equal(t, 0.25, captured.SubscriptionAmountUSD)
	owned, err := service.Store.Owned(ctx, userID)
	require.NoError(t, err)
	require.Len(t, owned, 1)
	require.Equal(t, 0.25, owned[0].Used)
	require.Equal(t, 0.25, owned[0].DailyUsed)
	require.Equal(t, 0.25, owned[0].WeeklyUsed)
	require.Equal(t, 0.25, owned[0].MonthlyUsed)
	for _, full := range []bool{false, true} {
		prior := reserve()
		require.NoError(t, service.Manage(ctx, owned[0].ID, billing.CreditPackChange{Action: "reset", ResetTotal: full}))
		fresh := reserve()
		prior.RequestID = creative.CreativeReleaseRequestID(prior.Task.ID)
		_, err = store.Release(ctx, &prior)
		require.NoError(t, err)
		owned, err = service.Store.Owned(ctx, userID)
		require.NoError(t, err)
		require.Equal(t, 2.0, owned[0].DailyUsed)
		require.Equal(t, 2.0, owned[0].WeeklyUsed)
		require.Equal(t, 2.0, owned[0].MonthlyUsed)
		if full {
			require.Equal(t, 2.0, owned[0].Used)
		} else {
			require.Equal(t, 2.25, owned[0].Used)
		}
		fresh.RequestID = creative.CreativeReleaseRequestID(fresh.Task.ID)
		_, err = store.Release(ctx, &fresh)
		require.NoError(t, err)
	}
	for _, manual := range []bool{true, false} {
		prior := reserve()
		if manual {
			_, err = service.Store.IssueResetCards(ctx, userID, uuid.NewString(), billing.ResetCardIssue{
				Confirm: true, Kind: "credit_pack", GrantID: owned[0].ID, CardType: billing.ResetCardWeekly,
			})
			require.NoError(t, err)
			cards, err := service.Store.ResetCards(ctx, userID)
			require.NoError(t, err)
			require.Len(t, cards, 1)
			_, err = service.Store.UseResetCard(ctx, userID, cards[0].ID)
			require.NoError(t, err)
		} else {
			now = now.Add(168 * time.Hour)
		}
		fresh := reserve()
		prior.RequestID = creative.CreativeReleaseRequestID(prior.Task.ID)
		_, err = store.Release(ctx, &prior)
		require.NoError(t, err)
		owned, err = service.Store.Owned(ctx, userID)
		require.NoError(t, err)
		require.Equal(t, 2.0, owned[0].WeeklyUsed)
		require.Equal(t, 2.0, owned[0].DailyUsed)
		require.Equal(t, 2.0, owned[0].MonthlyUsed)
		require.Equal(t, 2.0, owned[0].Used)
		fresh.RequestID = creative.CreativeReleaseRequestID(fresh.Task.ID)
		_, err = store.Release(ctx, &fresh)
		require.NoError(t, err)
	}
}
