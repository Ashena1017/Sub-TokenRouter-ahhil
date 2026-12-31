package httpapi

import (
	"context"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/httpapi/dto"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// credit_pack_management.go exposes the administrator grant timeline and pack
// commands. The timeline uses the regular subscription display fields for both
// sources, with the kind identifying the appropriate management endpoint.
// A numeric identifier alone cannot tell the two sources apart. Pack commands
// never pass through regular subscription assignment or maintenance.
//
// Assignment takes its issuer from the authenticated request and passes the
// retry key through to the issuance transaction. Maintenance includes the
// grant identifier in the replay payload so changing the path cannot replay
// a successful operation intended for another grant.

// subscriptionRecordResponse exposes the grant summary and its source-specific amounts.
type subscriptionRecordResponse struct {
	dto.UserSubscription       // shared subscription display fields
	billing.SubscriptionRecord // source and administrative details
}

// packCommand identifies a particular grant and one requested administrative change.
type packCommand struct {
	PackID int64                    `json:"pack_id"` // issued pack identifier
	Change billing.CreditPackChange `json:"change"`  // requested maintenance operation
}

// SubscriptionRecords returns one page of grants with source-qualified plan
// filters. The regular subscription endpoint keeps its existing response for
// consumers that assume all IDs identify regular grants.
// @project-doc docs/interfaces/http_api.md#credit_pack_api
func (handler *AdminSubscriptionHandler) SubscriptionRecords(ctx *gin.Context) {
	userID, userErr := strconv.ParseInt(ctx.DefaultQuery("user_id", "0"), 10, 64)
	planID, planErr := strconv.ParseInt(ctx.DefaultQuery("plan_id", "0"), 10, 64)
	if userErr != nil || planErr != nil {
		httpx.BadRequest(ctx, "Invalid subscription filter")
		return
	}
	filter := billing.SubscriptionRecordFilter{
		UserID: userID, PlanID: planID, Kind: ctx.Query("kind"), Status: ctx.Query("status"),
	}
	filter.Page, filter.PageSize = httpx.ParsePagination(ctx)
	filter.SortBy = ctx.Query("sort_by")
	filter.SortOrder = ctx.Query("sort_order")
	records, total, err := handler.subscriptionService.SubscriptionRecords(ctx.Request.Context(), filter)
	if err != nil {
		httpx.ErrorFrom(ctx, err)
		return
	}
	items := make([]subscriptionRecordResponse, 0, len(records))
	for index := range records {
		items = append(items, subscriptionRecordResponse{
			UserSubscription:   dto.UserSubscriptionFromServiceBase(&records[index].Grant),
			SubscriptionRecord: records[index],
		})
	}
	httpx.Paginated(ctx, items, total, filter.Page, filter.PageSize)
}

// AssignCreditPack issues one grant under the authenticated administrator's
// identity. The key identifies the same command at the HTTP layer and in
// the database if a retry follows an interrupted response.
func (handler *AdminSubscriptionHandler) AssignCreditPack(ctx *gin.Context) {
	issuer := adminID(ctx)
	if issuer <= 0 {
		httpx.Unauthorized(ctx, "Administrator identity required")
		return
	}
	var input billing.CreditPackAssignment
	if err := ctx.ShouldBindJSON(&input); err != nil {
		httpx.ErrorFrom(ctx, billing.ErrCreditPackInvalid)
		return
	}
	key := ctx.GetHeader(httpx.HeaderIdempotencyKey)
	handler.ExecuteAdminIdempotentJSON(ctx, "admin.credit_packs.assign", input, handler.DefaultWriteIdempotencyTTL(), func(request context.Context) (any, error) {
		id, err := handler.subscriptionService.CreditPacks.Assign(request, issuer, key, input)
		return creditPackID{ID: id}, err
	})
}

// ManageCreditPack binds the grant ID from the path. Administrator middleware
// authenticates the caller before the command executor checks the requested
// action and its target for retries.
func (handler *AdminSubscriptionHandler) ManageCreditPack(ctx *gin.Context) {
	id, err := strconv.ParseInt(ctx.Param("id"), 10, 64)
	var change billing.CreditPackChange
	if err != nil || id <= 0 || ctx.ShouldBindJSON(&change) != nil {
		httpx.ErrorFrom(ctx, billing.ErrCreditPackInvalid)
		return
	}
	command := packCommand{PackID: id, Change: change}
	handler.ExecuteAdminIdempotentJSON(ctx, "admin.credit_packs.manage", command, handler.DefaultWriteIdempotencyTTL(), func(request context.Context) (any, error) {
		return creditPackID{ID: id}, handler.subscriptionService.CreditPacks.Manage(request, id, change)
	})
}
