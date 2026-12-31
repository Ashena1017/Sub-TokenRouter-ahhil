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
// The store captures who issued a grant and which record the administrator
// selected independently of any extra client-supplied identity fields.

type packStoreStub struct {
	billing.CreditPackRepository
	plan       billing.CreditPackPlan
	buyer      int64
	input      billing.CreditPackPurchase
	err        error
	issuer     int64
	key        string
	assignment billing.CreditPackAssignment
	filter     billing.SubscriptionRecordFilter
	managedID  int64
	resets     []bool                 // Lifetime selection per reset.
	issue      billing.ResetCardIssue // Requested card target.
	cardID     int64                  // User-selected card identifier.
}

// ResetAllQuotas records whether the administrator also confirmed lifetime restoration.
func (store *packStoreStub) ResetAllQuotas(_ context.Context, resetTotal bool) (billing.QuotaResetResult, error) {
	store.resets = append(store.resets, resetTotal)
	return billing.QuotaResetResult{Subscriptions: 2, CreditPacks: 3}, nil
}

// IssueResetCards captures the authenticated issuer and the requested grant identity.
func (store *packStoreStub) IssueResetCards(_ context.Context, issuer int64, key string, input billing.ResetCardIssue) (int64, error) {
	store.issuer, store.key, store.issue = issuer, key, input
	return 1, nil
}

// UseResetCard records the owner and card submitted by the user handler.
func (store *packStoreStub) UseResetCard(_ context.Context, userID, cardID int64) (billing.QuotaResetResult, error) {
	store.buyer, store.cardID = userID, cardID
	return billing.QuotaResetResult{CreditPacks: 1}, nil
}

// Assign captures the administrator and request key for assertions about grant source.
func (store *packStoreStub) Assign(_ context.Context, adminID int64, key string, input billing.CreditPackAssignment) (int64, error) {
	store.issuer, store.key, store.assignment = adminID, key, input
	return 23, nil
}

// Manage records the route-selected pack and returns its fixture recipient.
func (store *packStoreStub) Manage(_ context.Context, id int64, _ billing.CreditPackChange) (int64, error) {
	store.managedID = id
	return 77, nil
}

// Records exposes a pack with usage fields and a private grant note.
func (store *packStoreStub) Records(_ context.Context, filter billing.SubscriptionRecordFilter) ([]billing.SubscriptionRecord, int64, error) {
	store.filter = filter
	return []billing.SubscriptionRecord{{
		Grant: billing.UserSubscription{ID: 23, UserID: 77, PlanID: 9, Notes: "not-for-list", DailyUsageUSD: 2},
		Kind:  "credit_pack", PlanName: "Example", AssignedBy: &store.issuer, Total: 10, Used: 4, Available: 1,
	}}, 1, nil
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

// TestCreditPackAdminHTTP updates a plan with a weekly ceiling. Invalid amounts
// must fail before saving, and the route determines which plan receives the terms.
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
	const body = `{"id":999,"name":" Small ","revision":4,"price":5,"total":10,"weekly_limit":6,"validity_days":30,"issuance_limit":7,"issued":999,"group_ids":[4,2,4],"enabled":true}`
	for _, invalid := range []string{
		strings.Replace(body, `"weekly_limit":6`, `"weekly_limit":-1`, 1),
		strings.Replace(body, `"weekly_limit":6`, `"weekly_limit":0.000000001`, 1),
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
	require.Equal(t, 6.0, store.plan.WeeklyLimit)
	require.Equal(t, []int64{2, 4}, store.plan.GroupIDs)
	require.Equal(t, 7, store.plan.IssuanceLimit)
	require.Zero(t, store.plan.Issued)
}

// TestCreditPackQuotaCommandsHTTP rejects ambiguous or unconfirmed commands.
// Administrators supply a retry key, while users can confirm their own card
// number but cannot supply another recipient or escalate the lifetime permission.
func TestCreditPackQuotaCommandsHTTP(t *testing.T) {
	for _, operation := range []string{"subscriptions.reset_all_quotas.create", "subscriptions.reset_cards.issue"} {
		require.True(t, ManagementOperations[operation].Idempotent)
		require.True(t, ManagementOperations[operation].Sensitive)
	}
	store := &packStoreStub{}
	service := &billing.SubscriptionService{CreditPacks: &billing.CreditPacks{Store: store}}
	admin := NewAdminSubscriptionHandler(service)
	user := NewSubscriptionHandler(service)
	request := func(endpoint gin.HandlerFunc, owner int64, key, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/quota", strings.NewReader(body))
		ctx.Request.Header.Set("Idempotency-Key", key)
		ctx.Params = gin.Params{{Key: "id", Value: "17"}}
		if owner > 0 {
			ctx.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: owner})
		}
		endpoint(ctx)
		return recorder
	}
	const confirmed = `{"confirm":true}`
	for _, endpoint := range []gin.HandlerFunc{admin.ResetAllQuotas, admin.IssueResetCards} {
		require.Equal(t, 401, request(endpoint, 0, "retry", confirmed).Code)
		require.Equal(t, 400, request(endpoint, 11, "retry", `{}`).Code)
		require.Equal(t, 400, request(endpoint, 11, "retry", `{"confirm":true,"user_id":7}`).Code)
	}
	require.Equal(t, 400, request(admin.ResetAllQuotas, 11, "", confirmed).Code)
	require.Empty(t, store.resets)
	reset := request(admin.ResetAllQuotas, 11, "reset", confirmed)
	require.Equal(t, 200, reset.Code)
	require.Contains(t, reset.Body.String(), `"subscriptions":2,"credit_packs":3`)
	require.Equal(t, []bool{false}, store.resets)
	for _, invalid := range []string{
		`{"confirm":true,"kind":"all","grant_id":17}`,
		`{"confirm":true,"kind":"all","card_type":"monthly"}`,
		`{"confirm":true,"kind":"all","card_type":"weekly","reset_total":true}`,
		`{"confirm":true,"kind":"subscription","grant_id":17,"reset_total":true}`,
		`{"confirm":true,"kind":"credit_pack"}`,
	} {
		require.Equal(t, 400, request(admin.IssueResetCards, 11, "issue", invalid).Code)
	}
	require.Zero(t, store.issuer)
	require.Equal(t, 200, request(admin.IssueResetCards, 11, "issue", `{"kind":"credit_pack","grant_id":17,"confirm":true}`).Code)
	require.Equal(t, int64(11), store.issuer)
	require.Equal(t, "issue", store.key)
	require.Equal(t, int64(17), store.issue.GrantID)
	require.Equal(t, 200, request(admin.IssueResetCards, 11, "weekly", `{"kind":"all","card_type":"weekly","confirm":true}`).Code)
	require.Equal(t, billing.ResetCardWeekly, store.issue.CardType)
	require.Equal(t, 401, request(user.UseResetCard, 0, "", confirmed).Code)
	require.Equal(t, 400, request(user.UseResetCard, 77, "", `{"confirm":true,"card_type":"full"}`).Code)
	require.Equal(t, 400, request(user.UseResetCard, 77, "", `{"confirm":true,"reset_total":true}`).Code)
	require.Zero(t, store.cardID)
	require.Equal(t, 200, request(user.UseResetCard, 77, "", confirmed).Code)
	require.Equal(t, int64(77), store.buyer)
	require.Equal(t, int64(17), store.cardID)
}

