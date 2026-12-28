package httpapi

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// admin_balance_alert.go reads and replaces per-account administrator alerts.
// Only administrator routes expose this setting. The backend supplies the
// destination for display, and the request accepts no recipient or personal
// notification preferences that could redirect the message.

// UpdateBalanceAlertRequest selects whether the administrator monitors this account.
type UpdateBalanceAlertRequest struct {
	// Enabled must be explicit so an incomplete request cannot silently disable an existing alert.
	Enabled *bool `json:"enabled" binding:"required"`
	// Threshold must be a positive wallet amount when enabled. Disabling clears the cutoff.
	Threshold float64 `json:"threshold"`
}

// GetBalanceAlert returns the administrator's current cutoff for one live user.
// The response includes the fixed recipient for display, even when the account
// has never had a threshold configured.
func (handler *AdminUserHandler[K]) GetBalanceAlert(request *gin.Context) {
	userID, err := strconv.ParseInt(request.Param("id"), 10, 64)
	if err != nil || userID <= 0 {
		httpx.BadRequest(request, "Invalid user ID")
		return
	}
	threshold, err := handler.adminService.GetUserBalanceAlert(request.Request.Context(), userID)
	if err != nil {
		httpx.ErrorFrom(request, err)
		return
	}
	httpx.Success(request, gin.H{
		"enabled":         threshold > 0,
		"threshold":       threshold,
		"recipient_email": identity.AdminBalanceAlertRecipient,
	})
}

// UpdateBalanceAlert validates an explicit enablement choice and the wallet's
// decimal precision before replacing the setting. Disabled alerts always store
// zero. Unknown JSON fields cannot override the server-owned recipient.
func (handler *AdminUserHandler[K]) UpdateBalanceAlert(request *gin.Context) {
	userID, err := strconv.ParseInt(request.Param("id"), 10, 64)
	if err != nil || userID <= 0 {
		httpx.BadRequest(request, "Invalid user ID")
		return
	}
	var input UpdateBalanceAlertRequest
	if err := request.ShouldBindJSON(&input); err != nil || input.Enabled == nil {
		httpx.BadRequest(request, "Invalid balance alert settings")
		return
	}
	if !*input.Enabled {
		input.Threshold = 0
	} else {
		_, fraction, _ := strings.Cut(strconv.FormatFloat(input.Threshold, 'f', -1, 64), ".")
		if input.Threshold <= 0 || input.Threshold >= 1e12 || len(fraction) > 8 {
			httpx.BadRequest(request, "Enter a positive balance threshold below 1000000000000 with at most 8 decimal places")
			return
		}
	}
	if err := handler.adminService.SetUserBalanceAlert(request.Request.Context(), userID, input.Threshold); err != nil {
		httpx.ErrorFrom(request, err)
		return
	}
	httpx.Success(request, gin.H{"enabled": *input.Enabled, "threshold": input.Threshold})
}
