//go:build integration

package billing_test

import (
	"context"
	"errors"
	"fmt"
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

// credit_packs_integration_test.go exercises purchase, issuance and metering on
// PostgreSQL. Each scenario isolates its buyers and plans in the shared database.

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

func TestCreditPackTaskReleaseAcrossWindows(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2027, 1, 31, 23, 0, 0, 0, time.UTC)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	service := billing.CreditPacks{Store: billingpostgres.NewCreditPackStore(integrationDB, calendar)}
	store := newSettlementFixtureWithCalendar(integrationDB, calendar)
	userID, keyID := packBuyer(t, 10)
	groupID := int64(5)
	plan := billing.CreditPackPlan{CreditPackTerms: billing.CreditPackTerms{Name: "Reserved", Price: 3, Total: 6, DailyLimit: 3, MonthlyLimit: 4}, ValidityDays: 7, Enabled: true}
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
	require.Equal(t, 0.25, owned[0].MonthlyUsed)
}
