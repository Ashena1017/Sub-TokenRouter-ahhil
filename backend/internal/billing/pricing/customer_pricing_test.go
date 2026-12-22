package pricing

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// customer_pricing_test.go checks customer prices against configured amounts
// when the catalog declares acceleration surcharges. The cases cover dated
// rules, context prices, cache lifetimes, explicit free prices, and reuse of
// catalog records for provider cost calculation after customer quoting.

// TestCustomerPricingKeepsConfiguredAmountsAcrossTierDates reproduces a manual
// UltraFast card whose amounts already include the administrator's markup.
// Customer prices stay fixed across accelerated tiers and future catalog changes.
func TestCustomerPricingKeepsConfiguredAmountsAcrossTierDates(t *testing.T) {
	base := &ModelPricing{
		InputPricePerToken: 8e-6, OutputPricePerToken: 40e-6, CacheReadPricePerToken: 0.4e-6,
		CacheCreation30mPrice: new(10e-6), CacheCreation12hPrice: new(20e-6),
		ServiceTierPrices: []CatalogServicePrice{
			{Tier: "priority", Factor: new(2.0)},
			{Tier: "ultrafast", Before: "2027-03-01", Zone: "America/Los_Angeles", TextFactor: new(3.0)},
			{Tier: "ultrafast", After: "2027-03-01", Zone: "America/Los_Angeles", TextFactor: new(6.0)},
		},
	}
	card := &ModelPricingEntry{
		BillingMode: BillingModeToken, InputPrice: new(48e-6), OutputPrice: new(240e-6),
		CacheReadPrice: new(2.4e-6), CacheWrite30mPrice: new(60e-6), CacheWrite12hPrice: new(120e-6),
		FastMultiplier: new(8.0), UltrafastMultiplier: new(9.0),
	}
	resolved := ResolvePriceCards(card, base, PricingSourceCatalog, true)
	view := resolved.WithStandardAcceleration()
	tokens := UsageTokens{
		InputTokens: 70000, OutputTokens: 10000, CacheReadTokens: 10000,
		CacheCreationTokens: 20000, CacheCreation30mTokens: new(6000), CacheCreation12hTokens: new(14000),
	}
	for _, at := range []time.Time{
		time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC),
		time.Date(2027, 3, 1, 8, 0, 0, 0, time.UTC),
	} {
		t.Run(at.Format(time.RFC3339), func(t *testing.T) {
			for _, tier := range []string{"", "standard", "priority", " FAST ", "ultrafast", " ULTRAFAST "} {
				cost, err := CalculateCost(resolved, CostInput{
					Tokens: tokens, RateMultiplier: 0.2, ServiceTier: CustomerServiceTier(tier), ModelPricingAt: at,
				})
				require.NoError(t, err, tier)
				// Dollar comparisons allow binary floating-point arithmetic at sub-cent precision.
				require.InDelta(t, 7.824, cost.TotalCost, 1e-12, tier)
				require.InDelta(t, 1.5648, cost.ActualCost, 1e-12, tier)
			}
			quote, ok := DisplayPricingFromResolvedAt("gpt-6.2-astra", 0.2, view, at)
			require.True(t, ok)
			require.InDelta(t, 9.6e-6, quote.InputPricePerToken, 1e-15)
			require.Equal(t, quote.InputPricePerToken, quote.FastInputPricePerToken)
			require.NotNil(t, quote.Ultrafast)
			require.Equal(t, quote.InputPricePerToken, quote.Ultrafast.Input)
			require.Equal(t, quote.CacheReadPricePerToken, quote.Ultrafast.CacheRead)
			require.Equal(t, quote.CacheWrite30mPricePerToken, quote.Ultrafast.CacheWrite30m)
			require.Equal(t, quote.CacheWrite12hPricePerToken, quote.Ultrafast.CacheWrite12h)
			require.Equal(t, quote.CacheWrite12hPricePerToken, quote.FastCacheWrite12hPricePerToken)
			provider := ComputeTokenBreakdownAt(base, UsageTokens{InputTokens: 1000000}, 1, "ultrafast", false, at)
			wantProvider := 24.0
			if at.Year() == 2027 {
				wantProvider = 48
			}
			require.InDelta(t, wantProvider, provider.TotalCost, 1e-12)
		})
	}
	require.Equal(t, 8.0, *card.FastMultiplier)
	require.Equal(t, 3.0, *base.ServiceTierPrices[1].TextFactor)
}

