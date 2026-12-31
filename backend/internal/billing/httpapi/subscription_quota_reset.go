package httpapi

import (
	"context"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/idempotency"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// subscription_quota_reset.go separates immediate administrator resets from
// issuance and redemption. The two administrator commands have different
// replay scopes. Neither accepts list filters, since a caller who supplies a
// user filter could otherwise mistake a site-wide command for a personal one.
//
// A card owner supplies the card number and confirms consumption. The session
// supplies the owner, and the persisted card supplies the grant and permission
// to restore lifetime credit. Strict decoding rejects attempts to override
// those choices before the transaction starts.

// resetAllRequest requires consent to reset every active grant on the site.
type resetAllRequest struct {
	Confirm    bool `json:"confirm" binding:"required"` // Site-wide reset confirmation.
	ResetTotal bool `json:"reset_total"`                // Restore lifetime credit.
}

// resetCardIssueResult reports the number of newly issued grant-specific cards.
type resetCardIssueResult struct {
	Issued int64 `json:"issued"` // Number of cards issued.
}

// ResetAllQuotas submits an immediate reset under the authenticated administrator's
// replay identity. A separate opt-in controls whether the operation also restores
// lifetime credit on active packs.
// @project-doc docs/interfaces/http_api.md#credit_pack_api
func (handler *AdminSubscriptionHandler) ResetAllQuotas(ctx *gin.Context) {
	var input resetAllRequest
	if _, ok := bindQuotaCommand(ctx, &input); !ok {
		return
	}
	handler.ExecuteAdminIdempotentJSON(ctx, "admin.subscriptions.reset_all_quotas", input,
		handler.DefaultWriteIdempotencyTTL(), func(request context.Context) (any, error) {
			return handler.subscriptionService.CreditPacks.Store.ResetAllQuotas(request, input.ResetTotal)
		})
}

// IssueResetCards checks the target before claiming the administrator's replay
// key. Only a named all scope permits site-wide issuance. Individual grants
// derive their recipient from the selected record.
func (handler *AdminSubscriptionHandler) IssueResetCards(ctx *gin.Context) {
	var input billing.ResetCardIssue
	key, ok := bindQuotaCommand(ctx, &input)
	if !ok {
		return
	}
	if !input.Valid() {
		httpx.BadRequest(ctx, "Invalid reset card target")
		return
	}
	issuer := adminID(ctx)
	handler.ExecuteAdminIdempotentJSON(ctx, "admin.subscriptions.issue_reset_cards", input,
		handler.DefaultWriteIdempotencyTTL(), func(request context.Context) (any, error) {
			count, err := handler.subscriptionService.CreditPacks.Store.IssueResetCards(request, issuer, key, input)
			return resetCardIssueResult{Issued: count}, err
		})
}

// bindQuotaCommand rejects anonymous, unconfirmed or unkeyed administrator
// requests even when the coordinator runs in observation mode. A false result
// means the handler already sent an error response.
func bindQuotaCommand(ctx *gin.Context, input any) (string, bool) {
	if adminID(ctx) <= 0 {
		httpx.Unauthorized(ctx, "Administrator identity required")
		return "", false
	}
	if ctx.Request.URL.RawQuery != "" || httpx.BindJSONStrict(ctx, input) != nil {
		httpx.BadRequest(ctx, "Confirm the quota command and omit list filters")
		return "", false
	}
	key, err := idempotency.NormalizeIdempotencyKey(ctx.GetHeader(httpx.HeaderIdempotencyKey))
	if err != nil {
		httpx.ErrorFrom(ctx, err)
		return "", false
	}
	if key == "" {
		httpx.ErrorFrom(ctx, idempotency.ErrIdempotencyKeyRequired)
		return "", false
	}
	return key, true
}

// UseResetCard redeems a confirmed card for the signed-in account. The store
// checks ownership and expiry together and rejects any further use after a
// successful reset.
func (handler *SubscriptionHandler) UseResetCard(ctx *gin.Context) {
	subject, ok := authctx.GetAuthSubjectFromContext(ctx)
	if !ok || subject.UserID <= 0 {
		httpx.Unauthorized(ctx, "User not found in context")
		return
	}
	var input struct {
		Confirm bool `json:"confirm" binding:"required"` // Owner confirmed redemption.
	}
	cardID, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	if err != nil || cardID <= 0 || httpx.BindJSONStrict(ctx, &input) != nil {
		httpx.BadRequest(ctx, "Select a reset card and confirm its use")
		return
	}
	result, err := handler.subscriptionService.CreditPacks.Store.UseResetCard(ctx.Request.Context(), subject.UserID, cardID)
	if err != nil {
		httpx.ErrorFrom(ctx, err)
		return
	}
	httpx.Success(ctx, result)
}
