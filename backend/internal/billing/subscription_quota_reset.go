package billing

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// subscription_quota_reset.go defines immediate resets and cards that let a
// recipient choose when to reset usage. An administrator selects a particular
// grant by its source and row number, or issues a card to every current owner.
// An account with several grants receives one card per site-wide issue.
//
// Card redemption takes its scope from storage. The recipient can select a
// card but cannot choose a different grant or add permission to restore
// lifetime credit. A direct administrator reset has a separate entry point
// because it takes effect immediately for everyone.

var (
	// These errors distinguish an unusable card from a valid card that the owner can save for later.
	ErrResetCardUnavailable = apperror.Conflict("RESET_CARD_UNAVAILABLE", "reset card unavailable or expired")
	ErrNoResettableUsage    = apperror.Conflict("NO_RESETTABLE_USAGE", "no active grant has usage to reset")
)

// QuotaResetResult counts the grants updated in each of the two catalogs.
type QuotaResetResult struct {
	Subscriptions int64 `json:"subscriptions"` // Regular grants reset.
	CreditPacks   int64 `json:"credit_packs"`  // Credit packs reset.
}

// ResetCardIssue selects one active grant or every active grant owner.
type ResetCardIssue struct {
	Confirm bool `json:"confirm" binding:"required"` // Administrator confirmed issuance.
	// Kind and GrantID identify an issued row in one catalog. Only the all scope omits the row identifier and deduplicates recipients.
	Kind    string `json:"kind" binding:"required,oneof=all subscription credit_pack"` // Grant source or all.
	GrantID int64  `json:"grant_id,omitempty"`                                         // Issued grant identifier.
	// ResetTotal permits restoration of lifetime pack credit when the recipient spends the card.
	ResetTotal bool `json:"reset_total"`
}

// ResetCard describes one available card in the authenticated owner's catalog.
type ResetCard struct {
	ID         int64     `json:"id"`          // Individual card identifier.
	Kind       string    `json:"kind"`        // Grant source or all.
	GrantID    int64     `json:"grant_id"`    // Zero for account-wide cards.
	PlanName   string    `json:"plan_name"`   // Target grant label.
	ResetTotal bool      `json:"reset_total"` // Restores lifetime credit.
	IssuedAt   time.Time `json:"issued_at"`   // Earliest redemption time.
	ExpiresAt  time.Time `json:"expires_at"`  // Exclusive redemption deadline.
}

// QuotaResetRepository applies quota changes across both grant families. It
// resolves owners from stored grants and spends a card in the same transaction
// as the corresponding usage reset.
type QuotaResetRepository interface {
	// ResetAllQuotas restarts every active grant's windows in one operation.
	ResetAllQuotas(ctx context.Context, resetTotal bool) (QuotaResetResult, error)
	// IssueResetCards records one card per distinct recipient of the command.
	IssueResetCards(ctx context.Context, issuer int64, key string, input ResetCardIssue) (int64, error)
	// ResetCards lists the owner's unspent cards in expiration order.
	ResetCards(ctx context.Context, userID int64) ([]ResetCard, error)
	// UseResetCard applies the stored scope only to the authenticated owner's grants.
	UseResetCard(ctx context.Context, userID, cardID int64) (QuotaResetResult, error)
}

// Valid reports whether the administrator confirmed one unambiguous target.
// A missing row number cannot widen a targeted issue to every user, and a
// regular subscription has no lifetime credit to restore.
func (input ResetCardIssue) Valid() bool {
	if !input.Confirm {
		return false
	}
	switch input.Kind {
	case "all":
		return input.GrantID == 0
	case "subscription":
		return input.GrantID > 0 && !input.ResetTotal
	case "credit_pack":
		return input.GrantID > 0
	default:
		return false
	}
}
