package scheduler

import "context"

// slow_protection_weights.go carries temporary score multipliers across one fenced
// selection pass. The gateway establishes group and priority eligibility first;
// advanced scoring consumes these values without changing provider configuration,
// stored weights, or the identity of the original admitted candidate pool.

// slowWeightsKey isolates invocation-owned multipliers from other scheduler context values.
type slowWeightsKey struct{}

// WithSlowWeights retains read-only multipliers for one serialized selection invocation.
// Callers finish constructing the map before publication and never mutate it while
// selection is active; an absent map leaves every existing score unchanged.
func WithSlowWeights(ctx context.Context, weights map[int64]float64) context.Context {
	return context.WithValue(ctx, slowWeightsKey{}, weights)
}

// applySlowWeights scales complete advanced scores inside the caller's priority fence.
// Scores remain positive for recovery candidates, and unknown or invalid multipliers
// preserve the existing score instead of introducing a new exclusion mechanism.
func applySlowWeights(ctx context.Context, candidates []PlatformCandidateScore) {
	weights, _ := ctx.Value(slowWeightsKey{}).(map[int64]float64)
	for i := range candidates {
		if candidates[i].Provider == nil {
			continue
		}
		factor, ok := weights[candidates[i].Provider.ID]
		if ok && factor > 0 && factor < 1 {
			candidates[i].Score *= factor
			candidates[i].BaseScore *= factor
			candidates[i].HealthMultiplier *= factor
		}
	}
}
