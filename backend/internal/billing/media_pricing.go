package billing

import (
	"context"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

type ImageQuote struct {
	UnitPrice          float64
	IndependentPricing bool
}

// ResolveImageUnitPrice returns a validated output rate for the requested size.
func (r *PriceResolver) ResolveImageUnitPrice(ctx context.Context, input PricingInput, size string) (float64, error) {
	quote, err := r.ResolveImageQuote(ctx, input, size)
	return quote.UnitPrice, err
}

func (r *PriceResolver) ResolveImageQuote(ctx context.Context, input PricingInput, size string) (ImageQuote, error) {
	if r == nil || r.calculator == nil || strings.TrimSpace(input.Model) == "" {
		return ImageQuote{}, pricing.ErrModelPricingUnavailable
	}
	resolved := r.Resolve(ctx, input)
	unit, err := r.calculator.resolvedImageUnitPrice(input.Model, size, resolved)
	return ImageQuote{UnitPrice: unit, IndependentPricing: resolved.UsesIndependentPricing()}, err
}

// resolvedImageUnitPrice selects a fixed image price from resolved settings
// and the model catalog. A per-request card lacking a fixed matching
// price cannot use catalog image fallback; missing or invalid unit
// prices return ErrModelPricingUnavailable.
func (s *Calculator) resolvedImageUnitPrice(model, size string, resolved *pricing.ResolvedPricing) (float64, error) {
	if resolved != nil && resolved.LookupModel != nil {
		model = *resolved.LookupModel
	}
	return pricing.ResolveImageUnitPrice(resolved, s.RawModelPricing(model), size)
}

// ImageRateTable returns catalog units for the selected price identity. A
// custom per-image amount covers the full operation, including source images.
func (r *PriceResolver) ImageRateTable(resolved *pricing.ResolvedPricing, model string) (map[string]pricing.MediaPrices, *float64) {
	if r == nil || r.calculator == nil {
		return nil, nil
	}
	if !pricing.AllowsCatalogCompositeImageFallback(resolved) {
		return nil, nil
	}
	if resolved != nil && resolved.LookupModel != nil {
		model = *resolved.LookupModel
	}
	return pricing.ImageRateTable(r.calculator.RawModelPricing(model), 1)
}

// CalculateImageUsage charges per-image catalog evidence for an actual operation.
func (s *Calculator) CalculateImageUsage(model, size string, quantity int, rate float64, image *pricing.ImageUsage) (*pricing.CostBreakdown, error) {
	if image == nil {
		return s.CalculateImageCost(model, size, quantity, rate)
	}
	return pricing.CatalogImageCost(s.RawModelPricing(model), *image, quantity, rate)
}
