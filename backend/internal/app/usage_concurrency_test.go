package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// usage_concurrency_test.go checks the admission projection and request matcher
// without Redis. Real gateway contexts distinguish actor identity, transport,
// subscription admission and model mapping from the provider's stored details.

// slotPriceCards counts configured-unit reads for one group and mapped model.
type slotPriceCards struct {
	reads int // pricing lookups during the current sample
}

// GetEffectiveConfigModelPricing prices the mapped model by request and leaves
// other names to the endpoint default, exposing lookups under the wrong name.
func (cards *slotPriceCards) GetEffectiveConfigModelPricing(_ context.Context, groupID int64, model string) *pricing.ModelPricingEntry {
	cards.reads++
	if groupID == 17 && model == "mapped" {
		return &pricing.ModelPricingEntry{BillingMode: pricing.BillingModePerRequest}
	}
	return nil
}

// TestProviderSlotAdmissionFacts exercises the same HTTP entry changes that
// occur between authentication and provider admission. Later Gin mutations
// cannot rewrite an already captured label or reveal the credential text.
func TestProviderSlotAdmissionFacts(t *testing.T) {
	entry, _ := gin.CreateTestContext(httptest.NewRecorder())
	access := apikey.NewTaskAccessSnapshot(42, 8, new(int64(7)), nil)
	access.KeyView().Key = "credential-must-not-be-recorded"
	ctx := apikey.WithAccessSnapshot(t.Context(), access)
	entry.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
	entry.Set(gatewayhttp.ContextKeySubscription, &billing.UserSubscription{})
	lifetime := gatewayhttp.RequestLifetime{}
	done, accepted := lifetime.BeginRequest(entry, "openai")
	require.True(t, accepted)
	defer done()
	gatewayhttp.MarkOpenAINativeCompactionV2(entry)
	gatewayhttp.SetOpsRequestContext(entry, "requested", true)
	gatewayhttp.SetOpsEndpointContext(entry, "", int16(usage.RequestTypeStream))
	label := providerSlotLabel(entry.Request.Context())
	entry.Set(gatewayhttp.ContextKeySubscription, nil)
	gatewayhttp.SetOpsEndpointContext(entry, "", int16(usage.RequestTypeSync))
	require.NotContains(t, label, access.KeyView().Key)
	match := providerSlotMatcher(ctx, usage.UsageLogFilters{
		UserID: 42, APIKeyID: 8, GroupID: 7, Model: "requested", RequestSource: usage.SourceUser,
		Stream: new(true), NativeCompactionV2: new(true), BillingType: new(usage.BillingTypeSubscription),
	}, nil)
	require.True(t, match(label))
	require.False(t, match(providerSlotLabel(entry.Request.Context())))
	require.False(t, match(""))
	require.False(t, match("not-json"))
	require.Nil(t, providerSlotMatcher(ctx, usage.UsageLogFilters{ProviderID: 1, RequestSource: "all"}, nil))
}

// TestProviderSlotSourceIsolation gives an internal probe a parent customer
// context. Its group and source remain visible without inheriting the customer.
func TestProviderSlotSourceIsolation(t *testing.T) {
	ctx := apikey.WithAccessSnapshot(t.Context(), apikey.NewTaskAccessSnapshot(42, 8, nil, nil))
	ctx = usage.WithSystemRequest(ctx, usage.SystemRequest{Source: usage.SourceGroupProbe, GroupID: 7, RequestedModel: "probe"})
	label := providerSlotLabel(ctx)
	for _, source := range []string{"system", usage.SourceGroupProbe} {
		require.True(t, providerSlotMatcher(ctx, usage.UsageLogFilters{RequestSource: source, GroupID: 7, Model: "probe"}, nil)(label))
	}
	for _, filter := range []usage.UsageLogFilters{{RequestSource: usage.SourceUser}, {RequestSource: usage.SourceQuotaProbe}, {UserID: 42}, {APIKeyID: 8}} {
		require.False(t, providerSlotMatcher(ctx, filter, nil)(label))
	}
}

// TestProviderSlotPricing checks that mapped prices override endpoint units
// once per sample. Fixed task units do not depend on later pricing changes.
func TestProviderSlotPricing(t *testing.T) {
	ctx := requeststate.WithRoutePlan(t.Context(), routing.Plan(routing.PlanInput{
		GroupID: new(int64(17)), RequestedModel: "requested", ClientProtocol: protocol.ProtocolImagesGenerations,
		GroupMapping: routing.GroupMappingResult{MappedModel: "mapped", BillingModelSource: routing.BillingModelSourceGroupMapped},
	}))
	label := providerSlotLabel(ctx)
	cards := &slotPriceCards{}
	prices := billing.NewPriceResolver(cards, nil, nil, nil)
	match := providerSlotMatcher(ctx, usage.UsageLogFilters{BillingMode: "per_request"}, prices)
	require.True(t, match(label))
	require.True(t, match(label))
	require.False(t, match(providerSlotLabel(usage.WithInFlightRequest(ctx, usage.InFlightRequest{BillingMode: pricing.BillingModeToken}))))
	require.Equal(t, 1, cards.reads)
	require.True(t, providerSlotMatcher(ctx, usage.UsageLogFilters{BillingMode: "image"}, nil)(label))
	tool := requeststate.WithClientProtocol(t.Context(), protocol.ProtocolDeepSeekASR)
	require.True(t, match(providerSlotLabel(tool)))
	search := requeststate.WithClientProtocol(t.Context(), protocol.ProtocolWebSearch)
	require.True(t, providerSlotMatcher(ctx, usage.UsageLogFilters{Model: "grok-web-search"}, nil)(providerSlotLabel(search)))
}

// TestProviderSlotWebSocket uses the upgrade's transport classification and a
// child request ID. Unbounded client model text must not enlarge the slot label.
func TestProviderSlotWebSocket(t *testing.T) {
	entry, _ := gin.CreateTestContext(httptest.NewRecorder())
	entry.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	entry.Request.Header.Set("Connection", "Upgrade")
	entry.Request.Header.Set("Upgrade", "websocket")
	lifetime := gatewayhttp.RequestLifetime{}
	done, accepted := lifetime.BeginRequest(entry, "openai")
	require.True(t, accepted)
	defer done()
	ctx := context.WithValue(entry.Request.Context(), telemetry.RequestID, "turn-1")
	ctx = context.WithValue(ctx, telemetry.ClientModel, strings.Repeat("z", 4096))
	label := providerSlotLabel(ctx)
	require.Less(t, len(label), 256)
	require.True(t, providerSlotMatcher(ctx, usage.UsageLogFilters{RequestID: "turn-1", RequestType: new(int16(usage.RequestTypeWSV2))}, nil)(label))
	require.True(t, providerSlotMatcher(ctx, usage.UsageLogFilters{Stream: new(true)}, nil)(label))
}
