package httpapi

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// credit_packs.go serves the authenticated buyer's catalog and the administrator's
// sales controls. The server derives ownership from the session and plan identity
// from the route, leaving issuance and purchase counts under database control.

// creditPackCatalog combines sale offers with the authenticated owner's holdings.
type creditPackCatalog struct {
	Plans      []billing.CreditPackPlan `json:"plans"`       // Available plan offers.
	Packs      []billing.CreditPack     `json:"packs"`       // Historical and current grants.
	ResetCards []billing.ResetCard      `json:"reset_cards"` // Unspent, unexpired reset cards.
}

type creditPackPlanRequest struct {
	billing.CreditPackTerms
	Revision      int64 `json:"revision"`
	ValidityDays  int   `json:"validity_days" binding:"required"`
	PurchaseLimit int   `json:"purchase_limit"`
	IssuanceLimit int   `json:"issuance_limit"`
	Enabled       bool  `json:"enabled"`
}

type creditPackID struct {
	ID int64 `json:"id"`
}

// CreditPackCatalog returns sale terms, personal grants and unspent reset cards.
// Each read uses the account from authentication, including cards for regular
// subscriptions when no credit packs are on sale.
// @project-doc docs/interfaces/http_api.md#credit_pack_api
func (handler *SubscriptionHandler) CreditPackCatalog(ctx *gin.Context) {
	subject, ok := authctx.GetAuthSubjectFromContext(ctx)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(ctx, "User not found in context")
		return
	}
	store := handler.subscriptionService.CreditPacks.Store
	plans, err := store.Plans(ctx.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(ctx, err)
		return
	}
	packs, err := store.Owned(ctx.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(ctx, err)
		return
	}
	cards, err := store.ResetCards(ctx.Request.Context(), subject.UserID)
	if err != nil {
		response.ErrorFrom(ctx, err)
		return
	}
	response.Success(ctx, creditPackCatalog{Plans: plans, Packs: packs, ResetCards: cards})
}

func (handler *SubscriptionHandler) PurchaseCreditPack(ctx *gin.Context) {
	subject, ok := authctx.GetAuthSubjectFromContext(ctx)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(ctx, "User not found in context")
		return
	}
	var input billing.CreditPackPurchase
	if err := ctx.ShouldBindJSON(&input); err != nil {
		response.ErrorFrom(ctx, billing.ErrCreditPackInvalid)
		return
	}
	id, err := handler.subscriptionService.CreditPacks.Purchase(ctx.Request.Context(), subject.UserID, input)
	if err != nil {
		response.ErrorFrom(ctx, err)
		return
	}
	response.Success(ctx, creditPackID{ID: id})
}

func (handler *AdminSubscriptionHandler) CreditPackPlans(ctx *gin.Context) {
	plans, err := handler.subscriptionService.CreditPacks.Store.Plans(ctx.Request.Context(), 0)
	if err != nil {
		response.ErrorFrom(ctx, err)
		return
	}
	response.Success(ctx, plans)
}

func (handler *AdminSubscriptionHandler) SaveCreditPackPlan(ctx *gin.Context) {
	var input creditPackPlanRequest
	if err := ctx.ShouldBindJSON(&input); err != nil {
		response.ErrorFrom(ctx, billing.ErrCreditPackInvalid)
		return
	}
	plan := billing.CreditPackPlan{
		CreditPackTerms: input.CreditPackTerms, Revision: input.Revision, ValidityDays: input.ValidityDays,
		PurchaseLimit: input.PurchaseLimit, IssuanceLimit: input.IssuanceLimit, Enabled: input.Enabled,
	}
	if rawID := ctx.Param("id"); rawID != "" {
		id, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || id <= 0 {
			response.ErrorFrom(ctx, billing.ErrCreditPackInvalid)
			return
		}
		plan.ID = id
	}
	id, err := handler.subscriptionService.CreditPacks.Save(ctx.Request.Context(), plan)
	if err != nil {
		response.ErrorFrom(ctx, err)
		return
	}
	response.Success(ctx, creditPackID{ID: id})
}
