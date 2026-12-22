//go:build integration

package billing_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// acceleration_pricing_scenario_integration_test.go connects completion/pricing.go,
// completion/record.go, and billing/postgres/settlement.go through real PostgreSQL
// funding. Fixed price fixtures reproduce a manually marked-up UltraFast card,
// while recorded upstream tiers retain their catalog costs. Tests inspect stored
// balances and key quotas after first settlement and duplicate completion.

// accelerationPricingFixture supplies one catalog model and a customer price card.
type accelerationPricingFixture struct{}

// GetModelPricing supplies the catalog's standard prices and accelerated factors.
// The fixture recognizes one model; absent identities remain unpriced so the
// recorder cannot silently select an unrelated model's prices.
func (accelerationPricingFixture) GetModelPricing(model string) *pricing.CatalogModelPricing {
	if model != "gpt-6.2-astra" {
		return nil
	}
	return &pricing.CatalogModelPricing{
		InputCostPerToken: 8e-6, OutputCostPerToken: 40e-6, CacheReadInputTokenCost: 0.4e-6,
		CatalogRules: pricing.CatalogRules{ServiceTierPrices: []pricing.CatalogServicePrice{
			{Tier: "priority", Factor: new(2.0)},
			{Tier: "ultrafast", Factor: new(3.0)},
		}},
	}
}

// ForceUpdate retains the fixed catalog without starting external refresh work.
func (accelerationPricingFixture) ForceUpdate() error { return nil }

// GetEffectiveConfigModelPricing returns the administrator's fixed customer card.
// Each lookup owns its price pointers, including a legacy Fast multiplier whose
// value must have no effect on customer settlement.
func (accelerationPricingFixture) GetEffectiveConfigModelPricing(context.Context, int64, string) *pricing.ModelPricingEntry {
	return &pricing.ModelPricingEntry{
		BillingMode: pricing.BillingModeToken, InputPrice: new(48e-6), OutputPrice: new(240e-6),
		CacheReadPrice: new(2.4e-6), FastMultiplier: new(8.0),
	}
}

// TestAccelerationPricingPersistsConfiguredCharge settles Fast and Ultrafast
// completions with a marked-up customer card through PostgreSQL. It checks exact
// stored charges, key quota usage, retained tiers, and idempotent replay.
func TestAccelerationPricingPersistsConfiguredCharge(t *testing.T) {
	for _, tier := range []string{"priority", "ultrafast"} {
		t.Run(tier, func(t *testing.T) {
			client := committedEntitlementClient(t)
			user := mustCreateUser(t, client, &identity.User{Email: uuid.NewString() + "@test.local", Balance: 100})
			group := mustCreateGroup(t, client, &routing.Group{
				Name:   "acceleration-" + uuid.NewString(),
				Status: billing.StatusActive, RateMultiplier: 0.2,
			})
			group.Hydrated = true
			key := mustCreateApiKey(t, client, &apikey.APIKey{
				UserID: user.ID, Key: "sk-" + uuid.NewString(), Name: "acceleration-prices",
				Status: billing.StatusActive, GroupID: &group.ID, Quota: 100,
			})
			key.Group = group
			upstream := mustCreateProvider(t, client, &providercore.Record{
				Name: "acceleration-" + uuid.NewString(), Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
			})
			logs := &gatewaytestkit.UsageLogStore{Inserted: true}
			recorder := gatewaytestkit.NewRecording(logs, newSettlementFixture(integrationDB), nil, false)
			recorder.Dependencies.Calculator = billing.NewCalculator(accelerationPricingFixture{}, billing.CalculatorOptions{})
			recorder.Dependencies.Prices = billing.NewPriceResolver(accelerationPricingFixture{}, recorder.Dependencies.Calculator, nil, nil)
			capture := &provider.OpenAICapture{
				Result: &execution.Observation{
					RequestID: uuid.NewString(), Model: "gpt-6.2-astra", UpstreamModel: "gpt-6.2-astra", ServiceTier: &tier,
					Usage:    openai.ForwardUsage{InputTokens: 100000, OutputTokens: 10000, CacheReadInputTokens: 10000},
					Duration: time.Second,
				},
				APIKey: key, User: user, Provider: upstream, APIKeyService: &gatewaytestkit.KeyQuotaUpdater{},
			}
			for range 2 {
				require.NoError(t, recorder.RecordOpenAI(t.Context(), capture))
				var balance, quota float64
				require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT balance FROM users WHERE id = $1", user.ID).Scan(&balance))
				require.NoError(t, integrationDB.QueryRowContext(t.Context(), "SELECT quota_used FROM api_keys WHERE id = $1", key.ID).Scan(&quota))
				// The fixed card totals $6.744 before the 0.2 group rate. Compare below
				// the persisted money precision to detect an extra tier factor or replay charge.
				require.InDelta(t, 98.6512, balance, 1e-8)
				require.InDelta(t, 1.3488, quota, 1e-8)
			}
			require.NotNil(t, logs.LastLog)
			require.Equal(t, tier, *logs.LastLog.ServiceTier)
		})
	}
}
