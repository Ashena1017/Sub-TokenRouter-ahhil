package billing

import (
	"context"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shopspring/decimal"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// credit_packs.go defines independently metered grants and their funding rules.
// Buyers confirm a revision and a purchase identifier. Administrators supply a
// separate assignment command so a buyer cannot opt out of wallet charging.
// Both paths consume the plan's cumulative issuance allowance. Only completed
// wallet purchases count against the recipient's personal purchase limit.
//
// Automatic billing can split a request across several grants. Each allocation
// captures its grant's window starts and reset sequences so a late task release
// can distinguish its own charges from spending after a reset. Weekly resets
// leave the day, month and lifetime charges available for release.

var (
	creditPackPurchaseKey = regexp.MustCompile(`^[a-zA-Z0-9._:-]{8,128}$`)
	ErrCreditPackInvalid  = apperror.BadRequest("CREDIT_PACK_INVALID", "invalid credit pack terms or purchase details")
	ErrCreditPackChanged  = apperror.Conflict("CREDIT_PACK_CHANGED", "credit pack terms changed or are unavailable")
	ErrCreditPackLimit    = apperror.Conflict("CREDIT_PACK_LIMIT", "credit pack purchase limit reached")
	ErrCreditPackSoldOut  = apperror.Conflict("CREDIT_PACK_SOLD_OUT", "credit pack sold out")
	ErrCreditPackGroup    = apperror.BadRequest("CREDIT_PACK_GROUP", "one or more credit pack groups are unavailable")
)

// CreditPackTerms captures the price, independent spending ceilings and group
// scope of a sale. Empty GroupIDs cover the buyer's authorized groups. Each
// zero period limit leaves that period uncapped, including the seven-day limit.
type CreditPackTerms struct {
	Name         string  `json:"name"`
	Price        float64 `json:"price"`
	Total        float64 `json:"total"`
	DailyLimit   float64 `json:"daily_limit"`
	WeeklyLimit  float64 `json:"weekly_limit"`
	MonthlyLimit float64 `json:"monthly_limit"`
	GroupIDs     []int64 `json:"group_ids"`
}

// CreditPackPlan describes terms for future grants. Issued counts every grant,
// while Purchased counts only the buyer's paid purchases across all revisions.
type CreditPackPlan struct {
	CreditPackTerms
	ID            int64    `json:"id"`
	Revision      int64    `json:"revision"`
	ValidityDays  int      `json:"validity_days"`
	PurchaseLimit int      `json:"purchase_limit"`
	IssuanceLimit int      `json:"issuance_limit"`
	Issued        int64    `json:"issued"`
	Enabled       bool     `json:"enabled"`
	Purchased     int      `json:"purchased"`
	GroupNames    []string `json:"group_names"`
}

// CreditPack is one issued grant. Available is bounded by lifetime, daily,
// weekly and monthly credit and becomes zero upon revocation or expiry.
// WeekStart and WeeklyResetEpoch identify the period charged by a reservation.
// WeeklyResetAt is present when a capped week renews before the grant expires.
type CreditPack struct {
	CreditPackTerms
	WeekStart        time.Time  `json:"-"`
	WeeklyResetEpoch int64      `json:"-"`
	WeeklyResetAt    *time.Time `json:"weekly_reset_at,omitempty"`
	Granted          bool       `json:"granted"`              // issued by an administrator
	RevokedAt        *time.Time `json:"revoked_at,omitempty"` // optional administrative revocation timestamp
	ResetEpoch       int64      `json:"-"`                    // last manual reset sequence
	ID               int64      `json:"id"`
	PlanID           int64      `json:"plan_id"`
	StartsAt         time.Time  `json:"starts_at"`
	ExpiresAt        time.Time  `json:"expires_at"`
	Used             float64    `json:"used"`
	DailyUsed        float64    `json:"daily_used"`
	WeeklyUsed       float64    `json:"weekly_used"`
	MonthlyUsed      float64    `json:"monthly_used"`
	Available        float64    `json:"available"`
	GroupNames       []string   `json:"group_names"`
}

// CreditPackPurchase identifies one confirmation for the authenticated payer.
type CreditPackPurchase struct {
	PlanID     int64  `json:"plan_id"`
	Revision   int64  `json:"revision"`
	PurchaseID string `json:"purchase_id"`
}

// CreditPackReader returns spendable grants in expiry order for admission.
type CreditPackReader interface {
	AvailableCreditPacks(ctx context.Context, userID int64, groupIDs ...int64) ([]CreditPack, error)
}

// CreditPackRepository owns catalog snapshots and transactional grant operations.
// Plans uses user ID zero for administrators who can see unlisted offers.
type CreditPackRepository interface {
	CreditPackReader
	QuotaResetRepository
	Plans(ctx context.Context, userID int64) ([]CreditPackPlan, error)
	Owned(ctx context.Context, userID int64) ([]CreditPack, error)
	Save(ctx context.Context, plan CreditPackPlan) (int64, error)
	Purchase(ctx context.Context, userID int64, input CreditPackPurchase) (int64, error)
	// Assign consumes one issuance slot for the authenticated administrator's request.
	Assign(ctx context.Context, adminID int64, key string, input CreditPackAssignment) (int64, error)
	// Manage updates a specific grant and returns the recipient for cache invalidation.
	Manage(ctx context.Context, packID int64, change CreditPackChange) (int64, error)
	// Records returns a filtered page of both grant types with their usage details.
	Records(ctx context.Context, filter SubscriptionRecordFilter) ([]SubscriptionRecord, int64, error)
}

// CreditPacks validates plan terms and grant commands. Purchases, assignments
// and individual maintenance commands refresh the recipient's cached billing
// state once the repository confirms the write.
type CreditPacks struct {
	Store      CreditPackRepository
	Invalidate func(context.Context, int64)
}

// Save rejects prices or limits that would change at wallet precision and
// normalizes group membership on a copy of the administrator's draft.
func (service *CreditPacks) Save(ctx context.Context, plan CreditPackPlan) (int64, error) {
	plan.Name = strings.TrimSpace(plan.Name)
	if plan.Name == "" || utf8.RuneCountInString(plan.Name) > 100 || plan.ID < 0 ||
		(plan.ID > 0 && plan.Revision < 1) || plan.ValidityDays < 1 || plan.ValidityDays > 36500 ||
		plan.PurchaseLimit < 0 || plan.PurchaseLimit > math.MaxInt32 || plan.IssuanceLimit < 0 ||
		plan.IssuanceLimit > math.MaxInt32 || plan.Price <= 0 || plan.Total <= plan.Price {
		return 0, ErrCreditPackInvalid
	}
	for _, amount := range []float64{plan.Price, plan.Total, plan.DailyLimit, plan.WeeklyLimit, plan.MonthlyLimit} {
		if math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 || amount >= 1e12 || QuantizeUsageBillingAmount(amount) != amount {
			return 0, ErrCreditPackInvalid
		}
	}
	plan.GroupIDs = append([]int64{}, plan.GroupIDs...)
	slices.Sort(plan.GroupIDs)
	plan.GroupIDs = slices.Compact(plan.GroupIDs)
	if len(plan.GroupIDs) > 0 && plan.GroupIDs[0] <= 0 {
		return 0, ErrCreditPackGroup
	}
	return service.Store.Save(ctx, plan)
}

// Purchase accepts an actor-scoped retry ID. Cache invalidation can finish
// after a buyer disconnects immediately following the database commit.
// @project-doc docs/domains/payments_and_entitlements.md#credit_packs
func (service *CreditPacks) Purchase(ctx context.Context, userID int64, input CreditPackPurchase) (int64, error) {
	if !creditPackPurchaseKey.MatchString(input.PurchaseID) || userID <= 0 || input.PlanID <= 0 || input.Revision <= 0 {
		return 0, ErrCreditPackInvalid
	}
	packID, err := service.Store.Purchase(ctx, userID, input)
	if err != nil {
		return 0, err
	}
	service.invalidateUser(ctx, userID)
	return packID, nil
}

// invalidateUser refreshes the payer after commit even when the browser has
// disconnected. Fixtures without a cache do not need an invalidator.
func (service *CreditPacks) invalidateUser(ctx context.Context, userID int64) {
	if service.Invalidate != nil {
		invalidateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		service.Invalidate(invalidateCtx, userID)
	}
}

// AllocateCreditPacks spends locked grants in expiry order at the group rate.
// The uncovered amount returns to the original basis before regular subscriptions
// apply their own rates. Each allocation retains the windows needed for refunds.
func AllocateCreditPacks(packs []CreditPack, amount, rate float64, day, month time.Time) (SubscriptionAllocationPlan, error) {
	if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return SubscriptionAllocationPlan{}, ErrCreditPackInvalid
	}
	price := decimal.NewFromFloat(rate)
	remaining := decimal.NewFromFloat(amount).Mul(price).Round(10)
	var charged decimal.Decimal
	var allocations []BillingAllocation
	for _, pack := range packs {
		if !remaining.IsPositive() {
			break
		}
		if pack.Available <= 0 {
			continue
		}
		debit := decimal.Min(remaining, decimal.NewFromFloat(pack.Available))
		charged = charged.Add(debit)
		remaining = remaining.Sub(debit)
		allocations = append(allocations, BillingAllocation{
			Type: BillingAllocationTypeCreditPack, CreditPackID: pack.ID,
			AmountUSD: debit.InexactFloat64(), BaseAmountUSD: debit.Div(price).InexactFloat64(), RateMultiplier: rate,
			PackDay: day.Unix(), PackMonth: month.Unix(), PackEpoch: pack.ResetEpoch,
			PackWeek: pack.WeekStart.UnixMicro(), PackWeekEpoch: pack.WeeklyResetEpoch,
		})
	}
	return SubscriptionAllocationPlan{
		Remaining: remaining.Div(price).InexactFloat64(), SubscriptionAmount: charged.InexactFloat64(), Allocations: allocations,
	}, nil
}
