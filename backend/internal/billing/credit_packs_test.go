package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// credit_packs_test.go checks funding decisions before a request reaches storage.
// The reader offers one scoped pack and the in-memory store enforces contention.

type scopedPackReader struct {
	err error
}

func (reader scopedPackReader) AvailableCreditPacks(_ context.Context, userID int64, groupIDs ...int64) ([]CreditPack, error) {
	if reader.err != nil || userID != 7 || len(groupIDs) != 1 || groupIDs[0] != 5 {
		return nil, reader.err
	}
	return []CreditPack{{ID: 11, Available: 6}}, nil
}

func TestCreditPackEligibility(t *testing.T) {
	ctx := context.Background()
	options := &EligibilityOptions{CreditPacks: scopedPackReader{}}
	eligibility := newEligibilityForTest(&balanceEligibilityCacheStub{}, nil, nil, options)
	input := CheckInput{Payer: &UserSummary{ID: 7}, Key: &KeySnapshot{}, Group: &GroupSnapshot{ID: 5}}
	require.NoError(t, eligibility.Check(ctx, input))
	input.Group.ID = 6
	require.ErrorIs(t, eligibility.Check(ctx, input), ErrInsufficientBalance)
	input.Group.ID = 5
	input.Key.BillingMode = APIKeyBillingModeBalance
	require.ErrorIs(t, eligibility.Check(ctx, input), ErrInsufficientBalance)
	input.Key.BillingMode = APIKeyBillingModeSubscription
	require.ErrorIs(t, eligibility.Check(ctx, input), ErrPreferredSubscriptionInvalid)
	input.Key.BillingMode = APIKeyBillingModeAuto
	options.CreditPacks = scopedPackReader{err: errors.New("unavailable")}
	require.ErrorIs(t, eligibility.Check(ctx, input), ErrBillingServiceUnavailable)
}

func TestCreditPackCostHold(t *testing.T) {
	ctx := context.Background()
	eligibility := newEligibilityForTest(&balanceEligibilityCacheStub{}, nil, nil, &EligibilityOptions{CreditPacks: scopedPackReader{}})
	store := newMemoryCostHoldStore()
	manager := NewCostHoldManager(store, eligibility, time.Minute, nil)
	request := multiGrantHoldRequest()
	request.EstimatedCost = 3
	lease, estimate, err := manager.AcquireWithLimit(ctx, request, 8)
	require.ErrorIs(t, err, ErrRequestCostLimitExceeded)
	require.Equal(t, 9.0, estimate)
	require.Nil(t, lease)
	require.Zero(t, store.totalHeld("p:11"))
	lease, err = manager.Acquire(ctx, request)
	require.NoError(t, err)
	require.Equal(t, 6.0, store.totalHeld("p:11"))
	require.Equal(t, 2.0, store.totalHeld("s:11"))
	require.Zero(t, store.totalHeld("s:12"))
	request.Subscription = nil
	request.EstimatedCost = 2
	request.RequestID = "contender"
	_, err = manager.Acquire(ctx, request)
	require.ErrorIs(t, err, ErrConcurrentCostLimitExceeded)
	lease.Release(ctx)
	require.Zero(t, store.totalHeld("p:11"))
	require.Zero(t, store.totalHeld("s:11"))
	request.EstimatedCost = 3
	_, err = manager.Acquire(ctx, request)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.Zero(t, store.totalHeld("p:11"))
	request.EstimatedCost = 1
	lease, err = manager.Acquire(ctx, request)
	require.NoError(t, err)
	require.Equal(t, 3.0, store.totalHeld("p:11"))
	lease.Release(ctx)
	request.BillingMode = APIKeyBillingModeBalance
	_, err = manager.Acquire(ctx, request)
	require.ErrorIs(t, err, ErrInsufficientBalance)
}

func TestCreditPackSmallHoldRelease(t *testing.T) {
	hold := BillingAllocation{Type: BillingAllocationTypeCreditPack, CreditPackID: 9, AmountUSD: 0.000000001, RateMultiplier: 2}
	for _, scale := range []float64{0, 1} {
		command := &TaskFundsCommand{SubscriptionHoldAllocations: []BillingAllocation{hold}, SettlementRateScale: scale}
		plan, err := PlanTaskCapture(command)
		require.NoError(t, err)
		require.Equal(t, []BillingAllocation{hold}, plan.SubscriptionReleases)
		command.PricingSnapshotVersion = 2
		command.BaseAmountUSD = 1
		plan, err = PlanTaskCapture(command)
		require.NoError(t, err)
		require.Equal(t, []BillingAllocation{hold}, plan.SubscriptionReleases)
	}
}