// TestCustomerPricingQuotesIntervalsAndFreeAmounts combines legacy Priority
// prices, bucket-specific Ultrafast amounts, and manual context prices.
// All customer acceleration quotes follow the selected standard interval, including zero.
func TestCustomerPricingQuotesIntervalsAndFreeAmounts(t *testing.T) {
	base := &ModelPricing{
		InputPricePerToken: 2e-6, OutputPricePerToken: 10e-6,
		InputPricePerTokenPriority: 4e-6, OutputPricePerTokenPriority: 20e-6,
		ServiceTierPrices: []CatalogServicePrice{{Tier: "ultrafast", Amounts: map[string]float64{"input": 99e-6, "output": 999e-6}}},
	}
	card := &ModelPricingEntry{
		BillingMode: BillingModeToken, FastModeMultiplier: new(7.0),
		Intervals: []PricingInterval{
			{MinTokens: 0, MaxTokens: new(100), InputPrice: new(0.0), OutputPrice: new(0.0)},
			{MinTokens: 100, InputPrice: new(12e-6), OutputPrice: new(60e-6)},
		},
	}
	resolved := ResolvePriceCards(card, base, PricingSourceCatalog, true)
	quote, ok := DisplayPricingFromResolvedAt("custom", 0.2, resolved.WithStandardAcceleration(), time.Now())
	require.True(t, ok)
	require.Len(t, quote.ContextIntervals, 2)
	for _, interval := range quote.ContextIntervals {
		require.Equal(t, interval.InputPricePerToken, interval.FastInputPricePerToken)
		require.Equal(t, interval.OutputPricePerToken, interval.FastOutputPricePerToken)
		require.NotNil(t, interval.Ultrafast)
		require.Equal(t, interval.InputPricePerToken, interval.Ultrafast.Input)
		require.Equal(t, interval.OutputPricePerToken, interval.Ultrafast.Output)
	}
	require.Zero(t, quote.ContextIntervals[0].InputPricePerToken)
	require.InDelta(t, 2.4e-6, quote.ContextIntervals[1].InputPricePerToken, 1e-15)
	require.Equal(t, 7.0, *card.FastModeMultiplier)
	require.Equal(t, 99e-6, base.ServiceTierPrices[0].Amounts["input"])
}

// TestCustomerPricingRetainsTierAvailability checks absent, expired, and
// context-specific acceleration metadata. Customer quoting must retain missing
// prices and tier availability while removing surcharges from supported context prices.
func TestCustomerPricingRetainsTierAvailability(t *testing.T) {
	var missing *ResolvedPricing
	require.Nil(t, missing.WithStandardAcceleration())
	media := &ResolvedPricing{Mode: BillingModeImage}
	require.Same(t, media, media.WithStandardAcceleration())
	base := &ModelPricing{InputPricePerToken: 2e-6, OutputPricePerToken: 10e-6}
	resolved := ResolvePriceCards(nil, base, PricingSourceCatalog, true)
	quote, ok := DisplayPricingFromResolvedAt("standard-only", 1, resolved.WithStandardAcceleration(), time.Now())
	require.True(t, ok)
	require.Zero(t, quote.FastInputPricePerToken)
	require.Nil(t, quote.Ultrafast)
	base.ServiceTierPrices = []CatalogServicePrice{{Tier: "priority", Before: "2020-01-01", Zone: "UTC", Factor: new(2.0)}}
	quote, ok = DisplayPricingFromResolvedAt("expired", 1, resolved.WithStandardAcceleration(), time.Now())
	require.True(t, ok)
	require.Zero(t, quote.FastInputPricePerToken)
	base.ContextPrices = []ContextModelPrice{{Threshold: 100, Pricing: &ModelPricing{
		InputPricePerToken: 4e-6, OutputPricePerToken: 15e-6, FastMultiplier: new(2.0),
		ServiceTierPrices: []CatalogServicePrice{{Tier: "ultrafast", Factor: new(6.0)}},
	}}}
	copy := resolved.WithStandardAcceleration()
	long := BuildTokenDisplayPricingAt(copy.BasePricing.ContextPrices[0].Pricing, 1, time.Now())
	require.Equal(t, 4e-6, long.FastInputPricePerToken)
	require.Equal(t, 4e-6, long.Ultrafast.Input)
	require.Equal(t, 2.0, *base.ContextPrices[0].Pricing.FastMultiplier)
	require.Equal(t, "flex", CustomerServiceTier(" FLEX "))
}
