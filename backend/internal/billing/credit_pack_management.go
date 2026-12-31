package billing

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
)

// credit_pack_management.go defines the commands available to administrators
// and the records shown on the user subscription page. A plan or grant number
// can refer to two unrelated rows. The list keeps the kind next to the number
// through filtering, sorting and selection. The write endpoints select their
// own grant family before decoding the command.
//
// A manual assignment has an authenticated issuer and its own replay key.
// Its duration comes from the administrator, while its limits and groups come
// from the selected plan revision. The administrator cannot supply an amount
// to take from the recipient's wallet.

// CreditPackAssignment grants one copy of a particular plan revision.
type CreditPackAssignment struct {
	UserID       int64 `json:"user_id" binding:"required,gt=0"`                  // recipient account identifier
	PlanID       int64 `json:"plan_id" binding:"required,gt=0"`                  // credit plan identifier
	Revision     int64 `json:"revision" binding:"required,gt=0"`                 // selected terms revision
	ValidityDays int   `json:"validity_days" binding:"required,min=1,max=36500"` // duration in calendar days
}

// CreditPackChange selects a single maintenance operation on an issued pack.
type CreditPackChange struct {
	Action string `json:"action" binding:"required,oneof=validity reset revoke restore"` // requested administrative operation
	Days   int    `json:"days,omitempty"`                                                // target remaining calendar days
	// ResetTotal also clears lifetime usage when the operator confirms a full reset.
	ResetTotal bool `json:"reset_total,omitempty"`
}

// SubscriptionRecordFilter scopes both grant sources before server-side pagination.
type SubscriptionRecordFilter struct {
	pagination.PaginationParams        // shared page and ordering
	UserID                      int64  // optional recipient identifier
	PlanID                      int64  // optional source plan identifier
	Kind                        string // optional plan family
	Status                      string // optional effective lifecycle state
}

// SubscriptionRecord carries common grant fields and the extra pack amounts
// needed for the administrator table. The HTTP mapper serializes Grant through
// the same allowlist used for regular subscriptions.
type SubscriptionRecord struct {
	Grant      UserSubscription `json:"-"`           // shared grant display fields
	Kind       string           `json:"kind"`        // grant identifier namespace
	Email      string           `json:"email"`       // current recipient email
	Username   string           `json:"username"`    // current recipient name
	PlanName   string           `json:"plan_name"`   // displayed plan name
	AssignedBy *int64           `json:"assigned_by"` // optional issuer identifier
	// Total, Used and Available apply to packs. Available also accounts for
	// expiry, revocation and the remaining daily, weekly and monthly allowances.
	Total     float64 `json:"total"`     // issued lifetime credit
	Used      float64 `json:"used"`      // consumed lifetime credit
	Available float64 `json:"available"` // currently usable credit
}

// Assign validates the issuer, recipient and retry identity before reserving
// one issuance slot. The caller supplies the administrator from authentication
// and reuses the same key when retrying the same grant.
func (service *CreditPacks) Assign(ctx context.Context, adminID int64, key string, input CreditPackAssignment) (int64, error) {
	if adminID <= 0 || input.UserID <= 0 || input.PlanID <= 0 || input.Revision <= 0 ||
		input.ValidityDays < 1 || input.ValidityDays > 36500 || !creditPackPurchaseKey.MatchString(key) {
		return 0, ErrCreditPackInvalid
	}
	id, err := service.Store.Assign(ctx, adminID, key, input)
	if err != nil {
		return 0, err
	}
	service.invalidateUser(ctx, input.UserID)
	return id, nil
}

// Manage rejects commands with arguments belonging to other actions. A reset
// clears daily, weekly and monthly usage and requires separate consent to clear
// the lifetime counter. The store identifies the recipient from the grant.
func (service *CreditPacks) Manage(ctx context.Context, packID int64, change CreditPackChange) error {
	if packID <= 0 || (change.Action != "reset" && change.ResetTotal) || (change.Action != "validity" && change.Days != 0) {
		return ErrCreditPackInvalid
	}
	switch change.Action {
	case "validity":
		if change.Days < 1 || change.Days > 36500 {
			return ErrCreditPackInvalid
		}
	case "reset", "revoke", "restore":
	default:
		return ErrCreditPackInvalid
	}
	userID, err := service.Store.Manage(ctx, packID, change)
	if err != nil {
		return err
	}
	service.invalidateUser(ctx, userID)
	return nil
}

// SubscriptionRecords loads one combined page. Regular grants use their own
// rolling window rules. The pack store already evaluates calendar counters in
// the site timezone, so applying regular reset rules would hide valid usage.
func (service *SubscriptionService) SubscriptionRecords(ctx context.Context, filter SubscriptionRecordFilter) ([]SubscriptionRecord, int64, error) {
	if filter.UserID < 0 || filter.PlanID < 0 || (filter.PlanID > 0 && filter.Kind == "") ||
		(filter.Kind != "" && filter.Kind != "subscription" && filter.Kind != "credit_pack") {
		return nil, 0, ErrCreditPackInvalid
	}
	switch filter.Status {
	case "", SubscriptionStatusActive, SubscriptionStatusExpired, SubscriptionStatusPending, SubscriptionStatusRevoked, SubscriptionStatusSuspended:
	default:
		return nil, 0, ErrCreditPackInvalid
	}
	records, total, err := service.CreditPacks.Store.Records(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	for index := range records {
		if records[index].Kind == "subscription" {
			records[index].Grant.normalizeExpiredWindows(service.clock.calendar())
		}
	}
	return records, total, nil
}