// TestCreditPackManagementHTTP covers authenticated assignment and grant maintenance.
// The issuer comes from the session, the ID comes from the path, and a
// plan filter cannot accidentally match both numeric namespaces.
func TestCreditPackManagementHTTP(t *testing.T) {
	for _, operation := range []string{"subscriptions.credit_packs.assign", "subscriptions.credit_packs.manage"} {
		require.True(t, ManagementOperations[operation].Idempotent)
		require.True(t, ManagementOperations[operation].Sensitive)
	}
	store := &packStoreStub{}
	handler := NewAdminSubscriptionHandler(&billing.SubscriptionService{CreditPacks: &billing.CreditPacks{Store: store}})
	router := gin.New()
	router.Use(func(ctx *gin.Context) {
		if ctx.GetHeader("Idempotency-Key") != "anonymous" {
			ctx.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 11})
		}
	})
	router.GET("/records", handler.SubscriptionRecords)
	router.POST("/assign", handler.AssignCreditPack)
	router.POST("/:id/manage", handler.ManageCreditPack)
	request := func(method, path, key, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		input := httptest.NewRequest(method, path, strings.NewReader(body))
		input.Header.Set("Idempotency-Key", key)
		router.ServeHTTP(recorder, input)
		return recorder
	}
	const body = `{"user_id":77,"plan_id":9,"revision":2,"validity_days":7,"assigned_by":99,"price":50}`
	require.Equal(t, 401, request("POST", "/assign", "anonymous", body).Code)
	require.Equal(t, 400, request("POST", "/assign", "", body).Code)
	require.Equal(t, 400, request("POST", "/assign", "assign-1", strings.Replace(body, `"validity_days":7`, `"validity_days":0`, 1)).Code)
	require.Zero(t, store.issuer)
	require.Equal(t, 200, request("POST", "/assign", "assign-1", body).Code)
	require.Equal(t, int64(11), store.issuer)
	require.Equal(t, "assign-1", store.key)
	require.Equal(t, billing.CreditPackAssignment{UserID: 77, PlanID: 9, Revision: 2, ValidityDays: 7}, store.assignment)
	require.Zero(t, store.buyer)
	require.Equal(t, 400, request("GET", "/records?plan_id=9", "", "").Code)
	listed := request("GET", "/records?plan_id=9&kind=credit_pack&user_id=77&status=active&page=2&page_size=5", "", "")
	require.Equal(t, 200, listed.Code, listed.Body.String())
	require.Equal(t, 2, store.filter.Page)
	require.Equal(t, 5, store.filter.PageSize)
	require.Equal(t, int64(9), store.filter.PlanID)
	require.Equal(t, int64(77), store.filter.UserID)
	require.Equal(t, "credit_pack", store.filter.Kind)
	for _, field := range []string{`"id":23`, `"assigned_by":11`, `"kind":"credit_pack"`, `"available":1`, `"daily_usage_usd":2`} {
		require.Contains(t, listed.Body.String(), field)
	}
	require.NotContains(t, listed.Body.String(), "not-for-list")
	for _, invalid := range []string{`{"action":"reset","days":1}`, `{"action":"validity"}`, `{"action":"restore","reset_total":true}`, `{"action":"charge"}`} {
		require.Equal(t, 400, request("POST", "/23/manage", "manage-1", invalid).Code)
	}
	require.Zero(t, store.managedID)
	require.Equal(t, 200, request("POST", "/23/manage", "manage-2", `{"id":99,"action":"reset","reset_total":true}`).Code)
	require.Equal(t, int64(23), store.managedID)
}
