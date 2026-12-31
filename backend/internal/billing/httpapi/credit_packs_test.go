package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
)

// credit_packs_test.go verifies how authenticated HTTP requests select the
// buyer, identify the plan and map purchase errors to client-facing reasons.

type packStoreStub struct {
	billing.CreditPackRepository
	plan  billing.CreditPackPlan
	buyer int64
	input billing.CreditPackPurchase
	err   error
}

func (store *packStoreStub) Save(_ context.Context, plan billing.CreditPackPlan) (int64, error) {
	store.plan = plan
	return 17, nil
}

func (store *packStoreStub) Purchase(_ context.Context, buyer int64, input billing.CreditPackPurchase) (int64, error) {
	store.buyer, store.input = buyer, input
	return 73, store.err
}

func TestCreditPackPurchaseHTTP(t *testing.T) {
	store := &packStoreStub{}
	var invalidated int64
	service := &billing.CreditPacks{Store: store, Invalidate: func(_ context.Context, userID int64) { invalidated = userID }}
	handler := NewSubscriptionHandler(&billing.SubscriptionService{CreditPacks: service})
	request := func(userID int64, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/subscriptions/credit-packs/purchase", strings.NewReader(body))
		if userID > 0 {
			ctx.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: userID})
		}
		handler.PurchaseCreditPack(ctx)
		return recorder
	}
	const body = `{"plan_id":17,"revision":3,"purchase_id":"credit-pack-7-17:3-abc","user_id":999,"price":0}`
	require.Equal(t, http.StatusUnauthorized, request(0, body).Code)
	require.Equal(t, http.StatusBadRequest, request(7, `{"plan_id":17,"revision":3}`).Code)
	require.Zero(t, store.buyer)
	store.err = billing.ErrCreditPackSoldOut
	denied := request(7, body)
	require.Equal(t, http.StatusConflict, denied.Code)
	require.Contains(t, denied.Body.String(), `"reason":"CREDIT_PACK_SOLD_OUT"`)
	require.Zero(t, invalidated)
	store.err = nil
	accepted := request(7, body)
	require.Equal(t, http.StatusOK, accepted.Code)
	require.Contains(t, accepted.Body.String(), `"id":73`)
	require.Equal(t, int64(7), store.buyer)
	require.Equal(t, store.buyer, invalidated)
	require.Equal(t, billing.CreditPackPurchase{PlanID: 17, Revision: 3, PurchaseID: "credit-pack-7-17:3-abc"}, store.input)
}

func TestCreditPackAdminHTTP(t *testing.T) {
	store := &packStoreStub{}
	handler := NewAdminSubscriptionHandler(&billing.SubscriptionService{CreditPacks: &billing.CreditPacks{Store: store}})
	request := func(body string) int {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Params = gin.Params{{Key: "id", Value: "17"}}
		ctx.Request = httptest.NewRequest(http.MethodPut, "/admin/subscriptions/credit-packs/17", strings.NewReader(body))
		handler.SaveCreditPackPlan(ctx)
		return recorder.Code
	}
	const body = `{"id":999,"name":" Small ","revision":4,"price":5,"total":10,"validity_days":30,"issuance_limit":7,"issued":999,"group_ids":[4,2,4],"enabled":true}`
	for _, invalid := range []string{
		strings.Replace(body, `"issuance_limit":7`, `"issuance_limit":-1`, 1),
		strings.Replace(body, `"price":5`, `"price":10`, 1),
		strings.Replace(body, `"price":5`, `"price":0.000000001`, 1),
		strings.Replace(body, `"revision":4`, `"revision":0`, 1),
	} {
		require.Equal(t, http.StatusBadRequest, request(invalid))
	}
	require.Zero(t, store.plan.ID)
	require.Equal(t, http.StatusOK, request(body))
	require.Equal(t, int64(17), store.plan.ID)
	require.Equal(t, "Small", store.plan.Name)
	require.Equal(t, []int64{2, 4}, store.plan.GroupIDs)
	require.Equal(t, 7, store.plan.IssuanceLimit)
	require.Zero(t, store.plan.Issued)
}
