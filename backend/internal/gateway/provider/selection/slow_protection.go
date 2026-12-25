package selection

import (
	"context"
	"errors"
	"slices"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// slow_protection.go applies runtime health restrictions inside admitted routing
// groups while preserving their provider-priority ordering. Automatic protection
// invokes the existing selector one priority layer at a time; that selector still
// owns model, protocol, privacy, quota, session, and capacity eligibility checks.
// Observation and disabled strategies retain their original selection call exactly.
//
// The priority fence also encloses model preferences and sticky selection, preventing
// a faster lower-priority provider from bypassing an available higher layer. Runtime
// weights modify only the advanced score within that fence. Every physical text
// dispatch separately checks the current scheduling snapshot after queue admission,
// including same-provider repairs, so a previously selected provider cannot rely on
// an old enabled flag to bypass an administrator's published scheduling change.

// slowRequestKey and slowFenceKey distinguish request cohorts from a nested priority
// pass, preventing recursive reapplication while the original selector resolves affinity.
type (
	slowRequestKey struct{}
	slowFenceKey   struct{}
)

// SlowProtection exposes the application-shared observation and admission service.
func (s *Compatible) SlowProtection() *scheduler.SlowProtection {
	if s == nil || s.openaiProviderStats == nil {
		return nil
	}
	return s.openaiProviderStats.SlowProtection
}

// CheckDispatchScheduling rechecks current published scheduling state before physical I/O.
// Snapshot read failure rejects the dispatch; without snapshots the existing provider
// repository supplies current state. Rejection discards health without modifying settings.
func (s *Compatible) CheckDispatchScheduling(ctx context.Context, selected *gatewayprovider.ExecutionProvider) error {
	if selected == nil {
		return scheduler.ErrNoAvailableProviders
	}
	current, err := s.getSchedulableProvider(ctx, selected.Record.ID)
	if err != nil || current == nil || !current.View().IsSchedulable() {
		if protection := s.SlowProtection(); protection != nil {
			protection.Forget(selected.Record.ID)
		}
		return scheduler.ErrNoAvailableProviders
	}
	return nil
}

// protectedPrioritySelection invokes unchanged selection under one priority exclusion fence.
// The caller already resolved group admission. False means the policy does not apply
// and the caller must run its original selection; true returns the complete result.
//
// Candidate lists establish only the allowed priority layers, not final eligibility.
// Each nested selection repeats the original gates and can return a bounded wait
// plan. That usable plan stops lower-layer fallback. Only ordinary pool-exhaustion
// errors advance to another layer, retaining original errors for other failures.
func (s *Compatible) protectedPrioritySelection(ctx context.Context, groupID *int64, platform string, excluded map[int64]struct{}, choose func(context.Context, map[int64]struct{}) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error)) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error, bool) {
	protection := s.SlowProtection()
	cohort, tracked := ctx.Value(slowRequestKey{}).(scheduler.SlowCohort)
	if _, fenced := ctx.Value(slowFenceKey{}).(bool); fenced || protection == nil || !tracked {
		return nil, scheduler.PlatformDecision{}, nil, false
	}
	advanced := s.groupUsesAdvancedScheduler(ctx, groupID)
	if !protection.Automatic(advanced) {
		return nil, scheduler.PlatformDecision{}, nil, false
	}
	providers, err := s.listSchedulableProviders(ctx, groupID, platform)
	if err != nil {
		return nil, scheduler.PlatformDecision{}, err, true
	}
	priorities := []int{}
	eligible := map[int64]bool{}
	weights := map[int64]float64{}
	for i := range providers {
		p := &providers[i]
		if !p.View().IsSchedulable() {
			protection.Forget(p.Record.ID)
			continue
		}
		if _, skip := excluded[p.Record.ID]; skip {
			continue
		}
		key := cohort
		key.ProviderID = p.Record.ID
		factor, allowed := protection.Decision(key, advanced)
		if !allowed {
			continue
		}
		eligible[p.Record.ID] = true
		weights[p.Record.ID] = factor
		if !slices.Contains(priorities, p.Record.Priority) {
			priorities = append(priorities, p.Record.Priority)
		}
	}
	slices.Sort(priorities)
	ctx = context.WithValue(ctx, slowFenceKey{}, true)
	ctx = context.WithValue(ctx, preferredProvidersKey{}, map[int64]struct{}{})
	ctx = scheduler.WithSlowWeights(ctx, weights)
	var decision scheduler.PlatformDecision
	lastErr := scheduler.ErrNoAvailableProviders
	for _, priority := range priorities {
		blocked := cloneExcludedProviderIDs(excluded)
		if blocked == nil {
			blocked = map[int64]struct{}{}
		}
		for _, p := range providers {
			if p.Record.Priority != priority || !eligible[p.Record.ID] {
				blocked[p.Record.ID] = struct{}{}
			}
		}
		result, current, err := choose(ctx, blocked)
		decision = current
		if err == nil && result != nil && result.Provider != nil {
			return result, decision, nil, true
		}
		if err != nil && !errors.Is(err, scheduler.ErrNoAvailableProviders) && !errors.Is(err, scheduler.ErrNoAvailableCompactProviders) {
			return result, decision, err, true
		}
		if err != nil {
			lastErr = err
		}
	}
	return nil, decision, lastErr, true
}
