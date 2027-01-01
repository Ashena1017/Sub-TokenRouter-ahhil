package app

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// usage_concurrency.go projects active gateway requests onto the usage page's
// filters. Completed usage records cannot identify requests still holding a
// slot, and a provider can serve several users and groups at the same time.
// Each provider member therefore carries a bounded snapshot of the admission
// decisions. Release and expiration remove the snapshot with the slot.
//
// The scheduler treats the label as opaque. The application joins the
// authenticated actor, route and entry protocol here, without serializing a
// credential, request body or context. Pricing rules are consulted only when
// an administrator filters by unit, never during slot acquisition.

// providerSlotRequest stores only the dimensions available before completion.
// The containing Redis key supplies the provider ID. When a task has no fixed
// unit, the pricing identity and protocol supply the live billing-mode filter.
type providerSlotRequest struct {
	usage.InFlightRequest
	PriceModel string              `json:"p,omitempty"` // alternate group pricing identity
	Unit       pricing.BillingMode `json:"a,omitempty"` // endpoint unit before price overrides
}

// providerSlotLabel snapshots the current attempt. A route plan supersedes the
// key's default group, while client model evidence precedes redirected names.
// System work has no customer ownership, even when an administrator started it.
func providerSlotLabel(ctx context.Context) string {
	request := providerSlotRequest{InFlightRequest: usage.InFlightRequestFromContext(ctx)}
	if system, ok := usage.SystemRequestFromContext(ctx); ok {
		request.InFlightRequest = usage.InFlightRequest{
			Source: system.Source, GroupID: system.GroupID, Model: system.RequestedModel,
		}
	} else if access, ok := apikey.AccessSnapshotFromContext(ctx); ok {
		request.UserID = access.ActorUserID
		request.KeyID = access.KeyID
		if access.TeamID != nil {
			request.TeamID = *access.TeamID
		}
		if key := access.KeyView(); key != nil && key.GroupID != nil {
			request.GroupID = *key.GroupID
		}
	}
	request.RequestID = cmp.Or(request.RequestID, telemetry.RequestIDValue(ctx))
	request.Source = cmp.Or(request.Source, usage.SourceUser)
	request.RequestType = cmp.Or(request.RequestType, usage.RequestTypeSync)
	plan, _ := requeststate.RoutePlanFromContext(ctx)
	if plan.GroupID() > 0 {
		request.GroupID = plan.GroupID()
	}
	models := plan.Models()
	client, _ := ctx.Value(telemetry.ClientModel).(string)
	observed, _ := ctx.Value(telemetry.Model).(string)
	request.Model = strings.TrimSpace(cmp.Or(request.Model, client, observed, models.ClientModel, models.RequestedModel))
	priceModel := models.RequestedModel
	if models.BillingModelSource == routing.BillingModelSourceGroupMapped {
		priceModel = models.GroupMappedModel
	}
	if priceModel != request.Model && len(priceModel) <= 256 {
		request.PriceModel = priceModel
	}
	if len(request.Model) > 256 {
		request.Model = ""
	}
	if len(request.RequestID) > 128 {
		request.RequestID = ""
	}
	entry, _ := requeststate.ClientProtocolFromContext(ctx)
	switch cmp.Or(entry, plan.ClientProtocol()) {
	case protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits:
		request.Unit = pricing.BillingModeImage
	case protocol.ProtocolVideosGenerations, protocol.ProtocolVideosEdits, protocol.ProtocolVideosExtensions:
		request.Unit = pricing.BillingModeVideo
	case protocol.ProtocolDeepSeekSearch, protocol.ProtocolDeepSeekFetch, protocol.ProtocolDeepSeekOCR,
		protocol.ProtocolDeepSeekTTS, protocol.ProtocolDeepSeekASR:
		request.BillingMode = pricing.BillingModePerRequest
	case protocol.ProtocolWebSearch:
		request.Model = "grok-web-search"
	case protocol.ProtocolXSearch:
		request.Model = "grok-x-search"
	}
	encoded, _ := json.Marshal(request)
	return string(encoded)
}

// providerSlotMatcher returns nil for site-wide and provider-only counts so
// Redis can sum them without returning members. Other selections require one
// label to satisfy every predicate. Unlabelled slots cannot prove a match.
// The per-sample map reuses each group and model price lookup across slots.
// The system source selector accepts every recorded source except user traffic.
// Callers evaluate the returned matcher serially because its price cache is
// shared across evaluations and has no synchronization.
func providerSlotMatcher(ctx context.Context, filters usage.UsageLogFilters, prices *billing.PriceResolver) func(string) bool {
	source := filters.RequestSource
	if source == "all" {
		source = ""
	}
	if filters.UserID == 0 && filters.APIKeyID == 0 && filters.GroupID == 0 && filters.TeamID == 0 &&
		filters.Model == "" && filters.RequestID == "" && source == "" && filters.RequestType == nil &&
		filters.Stream == nil && filters.NativeCompactionV2 == nil && filters.BillingType == nil && filters.BillingMode == "" {
		return nil
	}
	type priceKey struct {
		groupID int64
		model   string
	}
	units := make(map[priceKey]pricing.BillingMode)
	return func(label string) bool {
		var request providerSlotRequest
		if label == "" || json.Unmarshal([]byte(label), &request) != nil || request.Source == "" {
			return false
		}
		if source != "" && source != request.Source && (source != "system" || request.Source == usage.SourceUser) {
			return false
		}
		stream, _ := usage.ApplyLegacyRequestFields(request.RequestType, false, false)
		if filters.UserID != 0 && filters.UserID != request.UserID ||
			filters.APIKeyID != 0 && filters.APIKeyID != request.KeyID ||
			filters.GroupID != 0 && filters.GroupID != request.GroupID ||
			filters.TeamID != 0 && filters.TeamID != request.TeamID ||
			filters.Model != "" && filters.Model != request.Model ||
			filters.RequestID != "" && filters.RequestID != request.RequestID ||
			filters.RequestType != nil && *filters.RequestType != int16(request.RequestType) ||
			filters.Stream != nil && *filters.Stream != stream ||
			filters.NativeCompactionV2 != nil && *filters.NativeCompactionV2 != request.Compact ||
			filters.BillingType != nil && *filters.BillingType != request.BillingType {
			return false
		}
		if filters.BillingMode == "" {
			return true
		}
		if request.BillingMode != "" {
			return string(request.BillingMode) == filters.BillingMode
		}
		key := priceKey{request.GroupID, cmp.Or(request.PriceModel, request.Model)}
		unit, known := units[key]
		if !known {
			if card := prices.LookupConfigPricingNormalized(ctx, key.groupID, key.model); card != nil {
				unit = cmp.Or(card.BillingMode, pricing.BillingModeToken)
			}
			units[key] = unit
		}
		return pricing.BillingMode(filters.BillingMode) == cmp.Or(unit, request.Unit, pricing.BillingModeToken)
	}
}
