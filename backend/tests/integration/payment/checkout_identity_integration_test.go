//go:build integration

package payment_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/ent/paymentauditlog"
	identitypostgres "github.com/TokenFlux/TokenRouter/internal/identity/postgres"
	"github.com/TokenFlux/TokenRouter/internal/payment"
	paymentpostgres "github.com/TokenFlux/TokenRouter/internal/payment/postgres"
	paymenttestkit "github.com/TokenFlux/TokenRouter/internal/payment/testkit"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/promotion"
	promotionpostgres "github.com/TokenFlux/TokenRouter/internal/promotion/postgres"
	"github.com/TokenFlux/TokenRouter/internal/settings"
	settingspostgres "github.com/TokenFlux/TokenRouter/internal/settings/postgres"
)

// checkout_identity_integration_test.go checks recharge snapshots and order-linked
// affiliate grants against PostgreSQL. Identity groups grant no recharge gift, so a buyer in a discount identity still receives a no-gift snapshot crediting the order
// amount. Changing that identity afterward must leave the saved amounts intact.
//
// Rebate accrual consumes the reloaded order's purchased-credit base through the
// payment store's transaction and the promotion repository. The case checks both
// the inviter's quota and the source-order ledger, then repeats the order grant to
// exercise its persisted audit claim. Shared affiliate settings are restored after
// the test so subsequent refund and payment cases retain their initial policy.

// TestCheckoutIdentitySnapshotAndRebatePostgres saves an order for a bonus_5 member and
// then moves the buyer to bonus_10. The reloaded snapshot credits the order amount with no
// gift, and a replayed ten-percent affiliate grant credits the purchased base once.
func TestCheckoutIdentitySnapshotAndRebatePostgres(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	buyer, err := client.User.Create().SetEmail("checkout-buyer@example.invalid").
		SetPasswordHash("fixture").SetUsername("buyer").Save(ctx)
	require.NoError(t, err)
	inviter, err := client.User.Create().SetEmail("checkout-inviter@example.invalid").
		SetPasswordHash("fixture").SetUsername("inviter").Save(ctx)
	require.NoError(t, err)
	members := identitypostgres.NewMemberGroupStore(client)
	require.NoError(t, members.ChangeMembers(ctx, inviter.ID, "bonus_5", []int64{buyer.ID}, true))
	affiliates := promotionpostgres.NewAffiliateRepository(client, nil)
	_, err = affiliates.EnsureUserAffiliate(ctx, inviter.ID)
	require.NoError(t, err)
	_, err = affiliates.EnsureUserAffiliate(ctx, buyer.ID)
	require.NoError(t, err)
	_, err = affiliates.BindInviter(ctx, buyer.ID, inviter.ID)
	require.NoError(t, err)

	store := settings.New(settingspostgres.NewSettingRepository(client))
	keys := []string{
		settings.SettingKeyAffiliateEnabled, promotion.SettingKeyAffiliateRebateRate,
		promotion.SettingKeyAffiliateRebatePerInviteeCap, promotion.SettingKeyAffiliateRebateFreezeHours,
		promotion.SettingKeyAffiliateRebateDurationDays,
	}
	original, err := store.GetMultiple(ctx, keys)
	require.NoError(t, err)
	// Remove temporary keys before restoring saved values so originally absent
	// settings do not leak this test's policy into later package cases.
	t.Cleanup(func() {
		for _, key := range keys {
			require.NoError(t, store.Delete(context.Background(), key))
		}
		require.NoError(t, store.SetMultiple(context.Background(), original))
	})
	require.NoError(t, store.SetMultiple(ctx, map[string]string{
		settings.SettingKeyAffiliateEnabled:              "true",
		promotion.SettingKeyAffiliateRebateRate:          "10",
		promotion.SettingKeyAffiliateRebatePerInviteeCap: "0",
		promotion.SettingKeyAffiliateRebateFreezeHours:   "0",
		promotion.SettingKeyAffiliateRebateDurationDays:  "0",
	}))
	policy := promotion.NewRuntimeSettings(store)
	orders := paymentpostgres.NewOrderStore(client, paymentpostgres.OrderStoreRuntime{
		Rebates: func(tx *ent.Tx) paymentpostgres.OrderRebates {
			return promotion.NewAffiliateService(promotionpostgres.NewAffiliateRepository(tx.Client(), nil),
				policy, nil, nil, promotion.Runtime{})
		},
	})
	checkout := payment.NewCheckout(orders, nil, nil, nil, payment.CheckoutRuntime{})
	order, err := checkout.CreateOrderInTx(ctx,
		payment.CreateOrderRequest{UserID: buyer.ID, OrderType: payment.OrderTypeBalance, PaymentType: payment.TypeStripe},
		&payment.Buyer{ID: buyer.ID, Email: buyer.Email, Username: buyer.Username}, nil,
		&payment.PaymentConfig{}, 100, 100, payment.FeeBreakdown{}, nil)
	require.NoError(t, err)
	// Delete order audits before the order itself, while the shared fixture's
	// later user truncation removes the buyer, inviter, and their dependent data.
	t.Cleanup(func() {
		_, cleanupErr := client.PaymentAuditLog.Delete().
			Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(order.ID, 10))).Exec(context.Background())
		require.NoError(t, cleanupErr)
		require.NoError(t, client.PaymentOrder.DeleteOneID(order.ID).Exec(context.Background()))
	})
	require.Equal(t, 100.0, order.RechargeSnapshot.CreditedAmount)
	require.NoError(t, members.ChangeMembers(ctx, inviter.ID, "bonus_10", []int64{buyer.ID}, true))
	saved, err := orders.Order(ctx, order.ID)
	require.NoError(t, err)
	require.Empty(t, saved.RechargeSnapshot.IdentityCode)
	require.Equal(t, 100.0, saved.RechargeSnapshot.CreditedAmount)
	require.Equal(t, 100.0, payment.AffiliateRebateBasePoints(saved))
	require.NoError(t, client.PaymentOrder.UpdateOneID(order.ID).SetStatus(payment.OrderStatusCompleted).Exec(ctx))

	// The second grant uses the same persisted order claim, so a repeated
	// fulfillment request must not increase either promotion quota or ledger rows.
	for range 2 {
		require.NoError(t, orders.ApplyOrderRebate(ctx, saved, payment.AffiliateRebateBasePoints(saved)))
	}
	var quota, ledgerAmount float64
	var ledgerCount int
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT aff_quota FROM user_affiliates WHERE user_id=$1", inviter.ID).Scan(&quota))
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT count(*), COALESCE(sum(amount),0) FROM user_affiliate_ledger WHERE source_order_id=$1", order.ID).
		Scan(&ledgerCount, &ledgerAmount))
	require.Equal(t, 10.0, quota)
	require.Equal(t, 10.0, ledgerAmount)
	require.Equal(t, 1, ledgerCount)
}

// TestCheckoutRejectsUndeliverableCreditsPostgres submits valid principals whose
// configured rate produces zero or oversized wallet credit. Rejected purchases
// leave PostgreSQL order counts unchanged, including unsupported order types.
func TestCheckoutRejectsUndeliverableCreditsPostgres(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	buyer, err := client.User.Create().SetEmail("credit-bounds@example.invalid").
		SetPasswordHash("fixture").SetUsername("buyer").Save(ctx)
	require.NoError(t, err)
	settingsStore := settings.New(settingspostgres.NewSettingRepository(client))
	keys := []string{settings.SettingKeyPaymentEnabled, payment.SettingBalanceRechargeMult}
	original, err := settingsStore.GetMultiple(ctx, keys)
	require.NoError(t, err)
	// Restore shared settings after validation so subsequent payment fixtures observe
	// their own configured rates and enablement, including originally absent keys.
	t.Cleanup(func() {
		for _, key := range keys {
			require.NoError(t, settingsStore.Delete(context.Background(), key))
		}
		require.NoError(t, settingsStore.SetMultiple(context.Background(), original))
	})
	orders := paymentpostgres.NewOrderStore(client, paymentpostgres.OrderStoreRuntime{})
	configuration := paymenttestkit.Configuration(client, settingsStore, nil)
	checkout := payment.NewCheckout(orders, configuration, nil, nil, payment.CheckoutRuntime{
		User: func(context.Context, int64) (*payment.Buyer, error) {
			return &payment.Buyer{ID: buyer.ID, Email: buyer.Email, Status: payment.EntityStatusActive}, nil
		},
	})
	before, err := client.PaymentOrder.Query().Count(ctx)
	require.NoError(t, err)
	request := payment.CreateOrderRequest{UserID: buyer.ID, Amount: 100, PaymentType: payment.TypeAlipay, OrderType: payment.OrderTypeBalance}
	for _, rate := range []float64{1e-8, 1e11, 1e308} {
		require.NoError(t, settingsStore.SetMultiple(ctx, map[string]string{
			settings.SettingKeyPaymentEnabled: "true", payment.SettingBalanceRechargeMult: fmt.Sprint(rate),
		}))
		_, err := checkout.CreateOrder(ctx, request)
		require.Equal(t, "INVALID_CREDITED_AMOUNT", apperror.Reason(err))
	}
	request.OrderType = "wallet"
	_, err = checkout.CreateOrder(ctx, request)
	require.Equal(t, "INVALID_CHECKOUT_ORDER_TYPE", apperror.Reason(err))
	after, err := client.PaymentOrder.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
